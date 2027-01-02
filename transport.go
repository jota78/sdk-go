package iceroot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	neturl "net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// HTTPDoer allows an application to inject its HTTP client.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// TransportOptions configure a Transport. HTTP defaults to a client with a 30-second timeout that
// follows no redirect; a relay that answers with one is unavailable for the request. A supplied
// *http.Client is used as a copy that follows no redirect either, whatever its CheckRedirect says
// (its transport, jar and timeout are kept). Any other HTTPDoer must not follow redirects; an
// answer that came from another URL than the one asked is refused as a redirect. Headers are
// sent with every request, except Accept-Encoding, which is always identity so that answers are
// read as sent. MinInterval spaces the requests of one Transport: zero keeps the default of 610
// milliseconds, about 100 requests per minute (a node allows each client address 300 per minute
// unless its operator changed that), and a negative value sends requests without pacing.
type TransportOptions struct {
	HTTP        HTTPDoer
	Headers     http.Header
	MinInterval time.Duration
}

// NodeRequest is an HTTP request for a node: the method, the path and encoded query string that
// follow the relay's URL, the body and the headers.
type NodeRequest struct {
	Method  string      `json:"method"`
	Target  string      `json:"target"`
	Body    *string     `json:"body"`
	Headers [][2]string `json:"headers"`
}

// NodeResponse is a node's answer: the status, the headers and the body as UTF-8 text.
type NodeResponse struct {
	Status  uint16      `json:"status"`
	Headers [][2]string `json:"headers"`
	Body    string      `json:"body"`
}

// transportLimits are the bounds of the core's node API client, which the host's transport keeps:
// the longest answer it reads, and the longest wait after HTTP 429 it accepts.
type transportLimits struct {
	MaxResponseBytes int64  `json:"maxResponseBytes"`
	MaxRetryAfterMs  uint64 `json:"maxRetryAfterMs"`
}

// defaultInterval is the default pacing, about 100 requests per minute. A node's own default is 300.
const defaultInterval = 610 * time.Millisecond

// Transport sends requests to the relays of a profile and keeps the bounds of the core's node API
// client: it tries the relays in order, skips a relay that is unavailable for a request, reads at
// most the core's longest answer, never follows a redirect, and waits after HTTP 429 as the core's
// backoff says. It does not check which chain a relay serves: that is for the caller, from the
// answers. A Transport is safe for use from several goroutines.
type Transport struct {
	sdk     *SDK
	relays  []string
	options TransportOptions
	limits  transportLimits
	pause   func(context.Context, time.Duration) error
	spacing time.Duration
	// turn holds one token: who has it waits for next, the others queue for it.
	turn chan struct{}
	next time.Time
}

// NewTransport makes the transport of p's relays. A relay URL the core refuses is InvalidRequest;
// a profile with no relay is NodeUnavailable.
func (s *SDK) NewTransport(ctx context.Context, p Profile, o TransportOptions) (*Transport, error) {
	if len(p.API.Relays) == 0 {
		return nil, &Error{Code: "NodeUnavailable", Message: "profile has no relays"}
	}
	switch client := o.HTTP.(type) {
	case nil:
		o.HTTP = &http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect}
	case *http.Client:
		// The policy is the transport's, not the client's: a relay must not send the request, its
		// headers and its body to a host the profile does not name.
		own := *client
		own.CheckRedirect = noRedirect
		o.HTTP = &own
	}
	// A key that is not in the canonical form would be sent beside the transport's own header.
	headers := make(http.Header, len(o.Headers))
	for name, values := range o.Headers {
		for _, value := range values {
			headers.Add(name, value)
		}
	}
	o.Headers = headers
	t := &Transport{sdk: s, options: o, pause: wait, spacing: defaultInterval}
	switch {
	case o.MinInterval > 0:
		t.spacing = o.MinInterval
	case o.MinInterval < 0:
		t.spacing = 0
	}
	t.turn = make(chan struct{}, 1)
	if err := s.call(ctx, "transportLimits", nil, &t.limits); err != nil {
		return nil, err
	}
	for _, relay := range p.API.Relays {
		var checked string
		if err := s.call(ctx, "relay", map[string]any{"url": relay}, &checked); err != nil {
			return nil, err
		}
		if !slices.Contains(t.relays, checked) {
			t.relays = append(t.relays, checked)
		}
	}
	return t, nil
}

// Relays returns the relay URLs as the core writes them, in the order they are tried.
func (t *Transport) Relays() []string { return slices.Clone(t.relays) }

// noRedirect makes an http.Client return a redirect's own response instead of following it.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// throttle waits for this request's turn. Only a request that is sent takes a turn: one that is
// canceled while it waits, alone or together with others, does not delay the next one.
func (t *Transport) throttle(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case t.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-t.turn }()
	if err := wait(ctx, time.Until(t.next)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.next = time.Now().Add(t.spacing)
	return nil
}

// Send sends request to the first relay, and to the following relays when one is unavailable for
// it: it cannot be reached, answers with a redirect or a server error (HTTP 5xx), declares or
// sends an answer longer than the core's limit, or stays rate limited. The outcome is the last
// relay's: its error, or its server error's answer. Where that would be an error and one of the
// relays stayed rate limited, a read's error is RateLimited, whichever relay came last.
//
// For /transaction/submit, Send moves to the next relay only when the current relay certainly
// did not take the transaction:
//
//   - Certain (tries next relay): the HTTP client asked for a connection and never obtained one
//     or wrote any request bytes (DNS failure, connection refused, dial timeout on the client's
//     timeout, untrusted TLS certificate, non-TLS reply on HTTPS, or unfinished TLS handshake),
//     the relay stayed rate limited (HTTP 429), or the relay answered node_syncing (code 4000,
//     HTTP 503) or not_supported (code 5003, HTTP 501). If no later relay takes the transaction,
//     the last relay's answer or error is returned.
//   - Unknown (stops at current relay): caller context canceled or expired, any failure after a
//     connection was obtained or headers were written (dropped connection, client timeout waiting
//     for a reply, or an internal HTTP client retry such as with Idempotency-Key after an earlier
//     written attempt), node unavailable (code 6001, HTTP 503) or any other HTTP 5xx, empty or
//     malformed 503/501, status/code mismatch, redirect, oversized or unreadable body, or an
//     error from a custom HTTPDoer without httptrace connection hooks.
//
// After an uncertain failure, a refusal of a repeated send does not settle the first one.
//
// Send does not check which chain a relay serves. A caller that takes the answers of whichever
// relay answers must hold each relay to its chain: IDRelay and IDChain.WaitFinal do, for every relay
// they send to.
func (t *Transport) Send(ctx context.Context, request NodeRequest) (NodeResponse, error) {
	response, _, err := t.sendFrom(ctx, request, nil)
	return response, err
}

// sendFrom is Send that also says which relay (as Relays writes it) the answer is from. When gate
// is set, it is asked before a relay is used; a relay it refuses is unavailable for the request, as
// one that cannot be reached, and the next is tried.
func (t *Transport) sendFrom(ctx context.Context, request NodeRequest, gate func(context.Context, string) error) (NodeResponse, string, error) {
	once := isSubmitRequest(request)
	return t.tryRelays(ctx, gate, once, func(url string) (NodeResponse, bool, error) {
		response, unsent, repeated, err := t.attemptOnce(ctx, url, request, nil)
		if err == nil && once && !repeated && submitRefusedBeforeRead(response) {
			unsent = true
		}
		return response, unsent, err
	})
}

// isSubmitRequest reports whether request targets the node's transaction submission route, which
// must not fail over to another relay once the request may have reached the first relay.
func isSubmitRequest(request NodeRequest) bool {
	target, _, _ := strings.Cut(request.Target, "?")
	target, _, _ = strings.Cut(target, "#")
	return strings.HasSuffix(path.Clean("/"+target), "/transaction/submit")
}

// tryRelays runs exchange only after the relay has passed the chain check.
// A session-dependent request must be prepared for the URL actually tried.
// When once is true, a later relay is tried only when exchange reports that the
// current relay certainly did not take the request (unsent is true).
func (t *Transport) tryRelays(ctx context.Context, gate func(context.Context, string) error, once bool, exchange func(string) (NodeResponse, bool, error)) (NodeResponse, string, error) {
	var last, limited error
	var answer *NodeResponse
	var answerFrom string
	for _, relay := range t.relays {
		if gate != nil {
			if err := gate(ctx, relay); err != nil {
				if ctx.Err() != nil {
					return NodeResponse{}, "", ctx.Err()
				}
				if errorCode(err) == "RateLimited" {
					limited = err
				}
				last, answer = err, nil
				continue
			}
		}
		response, unsent, err := exchange(relay)
		if once {
			if !unsent {
				return response, relay, err
			}
			if response.Status != 0 {
				last, answer, answerFrom = err, &response, relay
			} else {
				last, answer = err, nil
			}
			continue
		}
		if serverError(response) {
			last, answer, answerFrom = err, &response, relay
			continue
		}
		if code := errorCode(err); err == nil || (code != "NodeUnavailable" && code != "RateLimited") {
			return response, relay, err
		}
		if errorCode(err) == "RateLimited" {
			limited = err
		}
		last, answer = err, nil
	}
	if answer != nil {
		return *answer, answerFrom, last
	}
	// A rate limited relay can answer the same read after a pause: another relay's failure must not
	// hide that from the caller.
	if limited != nil && !once {
		last = limited
	}
	return NodeResponse{}, "", last
}

// serverError reports whether response is a server error (HTTP 5xx), which makes its relay
// unavailable for the request, as the core's HTTP client reads it.
func serverError(response NodeResponse) bool {
	return response.Status >= 500
}

// attempt sends request to relay alone. After HTTP 429 it waits as the core's backoffDelay says,
// or returns RateLimited when the core says not to wait: the relay's retries are spent, or it asked
// for longer than the core's longest wait.
func (t *Transport) attempt(ctx context.Context, relay string, request NodeRequest) (NodeResponse, error) {
	return t.attemptRead(ctx, relay, request, nil)
}

// Keep the normal rate-limit policy on an ordinary read. Once a retry has
// been used, do not start a history refresh or a new backoff sequence.
func (t *Transport) attemptRead(ctx context.Context, relay string, request NodeRequest, retried *bool) (NodeResponse, error) {
	response, _, _, err := t.attemptOnce(ctx, relay, request, retried)
	return response, err
}

// attemptOnce sends request to relay alone and also reports whether the relay certainly did not
// take the request (no connection was obtained, or it stayed rate limited with HTTP 429) and
// whether the HTTP client repeated an attempt after a previous one may already have been sent.
func (t *Transport) attemptOnce(ctx context.Context, relay string, request NodeRequest, retried *bool) (NodeResponse, bool, bool, error) {
	allowBackoff := retried == nil || !*retried
	uncertain := false
	for attempt := uint32(0); ; attempt++ {
		if err := t.throttle(ctx); err != nil {
			return NodeResponse{}, false, uncertain, err
		}
		response, unsent, repeated, err := t.fetch(ctx, relay, request)
		if repeated {
			uncertain = true
		}
		if err != nil {
			return NodeResponse{}, unsent && !uncertain, uncertain, err
		}
		if response.Status != http.StatusTooManyRequests {
			return response, false, uncertain, nil
		}
		seconds := retryAfterSeconds(response.Headers)
		args := map[string]any{"attempt": attempt, "retryAfterMs": nil}
		if seconds != nil {
			ms := uint64(math.MaxUint64)
			if *seconds <= math.MaxUint64/1000 {
				ms = *seconds * 1000
			}
			args["retryAfterMs"] = ms
		}
		var delay *uint64
		if err = t.sdk.call(ctx, "backoffDelay", args, &delay); err != nil {
			return NodeResponse{}, false, uncertain, err
		}
		if delay == nil || *delay > t.limits.MaxRetryAfterMs || !allowBackoff {
			details, _ := json.Marshal(map[string]any{"retryAfterSeconds": seconds})
			return NodeResponse{}, !uncertain, uncertain, &Error{Code: "RateLimited", Message: "rate limited by the node", Details: details}
		}
		if retried != nil {
			*retried = true
		}
		if err = t.pause(ctx, time.Duration(*delay)*time.Millisecond); err != nil {
			return NodeResponse{}, false, uncertain, err
		}
	}
}

// retryAfterSeconds reads the first Retry-After as the core does: whole seconds, or nothing.
func retryAfterSeconds(headers [][2]string) *uint64 {
	for _, h := range headers {
		if !strings.EqualFold(h[0], "Retry-After") {
			continue
		}
		// Rust's integers take one leading plus sign; strconv takes none.
		seconds, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(h[1]), "+"), 10, 64)
		if err != nil {
			return nil
		}
		return &seconds
	}
	return nil
}

// fetch makes one HTTP exchange with relay. unsent is true only when err proves that the client
// asked for a connection to the requested URL and never obtained one or wrote any request bytes.
// repeated is true when the client started another attempt after an earlier attempt had already
// written or may have been sent (for example, net/http repeating a POST with Idempotency-Key).
func (t *Transport) fetch(ctx context.Context, relay string, request NodeRequest) (NodeResponse, bool, bool, error) {
	var body io.Reader
	if request.Body != nil {
		body = strings.NewReader(*request.Body)
	}
	target := relay + request.Target
	req, err := http.NewRequestWithContext(ctx, request.Method, target, body)
	if err != nil {
		return NodeResponse{}, false, false, err
	}
	req.Header = t.options.Headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	for _, h := range request.Headers {
		req.Header.Set(h[0], h[1])
	}
	// Answers are read as they are sent. Go's transport decompresses an answer when it asked
	// for compression itself, and naming an encoding stops that for any transport.
	req.Header.Set("Accept-Encoding", "identity")
	traceState := submitTrace{replayable: isReplayableRequest(req)}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), traceState.clientTrace()))
	res, err := t.options.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return NodeResponse{}, false, false, ctx.Err()
		}
		unsent := traceState.neverConnected() && sameTargetURL(err, req.URL.String())
		return NodeResponse{}, unsent, traceState.wasRepeated(), unavailable(request.Method+" "+target, err)
	}
	repeated := traceState.wasRepeated()
	// A doer that followed a redirect by itself answers from another URL than the one asked: its
	// answer is not the relay's, and is refused as the redirect it came from.
	if res.Request != nil && res.Request.URL != nil && res.Request.URL.String() != req.URL.String() {
		_ = res.Body.Close()
		return NodeResponse{}, false, repeated, &Error{Code: "NodeUnavailable", Message: fmt.Sprintf("%s %s was answered from another URL: the HTTP client followed a redirect, which the transport does not allow", request.Method, target)}
	}
	// A redirect would take the request to a host the profile does not name: the relay is
	// unavailable for the request, as one that cannot be reached, and its body is not read.
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		_ = res.Body.Close()
		return NodeResponse{}, false, repeated, &Error{Code: "NodeUnavailable", Message: fmt.Sprintf("%s %s answered with a redirect (HTTP %d), which the transport does not follow", request.Method, target, res.StatusCode)}
	}
	data, err := t.read(ctx, res, request.Method+" "+target)
	if err != nil {
		return NodeResponse{}, false, repeated, err
	}
	// The core reads a body as UTF-8 text, and JSON would carry other bytes to it as U+FFFD. A
	// successful answer that is not UTF-8 is refused here as the core refuses it. An error status
	// keeps its meaning, without the body's text, which the core does not read either.
	if !utf8.Valid(data) {
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			reason := fmt.Sprintf("HTTP %d: not UTF-8", res.StatusCode)
			details, _ := json.Marshal(map[string]string{"reason": reason})
			return NodeResponse{}, false, repeated, &Error{Code: "BadResponse", Message: "the node's response cannot be used: " + reason, Details: details}
		}
		data = nil
	}
	response := NodeResponse{Status: uint16(res.StatusCode), Body: string(data), Headers: make([][2]string, 0, len(res.Header))}
	for k, values := range res.Header {
		for _, v := range values {
			response.Headers = append(response.Headers, [2]string{k, v})
		}
	}
	return response, false, repeated, nil
}

// Node API error codes that prove the node refused a submission before reading the transaction.
const (
	nodeErrorCodeSyncing      uint32 = 4000
	nodeErrorCodeNotSupported uint32 = 5003
)

// submitTrace records httptrace events for one HTTPDoer.Do call so that a failed submission is
// treated as certainly unsent only when a connection was requested and never obtained or written to,
// and never after an earlier attempt was written and retried by the HTTP client.
//
// Decision table for /transaction/submit:
//
//	Outcome                                                        | Meaning            | Next relay?
//	---------------------------------------------------------------+--------------------+------------
//	Chain check failed before submit (IDRelay only)                | Certain not taken  | Yes
//	GetConn fired, failed before GotConn/write (DNS, ECONNREFUSED, | Certain not taken  | Yes
//	  dial timeout on Client.Timeout, untrusted cert, non-TLS on   |                    |
//	  HTTPS, unfinished TLS handshake)                             |                    |
//	Persistent HTTP 429 (not after an internal client retry)       | Certain not taken  | Yes
//	HTTP 503 code 4000 node_syncing (not after internal retry)     | Certain not taken  | Yes
//	HTTP 501 code 5003 not_supported (not after internal retry)    | Certain not taken  | Yes
//	Caller context canceled / deadline exceeded                    | Unknown / stopped  | No
//	Connection lost or client timeout after GotConn / header write | Unknown            | No
//	Internal client retry after a written attempt (Idempotency-Key)| Unknown            | No
//	HTTP 503 code 6001 unavailable, other 5xx, malformed 503/501   | Unknown            | No
//	HTTP 3xx redirect, oversized body, invalid/unreadable body     | Unknown            | No
//	Custom HTTPDoer error without httptrace GetConn                | Unknown            | No
//	Valid verdict (200/422) or other 4xx node error                | Settled            | No
type submitTrace struct {
	mu            sync.Mutex
	replayable    bool
	askedConn     bool
	currentConn   bool
	currentReused bool
	everWrote     bool
	everResp      bool
	retriedSent   bool
}

func (s *submitTrace) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn: func(string) {
			s.mu.Lock()
			if s.everWrote || s.everResp || (s.currentConn && (!s.currentReused || s.replayable)) {
				s.retriedSent = true
			}
			s.askedConn = true
			s.currentConn = false
			s.currentReused = false
			s.mu.Unlock()
		},
		GotConn: func(info httptrace.GotConnInfo) {
			s.mu.Lock()
			if s.currentConn {
				s.retriedSent = true
			}
			s.currentConn = true
			s.currentReused = info.Reused
			s.mu.Unlock()
		},
		WroteHeaderField: func(string, []string) {
			s.mu.Lock()
			s.everWrote = true
			s.mu.Unlock()
		},
		WroteHeaders: func() {
			s.mu.Lock()
			s.everWrote = true
			s.mu.Unlock()
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			s.mu.Lock()
			s.everWrote = true
			s.mu.Unlock()
		},
		Got100Continue: func() {
			s.mu.Lock()
			s.everResp = true
			s.mu.Unlock()
		},
		Got1xxResponse: func(int, textproto.MIMEHeader) error {
			s.mu.Lock()
			s.everResp = true
			s.mu.Unlock()
			return nil
		},
		GotFirstResponseByte: func() {
			s.mu.Lock()
			s.everResp = true
			s.mu.Unlock()
		},
	}
}

func (s *submitTrace) neverConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.askedConn && !s.currentConn && !s.everWrote && !s.everResp && !s.retriedSent
}

func (s *submitTrace) wasRepeated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retriedSent
}

// isReplayableRequest reports whether net/http treats req as replayable on a broken connection
// (idempotent methods or any request carrying Idempotency-Key / X-Idempotency-Key).
func isReplayableRequest(req *http.Request) bool {
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	for k := range req.Header {
		if strings.EqualFold(k, "Idempotency-Key") || strings.EqualFold(k, "X-Idempotency-Key") {
			return true
		}
	}
	return false
}

// sameTargetURL reports whether err does not name a different URL than targetURL (as happens when a
// custom HTTPDoer followed a redirect before failing).
func sameTargetURL(err error, targetURL string) bool {
	var urlErr *neturl.Error
	return !errors.As(err, &urlErr) || urlErr.URL == "" || urlErr.URL == targetURL
}

// submitRefusedBeforeRead reports whether response is a well-formed node error proving the relay
// refused /transaction/submit before reading the transaction: node_syncing (4000, HTTP 503) or
// not_supported (5003, HTTP 501). Any other status, code, or malformed body returns false so
// uncertain outcomes stay at the current relay.
func submitRefusedBeforeRead(response NodeResponse) bool {
	var wantCode uint32
	switch response.Status {
	case http.StatusServiceUnavailable:
		wantCode = nodeErrorCodeSyncing
	case http.StatusNotImplemented:
		wantCode = nodeErrorCodeNotSupported
	default:
		return false
	}
	var fields map[string]json.RawMessage
	if err := DecodeJSON([]byte(response.Body), &fields); err != nil || fields == nil {
		return false
	}
	codeRaw, hasCode := fields["code"]
	msgRaw, hasMsg := fields["message"]
	retRaw, hasRet := fields["retriable"]
	if !hasCode || !hasMsg || !hasRet {
		return false
	}
	var code uint32
	if err := DecodeJSON(codeRaw, &code); err != nil || code != wantCode {
		return false
	}
	var msg *string
	if err := DecodeJSON(msgRaw, &msg); err != nil || msg == nil {
		return false
	}
	var retriable *bool
	if err := DecodeJSON(retRaw, &retriable); err != nil || retriable == nil {
		return false
	}
	if detailsRaw, hasDetails := fields["details"]; hasDetails && string(bytes.TrimSpace(detailsRaw)) != "null" {
		var details map[string]any
		if err := DecodeJSON(detailsRaw, &details); err != nil || details == nil {
			return false
		}
	}
	return true
}

// read reads the body of res, closing it, up to the core's answer limit. A relay that declares or
// sends a longer answer is unavailable, as one that cannot be reached: the body is not read past
// the limit.
func (t *Transport) read(ctx context.Context, res *http.Response, what string) ([]byte, error) {
	defer res.Body.Close()
	limit := t.limits.MaxResponseBytes
	tooLong := func(length string) error {
		return &Error{Code: "NodeUnavailable", Message: fmt.Sprintf("%s answered with a body of %s bytes; at most %d are read", what, length, limit)}
	}
	if res.ContentLength > limit {
		return nil, tooLong(strconv.FormatInt(res.ContentLength, 10))
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, unavailable(what, err)
	}
	if int64(len(data)) > limit {
		return nil, tooLong(fmt.Sprintf("%d or more", len(data)))
	}
	return data, nil
}

// unavailable is NodeUnavailable for the request what, which failed with cause. The message is the
// SDK's own. The transport's reason can quote what the relay sent (a line that is not HTTP, or the
// names in its certificate), so it is kept in the details alone, as reason, and as the core keeps a
// node's text there: escaped and cut to 200 characters.
func unavailable(what string, cause error) error {
	details, _ := json.Marshal(map[string]string{"reason": nodeText(cause.Error())})
	return &Error{Code: "NodeUnavailable", Message: what + " failed; the transport's reason is in the details", Details: details}
}

// maxNodeText is the most characters of a relay's own text an error keeps, as in the core.
const maxNodeText = 200

// nodeText is text a relay chose, as an error keeps it: control, format and separator characters
// and every space but the ASCII space, which can hide or reorder what is shown, written as escapes
// (\u{202e}), as are bytes that are not UTF-8 (\u{fffd}), and at most maxNodeText characters,
// escapes included, then "…". These are the characters the core escapes in a node's text.
func nodeText(text string) string {
	var out strings.Builder
	count := 0
	for i, r := range text {
		piece := string(r)
		// A byte that is not UTF-8 reads as the replacement character, which is kept as itself
		// where the text holds it.
		invalid := r == utf8.RuneError && !strings.HasPrefix(text[i:], "�")
		if invalid || hidden(r) {
			piece = fmt.Sprintf("\\u{%x}", r)
		}
		width := utf8.RuneCountInString(piece)
		if count+width > maxNodeText {
			out.WriteString("…")
			break
		}
		count += width
		out.WriteString(piece)
	}
	return out.String()
}

// hidden reports whether r can hide or reorder what is shown: a control or format character
// (Unicode categories Cc and Cf), a line or paragraph separator (Zl, Zp), or a space other than the
// ASCII space (Zs).
func hidden(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) || (r != ' ' && unicode.Is(unicode.Zs, r))
}

// DecodeJSON preserves wide integers in arbitrary node responses. The data is one JSON document,
// with nothing but white space after it: a second value, or any other text, is an error.
func DecodeJSON(data []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("a second JSON value")
		}
		return fmt.Errorf("unexpected data after the JSON document: %w", err)
	}
	return nil
}
