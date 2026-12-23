package iceroot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A relay may have taken a transaction whose answer was lost, so Submit does not ask another relay
// then: that one's refusal alone would read as "not sent".
func TestSubmitAsksAnotherRelayOnlyWhenTheFirstDidNotTakeIt(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("submit alice"), e.account("submit bob")
	draft := e.mustDraft(e.chain.DraftTransfer(ctx, alice.Address, 8, []IDRecipient{{Address: bob.Address, Amount: "1"}}, e.opts()))
	signed, err := draft.Sign(ctx, IDSigner{Account: alice})
	if err != nil {
		t.Fatal(err)
	}
	configuration := testnetConfiguration(t, tnGenesis)
	start := func(asked *int, answer http.HandlerFunc) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/network/configuration") {
				_, _ = w.Write(configuration)
				return
			}
			*asked++
			answer(w, r)
		}))
		t.Cleanup(server.Close)
		return server
	}
	reply := func(status int, kind, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind)
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "3600")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	verdict, err := json.Marshal(map[string]any{"accepted": []any{}, "broadcast": []any{}, "excess": []any{}, "invalid": []any{map[string]any{
		"index": 0, "transaction_identifier": map[string]any{"hash": signed.ID},
		"error": map[string]any{"code": 3000, "message": "transaction_refused", "retriable": false, "details": map[string]any{"refusal": "already_in_pool"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	page := "<html><h1>502 Bad Gateway</h1></html>"
	for _, test := range []struct {
		name   string
		answer http.HandlerFunc
		closed bool
		code   string // of the error; empty: the second relay's verdict
	}{
		{"the connection is lost", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		}, false, "NodeUnavailable"},
		{"the node answers unavailable", reply(503, "application/json", `{"code":6001,"message":"unavailable","retriable":true}`), false, "Node"},
		{"a proxy answers for it", reply(504, "text/html", page), false, "BadResponse"},
		{"the answer cannot be read", reply(200, "application/json", `{"accepted":`), false, "BadResponse"},
		{"it cannot be reached", nil, true, ""},
		{"it stays rate limited", reply(429, "text/html", page), false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var first, second int
			one := start(&first, test.answer)
			two := start(&second, reply(422, "application/json", string(verdict)))
			urls := []string{one.URL + "/api", two.URL + "/api"}
			chain, err := e.s.LoadIDChain(ctx, NewIDDevnet(IDDevnetOptions{Relays: urls, ChainID: "17668", GenesisHash: tnGenesis}), testnetNetwork(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = chain.Release(ctx) }()
			transport := transportOf(t, e.s, TransportOptions{}, urls...)
			relay, err := chain.ConnectRelay(ctx, transport)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = relay.Release(ctx) }()
			if test.closed {
				one.Close()
			}
			answer, err := relay.Submit(ctx, transport, signed)
			if test.code != "" {
				if errorCode(err) != test.code || second != 0 {
					t.Fatalf("error %v, answer %s, second relay asked %d times", err, answer, second)
				}
				return
			}
			if err != nil || second != 1 || !strings.Contains(string(answer), "already_in_pool") {
				t.Fatalf("error %v, answer %s, second relay asked %d times", err, answer, second)
			}
		})
	}
}
