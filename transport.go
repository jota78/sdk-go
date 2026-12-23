package iceroot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	neturl "net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
// milliseconds, which matches a node's allowance of 100 requests per minute, and a negative value
// sends requests without pacing, for a node that allows more.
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

// defaultInterval is the pacing that matches a node's allowance of 100 requests per minute.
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
	mu      sync.Mutex
	next    time.Time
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
	o.Headers = o.Headers.Clone()
	t := &Transport{sdk: s, options: o, pause: wait, spacing: defaultInterval}
	switch {
	case o.MinInterval > 0:
		t.spacing = o.MinInterval
	case o.MinInterval < 0:
		t.spacing = 0
	}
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

// throttle waits for this request's turn. A request that is canceled while it waits gives its turn
// back when no other request has queued behind it, so that it does not delay the next one.
func (t *Transport) throttle(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	now := time.Now()
	at := t.next
	if at.Before(now) {
		at = now
	}
	end := at.Add(t.spacing)
	t.next = end
	t.mu.Unlock()
	if err := wait(ctx, time.Until(at)); err != nil {
		t.mu.Lock()
		if t.next.Equal(end) {
			t.next = at
		}
		t.mu.Unlock()
		return err
	}
	return nil
}

// Send sends request to the first relay, and to the following relays when one is unavailable for
// it: it cannot be reached, answers with a redirect or a server error (HTTP 5xx), declares or
// sends an answer longer than the core's limit, or stays rate limited. The outcome is the last
// relay's: its error, or its server error's answer.
//
// For /transaction/submit, Send moves to the next relay only when no connection could be
// established, the node says that it did not read the transactions (node_syncing or not_supported)
// or the relay stays rate limited (HTTP 429): a dropped connection, any other server error, a
// redirect, or an oversized answer is returned at once so an uncertain submission is not sent to
// another relay.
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
// one that cannot be reached, and the next is tried. The outcome is then the last relay's error.
func (t *Transport) sendFrom(ctx context.Context, request NodeRequest, gate func(context.Context, string) error) (NodeResponse, string, error) {
	return t.tryRelays(ctx, gate, isSubmitRequest(request), func(url string) (NodeResponse, bool, error) {
		return t.attemptOnce(ctx, url, request, nil)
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
	var last error
	var answer *NodeResponse
	var answerFrom string
	for _, relay := range t.relays {
		if gate != nil {
			if err := gate(ctx, relay); err != nil {
				if ctx.Err() != nil {
					return NodeResponse{}, "", ctx.Err()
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
			last, answer = err, nil
			if response.Status != 0 {
				answer, answerFrom = &response, relay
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
		last, answer = err, nil
	}
	if answer != nil {
		return *answer, answerFrom, last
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
	response, _, err := t.attemptOnce(ctx, relay, request, retried)
	return response, err
}

// attemptOnce sends request to relay alone and also reports whether the relay certainly did not
// take the request (no connection could be established, the node answered before it read the
// request, or the relay stayed rate limited with HTTP 429).
func (t *Transport) attemptOnce(ctx context.Context, relay string, request NodeRequest, retried *bool) (NodeResponse, bool, error) {
	allowBackoff := retried == nil || !*retried
	for attempt := uint32(0); ; attempt++ {
		if err := t.throttle(ctx); err != nil {
			return NodeResponse{}, false, err
		}
		response, unsent, err := t.fetch(ctx, relay, request)
		if err != nil {
			return NodeResponse{}, unsent, err
		}
		if response.Status != http.StatusTooManyRequests {
			return response, refusedUnread(response), nil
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
			return NodeResponse{}, false, err
		}
		if delay == nil || *delay > t.limits.MaxRetryAfterMs || !allowBackoff {
			details, _ := json.Marshal(map[string]any{"retryAfterSeconds": seconds})
			return NodeResponse{}, true, &Error{Code: "RateLimited", Message: "rate limited by the node", Details: details}
		}
		if retried != nil {
			*retried = true
		}
		if err = t.pause(ctx, time.Duration(*delay)*time.Millisecond); err != nil {
			return NodeResponse{}, false, err
		}
	}
}

// refusedUnread reports whether response is an error the node gives before it reads a submission:
// node_syncing (code 4000, HTTP 503) or not_supported (code 5003, HTTP 501).
func refusedUnread(response NodeResponse) bool {
	if response.Status != http.StatusServiceUnavailable && response.Status != http.StatusNotImplemented {
		return false
	}
	var node struct {
		Code uint32 `json:"code"`
	}
	if json.Unmarshal([]byte(response.Body), &node) != nil {
		return false
	}
	return response.Status == http.StatusServiceUnavailable && node.Code == 4000 ||
		response.Status == http.StatusNotImplemented && node.Code == 5003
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

// fetch makes one HTTP exchange with relay. unsent is true only when err proves that no connection
// was established to the requested URL before any request bytes were sent.
func (t *Transport) fetch(ctx context.Context, relay string, request NodeRequest) (NodeResponse, bool, error) {
	var body io.Reader
	if request.Body != nil {
		body = strings.NewReader(*request.Body)
	}
	target := relay + request.Target
	req, err := http.NewRequestWithContext(ctx, request.Method, target, body)
	if err != nil {
		return NodeResponse{}, false, err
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
	// A request that asked for a connection and never got one was not sent: the host does not answer,
	// or the TLS handshake failed. One whose headers were written may have arrived, even when the
	// HTTP client then sent it again by itself and could not connect.
	var asked, connected, wrote, responded atomic.Bool
	trace := &httptrace.ClientTrace{
		GetConn:              func(string) { asked.Store(true) },
		GotConn:              func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteHeaders:         func() { wrote.Store(true) },
		GotFirstResponseByte: func() { responded.Store(true) },
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	res, err := t.options.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return NodeResponse{}, false, ctx.Err()
		}
		unsent := !responded.Load() && !wrote.Load() &&
			(asked.Load() && !connected.Load() || dialFailed(err, req.URL.String()))
		return NodeResponse{}, unsent, unavailable(request.Method+" "+target, err)
	}
	// A doer that followed a redirect by itself answers from another URL than the one asked: its
	// answer is not the relay's, and is refused as the redirect it came from.
	if res.Request != nil && res.Request.URL != nil && res.Request.URL.String() != req.URL.String() {
		_ = res.Body.Close()
		return NodeResponse{}, false, &Error{Code: "NodeUnavailable", Message: fmt.Sprintf("%s %s was answered from another URL: the HTTP client followed a redirect, which the transport does not allow", request.Method, target)}
	}
	// A redirect would take the request to a host the profile does not name: the relay is
	// unavailable for the request, as one that cannot be reached, and its body is not read.
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		_ = res.Body.Close()
		return NodeResponse{}, false, &Error{Code: "NodeUnavailable", Message: fmt.Sprintf("%s %s answered with a redirect (HTTP %d), which the transport does not follow", request.Method, target, res.StatusCode)}
	}
	data, err := t.read(ctx, res, request.Method+" "+target)
	if err != nil {
		return NodeResponse{}, false, err
	}
	// The core reads a body as UTF-8 text, and JSON would carry other bytes to it as U+FFFD. A
	// successful answer that is not UTF-8 is refused here as the core refuses it. An error status
	// keeps its meaning, without the body's text, which the core does not read either.
	if !utf8.Valid(data) {
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			reason := fmt.Sprintf("HTTP %d: not UTF-8", res.StatusCode)
			details, _ := json.Marshal(map[string]string{"reason": reason})
			return NodeResponse{}, false, &Error{Code: "BadResponse", Message: "the node's response cannot be used: " + reason, Details: details}
		}
		data = nil
	}
	response := NodeResponse{Status: uint16(res.StatusCode), Body: string(data), Headers: make([][2]string, 0, len(res.Header))}
	for k, values := range res.Header {
		for _, v := range values {
			response.Headers = append(response.Headers, [2]string{k, v})
		}
	}
	return response, false, nil
}

// dialFailed reports whether err proves no connection was established to targetURL before any
// request bytes were sent. An error naming a different URL (from a client that followed a
// redirect) or any error that does not unwrap to a dial or DNS lookup failure returns false so
// uncertain outcomes are never treated as unsent.
func dialFailed(err error, targetURL string) bool {
	var urlErr *neturl.Error
	if errors.As(err, &urlErr) && urlErr.URL != "" && urlErr.URL != targetURL {
		return false
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return op.Op == "dial"
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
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
