package iceroot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The wait for a transaction to be final, over the Go transport and the embedded module. The relay
// is a local server that answers with the recorded and hand-written answers of the node API in
// testdata/v2 (byte for byte copies of the Rust client's fixtures): the transaction's views in its
// block, the network status, the configuration. Nothing sleeps for real: the wait's Sleep is recorded.

const (
	finGenesis = "745c690eeb2919b8eb82643a220ac49d880e8765d9bc134aa88ca69e0c7d30eb"
	finTip     = "a6e1edb0c522f458fa609ad9d1c8afbc3690da80b37ff91f383bbfbf6d48ccbe"
	finTx      = "ab5de93e311dd1430b1c69616b8b693028ba985dcfaef649f9a8071256f3c378"
	finGenTx   = "11d2fd5720628553308b0008d5b4b746246847f1e2426da7161a0a7887ef266c"
)

func finFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "v2", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// finRoute is one answer of a route: a fixture (or, when it begins with "<", the page itself), a status
// and, after a rate limit, the Retry-After.
type finRoute struct {
	file       string
	status     int
	retryAfter string
}

// finRelay serves the routes in turn (the last answer stays) and keeps the paths asked, in order.
type finRelay struct {
	*httptest.Server
	mu     sync.Mutex
	routes map[string][]finRoute
	paths  []string
}

func newFinRelay(t *testing.T, routes map[string][]finRoute) *finRelay {
	t.Helper()
	relay := &finRelay{routes: routes}
	relay.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		relay.paths = append(relay.paths, r.URL.Path)
		queue := relay.routes[r.URL.Path]
		if len(queue) == 0 {
			http.NotFound(w, r)
			return
		}
		next := queue[0]
		if len(queue) > 1 {
			relay.routes[r.URL.Path] = queue[1:]
		}
		w.Header().Set("Content-Type", "application/json")
		if next.retryAfter != "" {
			w.Header().Set("Retry-After", next.retryAfter)
		}
		status := next.status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if strings.HasPrefix(next.file, "<") { // a page of a web server in front of the relay, not a file
			_, _ = w.Write([]byte(next.file))
			return
		}
		_, _ = w.Write(finFixture(t, next.file))
	}))
	t.Cleanup(relay.Close)
	return relay
}

// asked returns the paths below /api the relay was asked for, in order.
func (r *finRelay) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.paths))
	for i, p := range r.paths {
		out[i] = p[len("/api"):]
	}
	return out
}

// finChain loads the devnet description of the recorded answers on a profile that pins its chain and
// names the relay, and makes its transport without pacing.
func finChain(t *testing.T, s *SDK, relay *finRelay) (*IDChain, *Transport) {
	t.Helper()
	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{relay.URL + "/api"}, ChainID: "27668", GenesisHash: finGenesis})
	chain, err := s.LoadIDChain(context.Background(), profile, idNetwork(t, "iceroot-devnet", finGenesis))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Release(context.Background()) })
	transport, err := s.NewTransport(context.Background(), profile, TransportOptions{MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	return chain, transport
}

// finSleeps records the pauses a wait asked for and returns at once.
type finSleeps struct{ asked []time.Duration }

func (f *finSleeps) sleep(ctx context.Context, d time.Duration) error {
	f.asked = append(f.asked, d)
	return ctx.Err()
}

var finTipBlock = BlockIdentifier{Index: 2, Hash: finTip}
var finGenesisBlock = BlockIdentifier{Index: 1, Hash: finGenesis}

func TestWaitFinalRunsFromAKnownBlockToFinalAndSleepsBetweenRequestsOnly(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.pending.answer.json"}, {file: "block-transaction.pending-final.answer.json"}},
		"/api/network/status":        {{file: "network-status.enforced.answer.json"}, {file: "network-status.enforced-two.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finTx, FinalityWaitOptions{Block: &finTipBlock, Sleep: sleeps.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Final || result.Block != finTipBlock || result.Reason != "" {
		t.Fatalf("result %+v", result)
	}
	// The configuration, then what the module names: the transaction in its block (not final), the
	// finalized height twice (below the block, then at it), the transaction again (final).
	want := []string{"/network/configuration", "/block/transaction", "/network/status", "/network/status", "/block/transaction"}
	if got := relay.asked(); !slices.Equal(got, want) {
		t.Fatalf("asked %v, want %v", got, want)
	}
	// One pause after each answer that asked for more, none before the first request or after the last answer.
	if !slices.Equal(sleeps.asked, []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalIsFinalAtTheFirstReadingOfABlockAtOrBelowTheFinalizedHeight(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.enforced.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Interval: 500 * time.Millisecond, Sleep: sleeps.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Final || result.Block != finGenesisBlock {
		t.Fatalf("result %+v", result)
	}
	if len(sleeps.asked) != 0 {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalOnANetworkWithoutFinalityEndsWithItsReasonAndNeverReadsFinal(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleeps.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if result.Final || result.Reason != FinalityNotEnforced {
		t.Fatalf("result %+v", result)
	}
	if len(sleeps.asked) != 0 {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalFromThePoolEndsWithTheBlockUnknownOnceThePoolLetsGo(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/mempool/transaction":   {{file: "mempool-transaction.answer.json"}, {file: "error-transaction-not-found.answer.json", status: http.StatusNotFound}},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finTx, FinalityWaitOptions{Sleep: sleeps.sleep, Interval: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if result.Final || result.Reason != FinalityBlockUnknown {
		t.Fatalf("result %+v", result)
	}
	// The pool still had it at the first request: one pause, and the second answer was the end.
	if !slices.Equal(sleeps.asked, []time.Duration{time.Second}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
	if got := relay.asked(); !slices.Equal(got, []string{"/network/configuration", "/mempool/transaction", "/mempool/transaction"}) {
		t.Fatalf("asked %v", got)
	}
}

func TestWaitFinalSaysTheBlockIsUnknownWhenTheTransactionsBlockWasReplacedAndTheNodeHasOnlyTheOldOne(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "error-block-not-found.answer.json", status: http.StatusNotFound}},
		"/api/mempool/transaction":   {{file: "error-transaction-not-found.answer.json", status: http.StatusNotFound}},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finTx, FinalityWaitOptions{Block: &finTipBlock, Sleep: sleeps.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if result.Final || result.Reason != FinalityBlockUnknown {
		t.Fatalf("result %+v", result)
	}
	// The block is gone: the pool is asked, it has let go, and the wait ends without a pause after that answer.
	if got := relay.asked(); !slices.Equal(got, []string{"/network/configuration", "/block/transaction", "/mempool/transaction"}) {
		t.Fatalf("asked %v", got)
	}
	if !slices.Equal(sleeps.asked, []time.Duration{2 * time.Second}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalKeepsAskingWhileTheFinalizedHeightDoesNotMoveAndReleasesItsHandleWhenTheContextEnds(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.pending.answer.json"}},
		"/api/network/status":        {{file: "network-status.enforced.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	// A handle taken before and one after the wait show which handle the wait held.
	start := func() uint32 {
		var started struct {
			Handle uint32 `json:"handle"`
		}
		args := map[string]any{"profile": chain.profile, "network": chain.Name, "transaction": finTx}
		if err := s.call(context.Background(), "idFinalityWaitStart", args, &started); err != nil {
			t.Fatal(err)
		}
		return started.Handle
	}
	before := start()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var slept []time.Duration
	sleep := func(ctx context.Context, d time.Duration) error {
		slept = append(slept, d)
		if len(slept) == 3 {
			cancel()
		}
		return ctx.Err()
	}
	_, err := chain.WaitFinal(ctx, transport, finTx, FinalityWaitOptions{Block: &finTipBlock, Sleep: sleep})
	if err != context.Canceled {
		t.Fatalf("error %v", err)
	}
	// The transaction's view, then the same finalized height asked for again after each pause until the
	// context ended: the stall of the height never ends the wait by itself.
	if got := relay.asked(); !slices.Equal(got, []string{"/network/configuration", "/block/transaction", "/network/status", "/network/status"}) {
		t.Fatalf("asked %v", got)
	}
	if want := []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}; !slices.Equal(slept, want) {
		t.Fatalf("slept %v", slept)
	}
	after := start()
	if after != before+2 {
		t.Fatalf("handles %d then %d: the wait did not take the one between", before, after)
	}
	var request NodeRequest
	err = s.call(context.Background(), "idFinalityWaitRequest", map[string]any{"wait": before + 1}, &request)
	if errorCode(err) != "InvalidArgument" {
		t.Fatalf("the wait's handle is still held: %v", err)
	}
}

func TestWaitFinalAskedAgainOnANodeThatIsSyncingAndEndedByAnErrorThatRepeatingDoesNotMend(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/mempool/transaction": {
			{file: "error-node-syncing.answer.json", status: http.StatusServiceUnavailable},
			{file: "error-not-supported.answer.json", status: http.StatusNotImplemented},
		},
	})
	chain, transport := finChain(t, s, relay)
	var sleeps finSleeps
	_, err := chain.WaitFinal(context.Background(), transport, finTx, FinalityWaitOptions{Sleep: sleeps.sleep})
	var sdkErr *Error
	if code := errorCode(err); code != "Node" {
		t.Fatalf("error %v", err)
	}
	sdkErr = err.(*Error)
	var details struct {
		Status int `json:"status"`
	}
	if jsonErr := json.Unmarshal(sdkErr.Details, &details); jsonErr != nil || details.Status != http.StatusNotImplemented {
		t.Fatalf("details %s", sdkErr.Details)
	}
	if !slices.Equal(sleeps.asked, []time.Duration{2 * time.Second}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalAsksAgainAfterAPageOfAWebServerInFrontOfTheRelay(t *testing.T) {
	s := testSDK(t)
	const page = "<html><body>Bad Gateway</body></html>"
	for _, test := range []struct {
		status int
		sleeps []time.Duration
		code   string
	}{
		{http.StatusBadGateway, []time.Duration{2 * time.Second}, "Node"},
		{http.StatusServiceUnavailable, []time.Duration{2 * time.Second}, "Node"},
		{http.StatusGatewayTimeout, []time.Duration{2 * time.Second}, "Node"},
		{http.StatusInternalServerError, nil, "BadResponse"},
	} {
		relay := newFinRelay(t, map[string][]finRoute{
			"/api/network/configuration": {{file: "network-configuration.answer.json"}},
			"/api/mempool/transaction": {
				{file: page, status: test.status},
				{file: "error-not-supported.answer.json", status: http.StatusNotImplemented},
			},
		})
		chain, transport := finChain(t, s, relay)
		var sleeps finSleeps
		_, err := chain.WaitFinal(context.Background(), transport, finTx, FinalityWaitOptions{Sleep: sleeps.sleep})
		if code := errorCode(err); code != test.code || !slices.Equal(sleeps.asked, test.sleeps) {
			t.Fatalf("HTTP %d: error %v, slept %v", test.status, err, sleeps.asked)
		}
	}
}

func TestWaitFinalRefusesARelayOfAnotherChainBeforeAnythingOfItIsUsed(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.other-genesis.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.enforced.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	_, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: (&finSleeps{}).sleep})
	if code := errorCode(err); code != "WrongChain" {
		t.Fatalf("error %v", err)
	}
	if got := relay.asked(); !slices.Equal(got, []string{"/network/configuration"}) {
		t.Fatalf("asked %v", got)
	}
}

func TestWaitFinalEndsWithTheContextAndRefusesATransactionThatIsNotAHash(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.pending.answer.json"}},
		"/api/network/status":        {{file: "network-status.enforced.answer.json"}},
	})
	chain, transport := finChain(t, s, relay)
	ctx, cancel := context.WithCancel(context.Background())
	sleep := func(ctx context.Context, d time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_, err := chain.WaitFinal(ctx, transport, finTx, FinalityWaitOptions{Block: &finTipBlock, Sleep: sleep})
	if err != context.Canceled {
		t.Fatalf("error %v", err)
	}
	// The wait's handle was released: the module takes another wait and the same chain still works.
	if _, err = chain.WaitFinal(context.Background(), transport, "abc", FinalityWaitOptions{}); errorCode(err) != "InvalidArgument" {
		t.Fatalf("error %v", err)
	}
}

func TestFinalityCapabilitiesFollowTheRelaysConfigurationAndNothingElse(t *testing.T) {
	s := testSDK(t)
	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{"http://127.0.0.1:4003/api"}})
	on, err := s.FinalityCapabilities(context.Background(), profile, finFixture(t, "finality-configuration.answer.json"))
	if err != nil {
		t.Fatal(err)
	}
	off, err := s.FinalityCapabilities(context.Background(), profile, finFixture(t, "finality-configuration.not-enforced.answer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(on, "finality") || slices.Contains(off, "finality") {
		t.Fatalf("on %v off %v", on, off)
	}
	without := slices.DeleteFunc(slices.Clone(on), func(name string) bool { return name == "finality" })
	if !slices.Equal(without, off) {
		t.Fatalf("on %v off %v", on, off)
	}
	if _, err = s.FinalityCapabilities(context.Background(), profile, json.RawMessage(`{}`)); errorCode(err) != "InvalidArgument" {
		t.Fatalf("error %v", err)
	}
}

// A wait whose relay stops answering fails over to the next relay only after that relay's own
// configuration was held to the chain: a relay of another genesis is skipped, and a relay of the
// chain is asked for its configuration once.
// The transport gives up on a relay that names a wait of more than a minute. The wait for finality
// pauses instead, a minute at most, and asks the same again.
func TestWaitFinalWaitsOutARateLimitForAMinuteAtMost(t *testing.T) {
	s := testSDK(t)
	const configuration, view = "/api/network/configuration", "/api/block/transaction"
	limit := func(retryAfter string) finRoute {
		return finRoute{file: "<html><body>Too Many Requests</body></html>", status: http.StatusTooManyRequests, retryAfter: retryAfter}
	}
	for _, test := range []struct {
		name, route string
		limits      []finRoute
		interval    time.Duration
		sleeps      []time.Duration
	}{
		{"an hour", view, []finRoute{limit("3600")}, time.Millisecond, []time.Duration{time.Minute}},
		{"twice", view, []finRoute{limit("61"), limit("3600")}, 0, []time.Duration{time.Minute, time.Minute}},
		{"longer than a clock can hold", view, []finRoute{limit("18446744073709551615")}, -1, []time.Duration{time.Minute}},
		{"a longer interval of the caller", view, []finRoute{limit("3600")}, 5 * time.Minute, []time.Duration{5 * time.Minute}},
		{"while the configuration is read", configuration, []finRoute{limit("3600")}, 0, []time.Duration{time.Minute}},
	} {
		t.Run(test.name, func(t *testing.T) {
			routes := map[string][]finRoute{
				configuration: {{file: "network-configuration.answer.json"}},
				view:          {{file: "block-transaction.enforced.answer.json"}},
			}
			routes[test.route] = append(slices.Clone(test.limits), routes[test.route]...)
			relay := newFinRelay(t, routes)
			chain, transport := finChain(t, s, relay)
			var sleeps finSleeps
			result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Interval: test.interval, Sleep: sleeps.sleep})
			if err != nil || !result.Final || result.Block != finGenesisBlock {
				t.Fatalf("result %+v, error %v", result, err)
			}
			if !slices.Equal(sleeps.asked, test.sleeps) {
				t.Fatalf("slept %v", sleeps.asked)
			}
			if asked := len(relay.asked()); asked != 2+len(test.limits) {
				t.Fatalf("%d requests: %v", asked, relay.asked())
			}
		})
	}
}

// With several relays the next one is asked first; the wait pauses once all of them are rate limited.
func TestWaitFinalPausesOnlyOnceEveryRelayIsRateLimited(t *testing.T) {
	s := testSDK(t)
	limited := finRoute{file: "<html></html>", status: http.StatusTooManyRequests, retryAfter: "3600"}
	relayOf := func(views ...finRoute) *finRelay {
		return newFinRelay(t, map[string][]finRoute{
			"/api/network/configuration": {{file: "network-configuration.answer.json"}},
			"/api/block/transaction":     views,
		})
	}
	first, second := relayOf(limited), relayOf(limited, finRoute{file: "block-transaction.enforced.answer.json"})
	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{first.URL + "/api", second.URL + "/api"}, ChainID: "27668", GenesisHash: finGenesis})
	chain, err := s.LoadIDChain(context.Background(), profile, idNetwork(t, "iceroot-devnet", finGenesis))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Release(context.Background()) })
	transport, err := s.NewTransport(context.Background(), profile, TransportOptions{MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	var sleeps finSleeps
	result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleeps.sleep})
	if err != nil || !result.Final {
		t.Fatalf("result %+v, error %v", result, err)
	}
	if !slices.Equal(sleeps.asked, []time.Duration{time.Minute}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
	for _, relay := range []*finRelay{first, second} {
		if got := relay.asked(); !slices.Equal(got, []string{"/network/configuration", "/block/transaction", "/block/transaction"}) {
			t.Fatalf("asked %v", got)
		}
	}
}

// A relay that is unavailable after a rate limited one does not hide the rate limit: the wait pauses
// in every order of the relays, whichever of its requests was limited.
func TestWaitFinalPausesWhenAnUnavailableRelayFollowsARateLimitedOne(t *testing.T) {
	s := testSDK(t)
	limited := finRoute{file: "<html></html>", status: http.StatusTooManyRequests, retryAfter: "3600"}
	moved := finRoute{file: "<html></html>", status: http.StatusFound} // a redirect is never followed
	configuration := finRoute{file: "network-configuration.answer.json"}
	final := finRoute{file: "block-transaction.enforced.answer.json"}
	relayOf := func(configurations, views []finRoute) *finRelay {
		return newFinRelay(t, map[string][]finRoute{"/api/network/configuration": configurations, "/api/block/transaction": views})
	}
	for _, test := range []struct {
		name          string
		first, second *finRelay
	}{
		{"the transaction", relayOf([]finRoute{configuration}, []finRoute{limited, final}), relayOf([]finRoute{configuration}, []finRoute{moved})},
		{"the transaction, the other way round", relayOf([]finRoute{configuration}, []finRoute{moved}), relayOf([]finRoute{configuration}, []finRoute{limited, final})},
		{"the configuration", relayOf([]finRoute{limited, configuration}, []finRoute{final}), relayOf([]finRoute{moved}, nil)},
		{"the check of the chain", relayOf([]finRoute{limited, limited, configuration}, []finRoute{final}), relayOf([]finRoute{configuration}, []finRoute{moved})},
	} {
		t.Run(test.name, func(t *testing.T) {
			profile := NewIDDevnet(IDDevnetOptions{Relays: []string{test.first.URL + "/api", test.second.URL + "/api"}, ChainID: "27668", GenesisHash: finGenesis})
			chain, err := s.LoadIDChain(context.Background(), profile, idNetwork(t, "iceroot-devnet", finGenesis))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = chain.Release(context.Background()) })
			transport, err := s.NewTransport(context.Background(), profile, TransportOptions{MinInterval: -1})
			if err != nil {
				t.Fatal(err)
			}
			var sleeps finSleeps
			result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleeps.sleep})
			if err != nil || !result.Final {
				t.Fatalf("result %+v, error %v", result, err)
			}
			if !slices.Equal(sleeps.asked, []time.Duration{time.Minute}) {
				t.Fatalf("slept %v", sleeps.asked)
			}
		})
	}
}

// A pause for a rate limit ends with the context, as every other pause.
func TestWaitFinalEndsWithTheContextWhileARateLimitIsWaitedOut(t *testing.T) {
	s := testSDK(t)
	relay := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "<html></html>", status: http.StatusTooManyRequests, retryAfter: "3600"}},
	})
	chain, transport := finChain(t, s, relay)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sleep := func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	if _, err := chain.WaitFinal(ctx, transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleep}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if asked := relay.asked(); len(asked) != 2 {
		t.Fatalf("asked %v", asked)
	}
}

func TestWaitFinalHoldsAFailoverRelayToTheChain(t *testing.T) {
	s := testSDK(t)
	failing := func() map[string][]finRoute {
		return map[string][]finRoute{
			"/api/network/configuration": {{file: "network-configuration.answer.json"}},
			"/api/block/transaction":     {{file: "error-node-syncing.answer.json", status: http.StatusServiceUnavailable}},
		}
	}
	chainOf := func(first, second *finRelay) (*IDChain, *Transport) {
		profile := NewIDDevnet(IDDevnetOptions{Relays: []string{first.URL + "/api", second.URL + "/api"}, ChainID: "27668", GenesisHash: finGenesis})
		chain, err := s.LoadIDChain(context.Background(), profile, idNetwork(t, "iceroot-devnet", finGenesis))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chain.Release(context.Background()) })
		transport, err := s.NewTransport(context.Background(), profile, TransportOptions{MinInterval: -1})
		if err != nil {
			t.Fatal(err)
		}
		return chain, transport
	}
	var sleeps finSleeps

	impostor := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.other-genesis.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.enforced.answer.json"}},
	})
	chain, transport := chainOf(newFinRelay(t, failing()), impostor)
	if _, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleeps.sleep}); errorCode(err) != "WrongChain" {
		t.Fatalf("a wait that failed over to a relay of another genesis: %v", err)
	}
	if slices.Contains(impostor.asked(), "/block/transaction") {
		t.Fatal("the transaction's view was read from a relay of another chain")
	}

	second := newFinRelay(t, map[string][]finRoute{
		"/api/network/configuration": {{file: "network-configuration.answer.json"}},
		"/api/block/transaction":     {{file: "block-transaction.enforced.answer.json"}},
	})
	chain, transport = chainOf(newFinRelay(t, failing()), second)
	result, err := chain.WaitFinal(context.Background(), transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock, Sleep: sleeps.sleep})
	if err != nil || !result.Final || result.Block != finGenesisBlock {
		t.Fatalf("a wait that failed over to a relay of the chain: %+v %v", result, err)
	}
	if got := second.asked(); !slices.Equal(got, []string{"/network/configuration", "/block/transaction"}) {
		t.Fatalf("the second relay was asked %v", got)
	}
}

func TestWaitFinalRequiresTheSealedRowsOwnFinality(t *testing.T) {
	ctx := t.Context()
	id, rows := historyBlock(t, "mixed")
	relayID, sends := historyBlock(t, "sealed")
	config := finFixture(t, "network-configuration.answer.json")
	required := historyFixture(t, "error-history-version-required")
	final := historyFixture(t, "block-transaction.sealed-unknown-size")
	for _, tc := range []struct {
		name                  string
		block                 BlockIdentifier
		tx                    IDNodeTransaction
		status                int
		answer                []byte
		wantFinal             bool
		reason, code, refusal string
	}{
		{"final", id, rows[1], 200, final, true, "", "", ""},
		{"missing flag", relayID, sends[0], 200, historyFixture(t, "block-transaction.sealed"), false, FinalityNotEnforced, "", ""},
		{"wrong id", id, rows[0], 200, final, false, "", "BadResponse", ""},
		{"wrong shape", id, rows[1], 200, historyFixture(t, "block.mixed"), false, "", "BadResponse", ""},
		{"still required", id, rows[1], 400, required, false, "", "Node", "history_version_required"},
		{"downgrade", id, rows[1], 400, historyFixture(t, "error-unknown-field"), false, "", "Node", "unknown_field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain, tr, _ := newHistoryReplay(t,
				historyExchange{"one.example", "/network/configuration", false, 200, config},
				historyExchange{"one.example", "/block/transaction", false, 400, required},
				historyExchange{"one.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")},
				historyExchange{"one.example", "/block/transaction", true, tc.status, tc.answer},
			)
			var sleeps finSleeps
			result, err := chain.WaitFinal(ctx, tr, tc.tx.TransactionIdentifier.Hash, FinalityWaitOptions{Block: &tc.block, Sleep: sleeps.sleep})
			if errorCode(err) != tc.code || result.Final != tc.wantFinal || result.Reason != tc.reason || len(sleeps.asked) != 2 {
				t.Fatalf("result %+v, error %v, pauses %v", result, err, sleeps.asked)
			}
			if tc.refusal != "" {
				checkHistoryRefusal(t, err, tc.refusal)
			}
		})
	}
}

// A rate limit while the wait reads the relay's options pauses it, and the options are asked again.
func TestWaitFinalAsksForTheOptionsAgainAfterARateLimit(t *testing.T) {
	block, rows := historyBlock(t, "mixed")
	chain, tr, _ := newHistoryReplay(t,
		historyExchange{"one.example", "/network/configuration", false, 200, finFixture(t, "network-configuration.answer.json")},
		historyExchange{"one.example", "/block/transaction", false, 400, historyFixture(t, "error-history-version-required")},
		historyExchange{"one.example", "/network/options", false, 429, nil},
		historyExchange{"one.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")},
		historyExchange{"one.example", "/block/transaction", true, 429, nil},
		historyExchange{"one.example", "/block/transaction", true, 200, historyFixture(t, "block-transaction.sealed-unknown-size")},
	)
	var sleeps finSleeps
	result, err := chain.WaitFinal(t.Context(), tr, rows[1].TransactionIdentifier.Hash, FinalityWaitOptions{Block: &block, Sleep: sleeps.sleep})
	if err != nil || !result.Final || result.Block != block {
		t.Fatalf("result %+v %v", result, err)
	}
	if two := 2 * time.Second; !slices.Equal(sleeps.asked, []time.Duration{two, two, two, two}) {
		t.Fatalf("slept %v", sleeps.asked)
	}
}

func TestWaitFinalNegotiatesWithTheRefusingRelayOnly(t *testing.T) {
	block, rows := historyBlock(t, "mixed")
	config := finFixture(t, "network-configuration.answer.json")
	final := historyFixture(t, "block-transaction.sealed-unknown-size")
	pending := bytes.Replace(final, []byte(`"finalized": true`), []byte(`"finalized": false`), 1)
	chain, tr, _ := newHistoryReplay(t,
		historyExchange{"one.example", "/network/configuration", false, 200, config},
		historyExchange{"one.example", "/block/transaction", false, 503, finFixture(t, "error-node-syncing.answer.json")},
		historyExchange{"two.example", "/network/configuration", false, 200, config},
		historyExchange{"two.example", "/block/transaction", false, 400, historyFixture(t, "error-history-version-required")},
		historyExchange{"two.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")},
		historyExchange{"two.example", "/block/transaction", true, 200, pending},
		historyExchange{"one.example", "/network/status", false, 200, finFixture(t, "network-status.enforced-two.answer.json")},
		historyExchange{"one.example", "/block/transaction", false, 503, finFixture(t, "error-node-syncing.answer.json")},
		historyExchange{"two.example", "/block/transaction", true, 200, final},
	)
	result, err := chain.WaitFinal(t.Context(), tr, rows[1].TransactionIdentifier.Hash, FinalityWaitOptions{Block: &block, Interval: -1})
	if err != nil || !result.Final || result.Block != block {
		t.Fatalf("result %+v %v", result, err)
	}
}
