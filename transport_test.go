package iceroot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// testRelay is a relay that answers GET /api/ping with a small JSON object. answer, when it
// returns true, has answered a request in place of that. The paths asked for are kept in order.
type testRelay struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	answer func(w http.ResponseWriter, r *http.Request) bool
}

const pong = `{"data":{"pong":true}}`

func newTestRelay(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) *testRelay {
	t.Helper()
	relay := &testRelay{answer: answer}
	relay.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relay.mu.Lock()
		relay.paths = append(relay.paths, r.URL.Path)
		relay.mu.Unlock()
		if relay.answer != nil && relay.answer(w, r) {
			return
		}
		if r.URL.Path != "/api/ping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(pong))
	}))
	t.Cleanup(relay.Close)
	return relay
}

// asked returns how many times the relay was asked for path.
func (r *testRelay) asked(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.paths {
		if p == path {
			n++
		}
	}
	return n
}

var ping = NodeRequest{Method: "GET", Target: "/ping", Headers: [][2]string{}}

// transportOf makes the transport of the relays, with no pacing.
func transportOf(t *testing.T, s *SDK, o TransportOptions, relays ...string) *Transport {
	t.Helper()
	o.MinInterval = -1
	transport, err := s.NewTransport(context.Background(), IDDevnet(relays...), o)
	if err != nil {
		t.Fatal(err)
	}
	return transport
}

// Every request names Accept-Encoding: identity, so that answers are read as the relay sends them
// and Go's transport, or an application's, does not decompress them.
func TestRequestsNameTheIdentityEncoding(t *testing.T) {
	s := testSDK(t)
	var encodings sync.Map
	relay := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		encodings.Store(r.Header.Get("Accept-Encoding"), true)
		return false
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The SDK's own client, and an application's client with Go's default transport, which
	// decompresses unless the request names its own Accept-Encoding.
	for _, client := range []HTTPDoer{nil, &http.Client{}} {
		transport := transportOf(t, s, TransportOptions{HTTP: client}, relay.URL+"/api")
		if _, err := transport.Send(ctx, ping); err != nil {
			t.Fatalf("client %T: %v", client, err)
		}
	}
	seen := 0
	encodings.Range(func(key, _ any) bool {
		seen++
		if key != "identity" {
			t.Errorf("a request asked for Accept-Encoding %q", key)
		}
		return true
	})
	if seen != 1 {
		t.Fatalf("%d encodings were asked for", seen)
	}
}

func TestACallersHeaderKeepsToTheRulesInAnySpelling(t *testing.T) {
	s := testSDK(t)
	body := "{}"
	post := NodeRequest{Method: "POST", Target: "/ping", Body: &body, Headers: [][2]string{{"Content-Type", "application/json"}, {"Accept", "application/json"}}}
	for _, test := range []struct {
		name   string
		given  http.Header
		header string
		want   []string
	}{
		{"canonical encoding", http.Header{"Accept-Encoding": {"gzip"}}, "Accept-Encoding", []string{"identity"}},
		{"lower-case encoding", http.Header{"accept-encoding": {"gzip"}}, "Accept-Encoding", []string{"identity"}},
		{"upper-case encodings", http.Header{"ACCEPT-ENCODING": {"br", "gzip"}}, "Accept-Encoding", []string{"identity"}},
		{"lower-case type", http.Header{"content-type": {"text/plain"}}, "Content-Type", []string{"application/json"}},
		{"lower-case accept", http.Header{"accept": {"text/html"}}, "Accept", []string{"application/json"}},
		{"a header of the caller's own", http.Header{"x-token": {"a", "b"}}, "X-Token", []string{"a", "b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			given := test.given.Clone()
			var got []string
			relay := newTestRelay(t, func(_ http.ResponseWriter, r *http.Request) bool {
				got = r.Header.Values(test.header)
				return false
			})
			transport := transportOf(t, s, TransportOptions{Headers: test.given}, relay.URL+"/api")
			if _, err := transport.Send(context.Background(), post); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("%s = %q, want %q", test.header, got, test.want)
			}
			if !reflect.DeepEqual(test.given, given) {
				t.Errorf("the caller's headers were changed to %v", test.given)
			}
		})
	}
}

func TestTransportSendsToTheRelayAndReadsTheAnswer(t *testing.T) {
	s := testSDK(t)
	var seen atomic.Value
	relay := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		seen.Store(r.Header.Clone())
		return false
	})
	// A relay URL may end in a slash; the core writes it without.
	transport := transportOf(t, s, TransportOptions{Headers: http.Header{"X-Test-Transport": []string{"present"}}}, relay.URL+"/api/")
	if got := transport.Relays(); len(got) != 1 || got[0] != relay.URL+"/api" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := ping
	request.Headers = [][2]string{{"X-Request", "one"}}
	response, err := transport.Send(ctx, request)
	if err != nil || response.Status != 200 || response.Body != pong {
		t.Fatal(response, err)
	}
	header := seen.Load().(http.Header)
	if header.Get("X-Test-Transport") != "present" || header.Get("X-Request") != "one" || header.Get("Accept-Encoding") != "identity" {
		t.Fatal(header)
	}
	var decoded struct {
		Data struct {
			Pong bool `json:"pong"`
		} `json:"data"`
	}
	if err = DecodeJSON([]byte(response.Body), &decoded); err != nil || !decoded.Data.Pong {
		t.Fatal(err)
	}
}

func TestATransportNeedsARelay(t *testing.T) {
	s := testSDK(t)
	if _, err := s.NewTransport(context.Background(), IDDevnet(), TransportOptions{}); errorCode(err) != "NodeUnavailable" {
		t.Fatal(err)
	}
}

// rateLimitedRelay is a relay that, while after is not empty, answers with HTTP 429 and that
// Retry-After ("none" sends no Retry-After).
func rateLimitedRelay(t *testing.T, after *atomic.Value) *testRelay {
	after.Store("")
	return newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		value := after.Load().(string)
		if value == "" {
			return false
		}
		if value != "none" {
			w.Header().Set("Retry-After", value)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
}

func TestRetryAfterLongerThanAMinuteMovesToTheNextRelay(t *testing.T) {
	s := testSDK(t)
	var after atomic.Value
	first := rateLimitedRelay(t, &after)
	second := newTestRelay(t, nil)
	transport := transportOf(t, s, TransportOptions{}, first.URL+"/api", second.URL+"/api")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, value := range []string{"61", "4000000000"} {
		after.Store(value)
		started := time.Now()
		response, err := transport.Send(ctx, ping)
		if err != nil || response.Body != pong {
			t.Fatalf("Retry-After %q: %v %v", value, response, err)
		}
		if elapsed := time.Since(started); elapsed > 10*time.Second {
			t.Fatalf("Retry-After %q: took %s", value, elapsed)
		}
	}
	if second.asked("/api/ping") != 2 {
		t.Fatal(second.paths)
	}
}

// With no other relay, the error is the core's reading of the last answer: RateLimited, with the
// node's wait in the details.
func TestRateLimitedByTheLastRelay(t *testing.T) {
	s := testSDK(t)
	var after atomic.Value
	relay := rateLimitedRelay(t, &after)
	transport := transportOf(t, s, TransportOptions{}, relay.URL+"/api")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	after.Store("4000000000")
	_, err := transport.Send(ctx, ping)
	var got *Error
	if !errors.As(err, &got) || got.Code != "RateLimited" || string(got.Details) != `{"retryAfterSeconds":4000000000}` {
		t.Fatal(err)
	}
}

func TestWaitsAfterHTTP429AreTheCoreBackoff(t *testing.T) {
	s := testSDK(t)
	var limited atomic.Int32
	var after atomic.Value
	after.Store("")
	first := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		if limited.Load() == 0 {
			return false
		}
		limited.Add(-1)
		if value := after.Load().(string); value != "" {
			w.Header().Set("Retry-After", value)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	second := newTestRelay(t, nil)
	transport := transportOf(t, s, TransportOptions{}, first.URL+"/api", second.URL+"/api")
	ctx := context.Background()
	var waits []time.Duration
	transport.pause = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	for _, c := range []struct {
		after   string
		limited int32
		waits   []time.Duration
		second  bool
	}{
		// The node's longer wait, then an answer from the same relay.
		{"9", 1, []time.Duration{9 * time.Second}, false},
		// 2 s doubling, three retries, then the next relay.
		{"", 100, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		{"0", 100, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		// A wait the core reads no number from is no wait asked for.
		{"Wed, 21 Oct 2037 07:28:00 GMT", 100, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		{"60", 100, []time.Duration{time.Minute, time.Minute, time.Minute}, true},
		{"61", 100, nil, true},
	} {
		waits = nil
		after.Store(c.after)
		limited.Store(c.limited)
		asked := second.asked("/api/ping")
		response, err := transport.Send(ctx, ping)
		if err != nil || response.Body != pong {
			t.Fatal(c.after, err)
		}
		if fmt.Sprint(waits) != fmt.Sprint(c.waits) || (second.asked("/api/ping") > asked) != c.second {
			t.Fatalf("Retry-After %q: waits %v, second relay asked %v", c.after, waits, second.asked("/api/ping") > asked)
		}
		limited.Store(0)
	}
}

// A relay that cannot be reached is skipped, and the transport is told which relay failed only
// through the last error when none answers.
func TestAnUnavailableRelayIsSkipped(t *testing.T) {
	s := testSDK(t)
	first := newTestRelay(t, nil)
	second := newTestRelay(t, nil)
	transport := transportOf(t, s, TransportOptions{}, first.URL+"/api", second.URL+"/api")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first.Close()
	response, err := transport.Send(ctx, ping)
	if err != nil || response.Body != pong || second.asked("/api/ping") != 1 {
		t.Fatal(response, err)
	}
	second.Close()
	_, err = transport.Send(ctx, ping)
	var e *Error
	if !errors.As(err, &e) || e.Code != "NodeUnavailable" {
		t.Fatal(err)
	}
	// The transport's reason is kept in the details, apart from the message.
	var details struct {
		Reason string `json:"reason"`
	}
	if err = json.Unmarshal(e.Details, &details); err != nil || details.Reason == "" || utf8.RuneCountInString(details.Reason) > maxNodeText+1 {
		t.Fatal(string(e.Details), err)
	}
}

func TestARelayThatAnswersWithAServerErrorOrARedirectIsSkipped(t *testing.T) {
	s := testSDK(t)
	elsewhere := newTestRelay(t, nil)
	var mode atomic.Value
	mode.Store("")
	first := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch mode.Load().(string) {
		case "503":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"statusCode":503,"error":"Service Unavailable","message":"busy"}`))
			return true
		case "redirect":
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusFound)
			return true
		}
		return false
	})
	second := newTestRelay(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	transport := transportOf(t, s, TransportOptions{}, first.URL+"/api", second.URL+"/api")
	// A server error, then a redirect, which is never followed: the next relay answers.
	for i, value := range []string{"503", "redirect"} {
		mode.Store(value)
		response, err := transport.Send(ctx, ping)
		if err != nil || response.Body != pong {
			t.Fatalf("%s: %v %v", value, response, err)
		}
		if second.asked("/api/ping") != i+1 {
			t.Fatal(value, second.paths)
		}
	}
	if elsewhere.asked("/api/ping") != 0 {
		t.Fatal("the redirect was followed")
	}
	// With no other relay, the server error is the answer, for the core to read, and a redirect
	// is NodeUnavailable.
	only := transportOf(t, s, TransportOptions{}, first.URL+"/api")
	mode.Store("503")
	response, err := only.Send(ctx, ping)
	if err != nil || response.Status != 503 {
		t.Fatal(response, err)
	}
	mode.Store("redirect")
	if _, err = only.Send(ctx, ping); errorCode(err) != "NodeUnavailable" || !strings.Contains(err.Error(), "redirect") {
		t.Fatal(err)
	}
}

// A relay whose answer is an error status that is not 429 or 5xx is the answer: the caller reads
// it, and no other relay is asked.
func TestAnErrorAnswerIsNotRetriedOnAnotherRelay(t *testing.T) {
	s := testSDK(t)
	first := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"statusCode":404,"error":"Not Found","message":"unknown"}`))
		return true
	})
	second := newTestRelay(t, nil)
	transport := transportOf(t, s, TransportOptions{}, first.URL+"/api", second.URL+"/api")
	response, err := transport.Send(context.Background(), ping)
	if err != nil || response.Status != 404 || second.asked("/api/ping") != 0 {
		t.Fatal(response, err)
	}
}

func TestTransportCancellation(t *testing.T) {
	s := testSDK(t)
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	transport := transportOf(t, s, TransportOptions{HTTP: server.Client()}, server.URL+"/api")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := transport.Send(ctx, ping); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	<-started
}

func TestPacingSpacesTheRequests(t *testing.T) {
	s := testSDK(t)
	relay := newTestRelay(t, nil)
	transport, err := s.NewTransport(context.Background(), IDDevnet(relay.URL+"/api"), TransportOptions{MinInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for range 3 {
		if _, err = transport.Send(context.Background(), ping); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("3 requests took %s", elapsed)
	}
}

func TestNodeText(t *testing.T) {
	for text, want := range map[string]string{
		"plain text":                "plain text",
		"a\u202eb\nc":               `a\u{202e}b\u{a}c`,
		"a\u00adb\u2003c":           `a\u{ad}b\u{2003}c`,
		"":                          "",
		"a\uFFFDb":                  "a\uFFFDb",
		strings.Repeat("\u00e9", 5): strings.Repeat("\u00e9", 5),
	} {
		if got := nodeText(text); got != want {
			t.Errorf("nodeText(%q) = %q, want %q", text, got, want)
		}
	}
	long := nodeText(strings.Repeat("\u00e9", 500))
	if utf8.RuneCountInString(long) != 201 || !strings.HasSuffix(long, "\u2026") {
		t.Fatal(long)
	}
	// An escape is not cut: it is left out whole.
	if cut := nodeText(strings.Repeat("x", 195) + "\u202e"); cut != strings.Repeat("x", 195)+"\u2026" {
		t.Fatal(cut)
	}
}

// The limits the transport keeps are the core's, read from the module.
func TestTransportKeepsTheCoresLimits(t *testing.T) {
	s := testSDK(t)
	relay := newTestRelay(t, nil)
	transport := transportOf(t, s, TransportOptions{}, relay.URL+"/api")
	if transport.limits.MaxResponseBytes != 8<<20 || transport.limits.MaxRetryAfterMs != 60_000 {
		t.Fatal(transport.limits)
	}
}

// A request that is canceled while it waits for its turn gives the turn back: the next request is
// not delayed by one that was never sent.
func TestACanceledRequestGivesBackItsSlot(t *testing.T) {
	s := testSDK(t)
	relay := newTestRelay(t, nil)
	const spacing = 400 * time.Millisecond
	transport, err := s.NewTransport(context.Background(), IDDevnet(relay.URL+"/api"), TransportOptions{MinInterval: spacing})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err = transport.Send(context.Background(), ping); err != nil {
		t.Fatal(err)
	}
	// The second request would wait for the first's spacing, and is canceled while it waits.
	waiting, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err = transport.Send(waiting, ping); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the waiting request: %v", err)
	}
	// One that was canceled before it started reserves nothing either.
	done, stop := context.WithCancel(context.Background())
	stop()
	if _, err = transport.Send(done, ping); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled request: %v", err)
	}
	if _, err = transport.Send(context.Background(), ping); err != nil {
		t.Fatal(err)
	}
	// The third request took the second turn, one spacing after the first, and not the third.
	if elapsed := time.Since(started); elapsed < spacing-50*time.Millisecond || elapsed > spacing+250*time.Millisecond {
		t.Fatalf("the request after two canceled ones was sent after %s, want about %s", elapsed, spacing)
	}
}

// Requests that are canceled while they queue for their turn delay the next one by nothing, however many they are
// and in whatever order they end.
func TestCanceledRequestsInAQueueGiveBackTheirSlots(t *testing.T) {
	s := testSDK(t)
	const spacing = 400 * time.Millisecond
	const queued = 20
	for _, order := range []struct {
		name    string
		timeout func(int) time.Duration
	}{
		{"together", func(int) time.Duration { return 60 * time.Millisecond }},
		{"first to last", func(i int) time.Duration { return time.Duration(40+2*i) * time.Millisecond }},
		{"last to first", func(i int) time.Duration { return time.Duration(40+2*(queued-i)) * time.Millisecond }},
	} {
		t.Run(order.name, func(t *testing.T) {
			relay := newTestRelay(t, nil)
			transport, err := s.NewTransport(context.Background(), IDDevnet(relay.URL+"/api"), TransportOptions{MinInterval: spacing})
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if _, err = transport.Send(context.Background(), ping); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, queued)
			for i := range queued {
				waiting, cancel := context.WithTimeout(context.Background(), order.timeout(i))
				defer cancel()
				go func() {
					_, err := transport.Send(waiting, ping)
					ended <- err
				}()
			}
			for range queued {
				if err := <-ended; !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("a queued request: %v", err)
				}
			}
			if _, err = transport.Send(context.Background(), ping); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(started); elapsed < spacing-50*time.Millisecond || elapsed > spacing+250*time.Millisecond {
				t.Fatalf("the request after %d canceled ones was sent after %s, want about %s", queued, elapsed, spacing)
			}
		})
	}
}

func TestDecodeJSONTakesOneDocument(t *testing.T) {
	var out struct {
		Height json.Number `json:"height"`
	}
	if err := DecodeJSON([]byte("{\"height\": 18446744073709551615}\n\t "), &out); err != nil || out.Height.String() != "18446744073709551615" {
		t.Fatalf("one document with white space after it: %v %v", out, err)
	}
	for _, text := range []string{`{"height":1} {"height":2}`, `{"height":1}{"height":2}`, `{"height":1} x`, `{"height":1} 7`} {
		out.Height = ""
		if err := DecodeJSON([]byte(text), &out); err == nil {
			t.Errorf("%q was accepted with height %s", text, out.Height)
		}
	}
}

// The transport follows no redirect, whatever client the application gives it: an ordinary client
// would send the request to the host the relay names, and a doer that follows one by itself has
// its answer refused.
func TestASuppliedClientFollowsNoRedirect(t *testing.T) {
	s := testSDK(t)
	elsewhere := newTestRelay(t, nil)
	relay := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, elsewhere.URL+"/api/ping", http.StatusFound)
		return true
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// A client with Go's default policy, which follows up to ten redirects.
	transport := transportOf(t, s, TransportOptions{HTTP: &http.Client{}}, relay.URL+"/api")
	if _, err := transport.Send(ctx, ping); errorCode(err) != "NodeUnavailable" || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("an ordinary client: %v", err)
	}
	if elsewhere.asked("/api/ping") != 0 {
		t.Fatalf("the redirect target was asked %d times", elsewhere.asked("/api/ping"))
	}
	// The caller's own client is not changed.
	own := &http.Client{Timeout: time.Minute}
	transportOf(t, s, TransportOptions{HTTP: own}, relay.URL+"/api")
	if own.CheckRedirect != nil {
		t.Fatal("the supplied client was modified")
	}

	// A doer that is not an *http.Client and follows redirects itself: the answer comes from
	// another URL and is refused.
	following := doerFunc(func(request *http.Request) (*http.Response, error) { return http.DefaultClient.Do(request) })
	transport = transportOf(t, s, TransportOptions{HTTP: following}, relay.URL+"/api")
	if _, err := transport.Send(ctx, ping); errorCode(err) != "NodeUnavailable" || !strings.Contains(err.Error(), "another URL") {
		t.Fatalf("a doer that follows redirects: %v", err)
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(request *http.Request) (*http.Response, error) { return f(request) }

// A caller can instrument a client with a custom transport and allow redirects for
// its own traffic. SDK requests must still stop at the original relay.
func TestRedirectWithCustomRoundTripper(t *testing.T) {
	s := testSDK(t)
	target := newTestRelay(t, nil)
	relay := newTestRelay(t, func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, target.URL+"/api/ping", http.StatusTemporaryRedirect)
		return true
	})
	var trips, redirects atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			trips.Add(1)
			return http.DefaultTransport.RoundTrip(r)
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			redirects.Add(1)
			return nil
		},
	}
	transport := transportOf(t, s, TransportOptions{HTTP: client}, relay.URL+"/api")
	if _, err := transport.Send(t.Context(), ping); errorCode(err) != "NodeUnavailable" || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected a refused redirect, got %v", err)
	}
	if trips.Load() != 1 || redirects.Load() != 0 || target.asked("/api/ping") != 0 {
		t.Fatalf("trips %d, redirects %d, target requests %d", trips.Load(), redirects.Load(), target.asked("/api/ping"))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHistoryFollowsTheCheckedRelayOnFailover(t *testing.T) {
	ctx := t.Context()
	options := historyFixture(t, "options.history.relay")
	unavailable := finFixture(t, "error-node-syncing.answer.json")
	relay, transport, _ := connectHistory(t,
		historyExchange{"one.example", "/network/options", false, 200, options},
		historyExchange{"one.example", "/block", true, 503, unavailable},
		historyExchange{"two.example", "/network/configuration", false, 200, finFixture(t, "network-configuration.answer.json")},
		historyExchange{"two.example", "/block", false, 200, historyCapture(t, "7")},
		historyExchange{"one.example", "/block", true, 503, unavailable},
		historyExchange{"two.example", "/block", false, 400, historyFixture(t, "error-history-version-required")},
		historyExchange{"two.example", "/network/options", false, 200, options},
		historyExchange{"two.example", "/block", true, 200, historyFixture(t, "block.mixed")},
	)
	if _, err := relay.Read(ctx, transport, "networkOptions", nil); err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{2, 4} {
		answer, err := relay.Read(ctx, transport, "block", map[string]any{"block": map[string]int{"index": 2}, "includeRaw": true})
		var block struct {
			Block struct{ Transactions []IDNodeTransaction }
		}
		if err != nil || json.Unmarshal(answer, &block) != nil || len(block.Block.Transactions) != count {
			t.Fatalf("expected %d transactions from the second relay: %v", count, err)
		}
	}
}

func TestHistoryRetryDoesNotMultiplyRateLimitRetries(t *testing.T) {
	ctx := t.Context()
	refusal := historyExchange{"one.example", "/block", false, 400, historyFixture(t, "error-history-version-required")}
	limited := historyExchange{"one.example", "/block", false, 429, nil}
	relay, transport, _ := connectHistory(t, limited, refusal)
	transport.pause = func(context.Context, time.Duration) error { return nil }
	_, err := relay.Read(ctx, transport, "block", nil)
	checkHistoryRefusal(t, err, "history_version_required")
	limited.version = true
	relay, transport, _ = connectHistory(t, refusal,
		historyExchange{"one.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")}, limited)
	if _, err = relay.Read(ctx, transport, "block", nil); errorCode(err) != "RateLimited" {
		t.Fatalf("rate-limited retry: %v", err)
	}
}

func TestOnlyTheExactHistoryRefusalRefreshesOptions(t *testing.T) {
	required := string(historyFixture(t, "error-history-version-required"))
	for _, body := range []string{
		strings.Replace(required, `"history_version"`, `"include_raw"`, 1),
		strings.NewReplacer("1000", "1001", "invalid_request", "network_mismatch").Replace(required),
		strings.Replace(required, "history_version_required", "bad_flag", 1),
	} {
		relay, transport, _ := connectHistory(t, historyExchange{"one.example", "/block", false, 400, []byte(body)})
		if _, err := relay.Read(t.Context(), transport, "block", nil); errorCode(err) != "Node" {
			t.Fatalf("unrelated refusal: %v", err)
		}
	}
}

func TestUnconfiguredBlockKeepsTheTransportBackoff(t *testing.T) {
	limited := historyExchange{"one.example", "/block", false, 429, nil}
	relay, transport, replay := connectHistory(t, limited, limited,
		historyExchange{"one.example", "/block", false, 200, historyCapture(t, "7")})
	var sleeps finSleeps
	transport.pause = sleeps.sleep
	_, err := relay.Read(t.Context(), transport, "block", map[string]any{"block": map[string]int{"index": 2}, "includeRaw": true})
	if err != nil || len(sleeps.asked) != 2 || replay.bodies[1] != replay.bodies[2] || replay.bodies[1] != replay.bodies[3] {
		t.Fatalf("unconfigured backoff: %v, %v", sleeps.asked, err)
	}
}
