package iceroot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// identityRelay is a relay with its own answers; an answer that is not set is an HTTP 503. It counts
// what it was asked.
type identityRelay struct {
	*httptest.Server
	mu      sync.Mutex
	answers map[string][]byte
	asked   map[string]int
}

func newIdentityRelay(t *testing.T, answers map[string][]byte) *identityRelay {
	t.Helper()
	relay := &identityRelay{answers: answers, asked: map[string]int{}}
	relay.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api")
		relay.mu.Lock()
		relay.asked[path]++
		answer, ok := relay.answers[path]
		relay.mu.Unlock()
		if !ok {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(relay.Close)
	return relay
}

func (r *identityRelay) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.asked[path]
}

const otherGenesis = "7777777777777777777777777777777777777777777777777777777777777777"

// testnetConfiguration is the recorded configuration answer with its genesis hash replaced.
func testnetConfiguration(t *testing.T, genesis string) []byte {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(tnFile(t, "network-configuration.testnet.answer.json"), &parsed); err != nil {
		t.Fatal(err)
	}
	parsed["genesis_hash"] = genesis
	out, err := json.Marshal(parsed)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func testnetNetwork(t *testing.T) json.RawMessage {
	t.Helper()
	network, err := json.Marshal(map[string]any{
		"name": "testnet", "chainId": 17668, "hrp": "tice", "genesisHash": tnGenesis,
		"epoch": "2026-12-11T18:00:00Z", "token": map[string]any{"symbol": "ROOT", "decimals": 18}, "slip44": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return network
}

// A profile that pins only the chain id and loads the network file takes the file's genesis: the
// first relay is held to it, not trusted to name it.
func TestAChainLoadedFromAFileHoldsTheFirstRelayToItsGenesis(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	fees := tnFile(t, "network-fees.testnet.answer.json")
	wrong := newIdentityRelay(t, map[string][]byte{"/network/configuration": testnetConfiguration(t, otherGenesis), "/network/fees": fees})
	right := newIdentityRelay(t, map[string][]byte{"/network/configuration": testnetConfiguration(t, tnGenesis), "/network/fees": fees})

	for _, c := range []struct {
		relay *identityRelay
		ok    bool
	}{{wrong, false}, {right, true}} {
		profile := NewIDDevnet(IDDevnetOptions{Relays: []string{c.relay.URL + "/api"}, ChainID: "17668"})
		chain, err := s.LoadIDChain(ctx, profile, testnetNetwork(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chain.Release(context.Background()) })
		if chain.profile.Chain.GenesisHash != tnGenesis || chain.profile.Chain.ChainID != "17668" {
			t.Fatalf("the chain's profile pins %+v, want the file's identity", chain.profile.Chain)
		}
		transport := transportOf(t, s, TransportOptions{}, c.relay.URL+"/api")
		relay, err := chain.ConnectRelay(ctx, transport)
		if c.ok {
			if err != nil {
				t.Fatalf("the relay of the file's genesis: %v", err)
			}
			_ = relay.Release(ctx)
		} else if errorCode(err) != "WrongChain" {
			t.Fatalf("a relay of another genesis than the file's: %v", err)
		}
		if !c.ok {
			_, err = chain.WaitFinal(ctx, transport, finGenTx, FinalityWaitOptions{Block: &finGenesisBlock})
			if errorCode(err) != "WrongChain" || c.relay.count("/block/transaction") != 0 {
				t.Fatalf("finality must check the file's genesis before reading the transaction: %v", err)
			}
		}
	}
}

// Reads that fail over to a second relay are held to that relay's own identity check: a relay that
// serves another chain's configuration is skipped, and its answers are never used.
func TestFailoverChecksTheIdentityOfEachRelayItUses(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	fees := tnFile(t, "network-fees.testnet.answer.json")
	good := testnetConfiguration(t, tnGenesis)
	profileOf := func(relays ...*identityRelay) Profile {
		urls := make([]string, len(relays))
		for i, relay := range relays {
			urls[i] = relay.URL + "/api"
		}
		return NewIDDevnet(IDDevnetOptions{Relays: urls, ChainID: "17668", GenesisHash: tnGenesis})
	}
	connect := func(profile Profile) (*IDRelay, *Transport) {
		chain, err := s.LoadIDChain(ctx, profile, testnetNetwork(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chain.Release(context.Background()) })
		transport := transportOf(t, s, TransportOptions{HTTP: nil}, profile.API.Relays...)
		relay, err := chain.ConnectRelay(ctx, transport)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = relay.Release(context.Background()) })
		return relay, transport
	}

	// The first relay checks out and then stops answering reads; the second serves another chain's
	// configuration under the same network name.
	first := newIdentityRelay(t, map[string][]byte{"/network/configuration": good})
	impostor := newIdentityRelay(t, map[string][]byte{"/network/configuration": testnetConfiguration(t, otherGenesis), "/network/fees": fees})
	relay, transport := connect(profileOf(first, impostor))
	if _, _, err := relay.Raw(ctx, transport, "networkFees", nil); errorCode(err) != "WrongChain" {
		t.Fatalf("a read that failed over to a relay of another chain: %v", err)
	}
	if impostor.count("/network/configuration") == 0 {
		t.Fatal("the second relay was used without its identity being read")
	}

	// A second relay of the same chain is checked once, then used.
	first = newIdentityRelay(t, map[string][]byte{"/network/configuration": good})
	second := newIdentityRelay(t, map[string][]byte{"/network/configuration": good, "/network/fees": fees})
	relay, transport = connect(profileOf(first, second))
	for range 2 {
		decoded, body, err := relay.Raw(ctx, transport, "networkFees", nil)
		if err != nil || len(decoded) == 0 || string(body) != string(fees) {
			t.Fatalf("a read of the second relay: %v", err)
		}
	}
	if second.count("/network/configuration") != 1 || second.count("/network/fees") != 2 {
		t.Fatalf("the second relay was asked for its configuration %d times and for fees %d times", second.count("/network/configuration"), second.count("/network/fees"))
	}
}

// A read on a released relay is an error and sends nothing. A read whose relay is released while it
// checks the relay it fails over to is the same error.
func TestAReadOnAReleasedRelayIsRefused(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	if _, err := e.idRelay.Read(ctx, e.transport, "networkFees", nil); err != nil {
		t.Fatalf("before the release: %v", err)
	}
	if err := e.idRelay.Release(ctx); err != nil {
		t.Fatal(err)
	}
	asked := e.relay.count()
	if _, err := e.idRelay.Read(ctx, e.transport, "networkFees", nil); errorCode(err) != "InvalidArgument" {
		t.Fatalf("after the release: %v", err)
	}
	if e.relay.count() != asked {
		t.Fatal("a released relay was asked")
	}

	good := testnetConfiguration(t, tnGenesis)
	first := newIdentityRelay(t, map[string][]byte{"/network/configuration": good})
	var release func()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		release()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(good)
	}))
	t.Cleanup(second.Close)
	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{first.URL + "/api", second.URL + "/api"}, ChainID: "17668", GenesisHash: tnGenesis})
	chain, err := e.s.LoadIDChain(ctx, profile, testnetNetwork(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Release(context.Background()) })
	transport := transportOf(t, e.s, TransportOptions{}, profile.API.Relays...)
	relay, err := chain.ConnectRelay(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	released := 0
	release = func() {
		released++
		_ = relay.Release(context.Background())
	}
	if _, err = relay.Read(ctx, transport, "networkFees", nil); errorCode(err) != "InvalidArgument" || released != 1 {
		t.Fatalf("released %d times during the read: %v", released, err)
	}
}
