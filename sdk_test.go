package iceroot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const phrase = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"

func testSDK(t testing.TB) *SDK {
	t.Helper()
	s, err := New(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// testChain loads the devnet description the ID tests use, on the SDK s.
func testChain(t testing.TB, s *SDK) *IDChain {
	t.Helper()
	return idChain(t, s, "iceroot-devnet", idGenesis)
}

func TestAccounts(t *testing.T) {
	ctx := context.Background()
	s := testSDK(t)
	chain := testChain(t, s)
	seed := sha256.Sum256([]byte("probe seed"))
	a, err := s.IDAccountFromSeed(ctx, chain, seed[:])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.Address, "tice1") || len(a.PublicKey) != 2*1952 || a.Path != "" {
		t.Fatal(a)
	}
	message := []byte("0123456789abcdef0123456789abcdef")
	sig, err := a.SignMessage(ctx, chain, message)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := chain.VerifyMessage(ctx, message, sig); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// A valid signature of one text is no signature of another.
	if ok, err := chain.VerifyMessage(ctx, []byte("another message"), sig); err != nil || ok {
		t.Fatal(ok, err)
	}
	if err = a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = a.SignMessage(ctx, chain, message)
	var e *Error
	if !errors.As(err, &e) || e.Code != "KeyReleased" {
		t.Fatal(err)
	}
	b, err := s.IDAccountFromPhrase(ctx, chain, phrase, AccountOptions{Index: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release(ctx)
	if b.Path != "m/44'/1'/0'/0'/1'" {
		t.Fatal(b)
	}
	pool, err := s.IDAddressPool(ctx, chain, phrase, AccountOptions{}, 3)
	if err != nil || pool[1] != b.Address || pool[0] == pool[1] {
		t.Fatal(pool, err)
	}
	if _, err = s.IDAddressPool(ctx, chain, phrase, AccountOptions{}, 10001); errorCode(err) != "InvalidPath" {
		t.Fatal(err)
	}
	generated, err := s.GeneratePhrase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if check, err := s.CheckPhrase(ctx, generated); err != nil || !check.OK || check.Words != 24 {
		t.Fatal(check, err)
	}
	if check, err := s.CheckPhrase(ctx, strings.Replace(phrase, "art", "abandon", 1)); err != nil || check.OK || check.Reason != "checksum" {
		t.Fatal(check, err)
	}
}

// The profile of the chain's own formats carries the options it was made with, and the core
// reads it back with the capabilities of its network.
func TestIDProfile(t *testing.T) {
	ctx := context.Background()
	s := testSDK(t)
	caps, err := s.Capabilities(ctx, IDDevnet("http://127.0.0.1:4003/api"))
	if err != nil || len(caps) == 0 {
		t.Fatal(caps, err)
	}
	pinned := NewIDDevnet(IDDevnetOptions{Relays: []string{"http://127.0.0.1:4003/api"}, Indexer: "http://127.0.0.1:4010", ChainID: "27668", GenesisHash: idGenesis})
	if pinned.Chain.ChainID != "27668" || pinned.API.Indexer == "" {
		t.Fatal(pinned)
	}
	if _, err = s.Capabilities(ctx, pinned); err != nil {
		t.Fatal(err)
	}
	// A chain id that is not a decimal number is refused when the core reads the profile.
	if _, err = s.Capabilities(ctx, NewIDDevnet(IDDevnetOptions{Relays: []string{"http://127.0.0.1:4003/api"}, ChainID: "twenty"})); errorCode(err) != "InvalidProfile" {
		t.Fatal(err)
	}
	// The pinned chain id is checked against the network description: another id is a mismatch.
	network := idNetwork(t, "iceroot-devnet", idGenesis)
	if _, err = s.LoadIDChain(ctx, NewIDDevnet(IDDevnetOptions{Relays: []string{"http://127.0.0.1:4003/api"}, ChainID: "1"}), network); errorCode(err) != "ChainMismatch" {
		t.Fatal(err)
	}
	// A description that is not one JSON object, or that states a field twice, is malformed.
	twice := append([]byte(`{"chainId": 27668, `), bytes.TrimPrefix(bytes.TrimSpace(network), []byte("{"))...)
	for _, malformed := range [][]byte{nil, []byte("<html>"), network[:len(network)/2], []byte("[]"), []byte("{}"), twice} {
		if _, err = s.LoadIDChain(ctx, pinned, malformed); errorCode(err) != "InvalidNetwork" {
			t.Errorf("network %.40q: %v", malformed, err)
		}
	}
	chain, err := s.LoadIDChain(ctx, pinned, network)
	if err != nil || chain.ChainID != "27668" || chain.Hrp != "tice" {
		t.Fatal(chain, err)
	}
	_ = chain.Release(ctx)
}

func TestMemoryAndConcurrency(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	chain := testChain(t, s)
	secret := "a unique phrase buffer for the memory erasure check"
	seed := sha256.Sum256([]byte(secret))
	a, err := s.IDAccountFromSeed(ctx, chain, append([]byte(nil), seed[:]...))
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	memory, ok := s.module.Memory().Read(0, s.module.Memory().Size())
	if !ok || bytes.Contains(memory, []byte(secret)) || bytes.Contains(memory, seed[:]) {
		t.Fatal("input secret remained in module memory")
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.CheckPhrase(ctx, phrase); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.CheckPhrase(cancelled, phrase); err == nil {
		t.Fatal("cancelled call succeeded")
	}
	_ = s.Close(ctx)
	if _, err := s.CheckPhrase(ctx, phrase); err == nil {
		t.Fatal("closed runtime succeeded")
	}
}
func TestAVoteReasonEscapesRunsOfSpacesInDeclaredNames(t *testing.T) {
	ctx := context.Background()
	s := testSDK(t)
	// 25 seated validators that declare one operator and one hosting provider, whose names have
	// runs of spaces.
	records := make([]map[string]any, 25)
	for i := range records {
		records[i] = map[string]any{
			"name": "node" + string(rune('a'+i)), "address": fmt.Sprintf("addr-%d", i), "rank": 1 + i, "seated": true, "status": "active",
			"registeredHeight": "1", "seatedDaysInWindow": 30, "voteWeight": "1000", "voters": 1,
			"production":   map[string]any{"forged": 100, "assigned": 100},
			"penalties":    map[string]any{"jailedInWindow": false, "equivocationInWindow": false, "ever": false},
			"declarations": map[string]any{"operator": "Frost   line", "hosting": "Metal  box", "country": "NL", "complete": true},
			"payouts":      map[string]any{"perUnitWeight": "10", "intervals": 30}, "selfFundedWeightBp": 0,
		}
	}
	snapshot, err := json.Marshal(map[string]any{"height": "5000000", "windowDays": 30, "seats": 53, "blockTimeSeconds": 8, "source": "indexer", "records": records})
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]any{"minEntries": 20, "maxEntries": 53, "maxEntryBasisPoints": 500, "maxBytes": 1280, "names": "lowercase-letters", "validatorsMayVote": false}
	request, err := json.Marshal(map[string]any{"mode": "diversity", "account": "holder", "count": 20, "draw": 1, "rules": rules})
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Vote(ctx, "select", string(snapshot), string(request), "")
	if err != nil {
		t.Fatal(err)
	}
	var selection struct {
		Entries []struct {
			Reasons []struct {
				Kind  string `json:"kind"`
				Value string `json:"value"`
				Text  string `json:"text"`
			} `json:"reasons"`
		} `json:"entries"`
	}
	if err = json.Unmarshal(result, &selection); err != nil {
		t.Fatal(err)
	}
	// The value keeps the name as declared; the sentence escapes each space of a run.
	quoted := map[string]string{"Frost   line": `"Frost\u{20}\u{20}\u{20}line"`, "Metal  box": `"Metal\u{20}\u{20}box"`}
	seen := map[string]bool{}
	for _, entry := range selection.Entries {
		for _, reason := range entry.Reasons {
			want, declared := quoted[reason.Value]
			if reason.Kind != "group" || !declared {
				continue
			}
			seen[reason.Value] = true
			if !strings.Contains(reason.Text, want) || strings.Contains(reason.Text, "  ") {
				t.Fatalf("%q %q", reason.Value, reason.Text)
			}
		}
	}
	if len(seen) != len(quoted) {
		t.Fatal("no pick shares the operator or the hosting provider", string(result))
	}
}
func BenchmarkSignMessage(b *testing.B) {
	s := testSDK(b)
	ctx := context.Background()
	chain := testChain(b, s)
	seed := sha256.Sum256([]byte("benchmark"))
	a, err := s.IDAccountFromSeed(ctx, chain, seed[:])
	if err != nil {
		b.Fatal(err)
	}
	defer a.Release(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err = a.SignMessage(ctx, chain, []byte("withdrawal approval")); err != nil {
			b.Fatal(err)
		}
	}
}
func TestCancelledGate(t *testing.T) {
	s := testSDK(t)
	<-s.gate
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := s.CheckPhrase(ctx, phrase); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	s.gate <- struct{}{}
}

// The keystore functions take their secrets as bytes and wipe them. A keystore opens only with
// its own password: the old password no longer opens a changed keystore, and the new one does.
func TestKeystoreBoundary(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	phraseBytes, password := []byte(phrase), []byte("keystore password")
	stored, err := s.EncryptKeystore(ctx, phraseBytes, password, KeystoreParams{MemoryKib: 19456, Iterations: 2, Parallelism: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(phraseBytes, make([]byte, len(phraseBytes))) || !bytes.Equal(password, make([]byte, len(password))) {
		t.Fatal("input buffers not wiped")
	}
	params := KeystoreParams{MemoryKib: 19456, Iterations: 3, Parallelism: 1}
	wrong := []byte("wrong password")
	if _, err = s.ChangeKeystorePassword(ctx, stored, wrong, []byte("new password"), params, 65536); err == nil {
		t.Fatal("wrong password accepted")
	}
	if !bytes.Equal(wrong, make([]byte, len(wrong))) {
		t.Fatal("password not wiped on refusal")
	}
	changed, err := s.ChangeKeystorePassword(ctx, stored, []byte("keystore password"), []byte("new password"), params, 65536)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(changed, stored) {
		t.Fatal("password change left the keystore as it was")
	}
	if _, err = s.ChangeKeystorePassword(ctx, changed, []byte("keystore password"), []byte("third"), params, 65536); err == nil {
		t.Fatal("old password opened the changed keystore")
	}
	again, err := s.ReencryptKeystore(ctx, changed, []byte("new password"), params, 65536)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again, changed) {
		t.Fatal("re-encryption kept the salt and nonce")
	}
	var header KeystoreParams
	inspected, err := s.InspectKeystore(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(inspected, &header); err != nil || header != params {
		t.Fatal(string(inspected), err)
	}
	armored, err := s.ArmorKeystore(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.DearmorKeystore(ctx, armored); err != nil || !bytes.Equal(plain, again) {
		t.Fatal("armored keystore did not read back", err)
	}
}

// Released keys leave no material in the module, and the wasm instance is not handed fixed
// randomness by a request: the production module has no such argument.
func TestReleasedKeysLeaveNoMaterialAfterMapChanges(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	chain := testChain(t, s)
	accounts := make([]*IDAccount, 32)
	seeds := make([][32]byte, 32)
	for i := range accounts {
		seeds[i] = sha256.Sum256([]byte(fmt.Sprintf("memory key %d", i)))
		a, err := s.IDAccountFromSeed(ctx, chain, append([]byte(nil), seeds[i][:]...))
		if err != nil {
			t.Fatal(err)
		}
		accounts[i] = a
	}
	for i := len(accounts) - 1; i >= 0; i-- {
		if err := accounts[i].Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	generated, err := s.GeneratePhrase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	memory, ok := s.module.Memory().Read(0, s.module.Memory().Size())
	if !ok {
		t.Fatal("no memory")
	}
	for _, seed := range seeds {
		if bytes.Contains(memory, seed[:]) || bytes.Contains(memory, []byte(hex.EncodeToString(seed[:]))) {
			t.Fatal("released secret remained in module memory")
		}
	}
	if bytes.Contains(memory, []byte(generated)) {
		t.Fatal("returned phrase remained in module memory")
	}
}
func TestInterruptedCoreClosesAndWipes(t *testing.T) {
	s := testSDK(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	_, err := s.EncryptKeystore(ctx, []byte(phrase), []byte("cancelled password"), DefaultKeystoreParams())
	if err == nil {
		t.Fatal("expensive call escaped deadline")
	}
	if !s.module.IsClosed() {
		t.Fatal("interrupted module remained callable")
	}
	if memory, ok := s.module.Memory().Read(0, s.module.Memory().Size()); ok {
		for _, b := range memory {
			if b != 0 {
				t.Fatal("interrupted module was not wiped")
			}
		}
	}
}

// A phrase and a password given as bytes leave no copy in the module's memory, in either their
// text or the hex form they cross the boundary in, and the caller's slices are wiped.
func TestSecretBytesLeaveNoCopies(t *testing.T) {
	s := testSDK(t)
	ctx := context.Background()
	chain := testChain(t, s)
	recovery, err := s.GeneratePhrase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	password := "a password that must not stay in memory"
	input := []byte(recovery)
	a, err := s.IDAccountFromPhraseBytes(ctx, chain, input, AccountOptions{Index: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input, make([]byte, len(input))) {
		t.Fatal("phrase bytes not wiped")
	}
	direct, err := s.IDAccountFromPhrase(ctx, chain, recovery, AccountOptions{Index: 3})
	if err != nil || direct.Address != a.Address {
		t.Fatal("phrase bytes derived another account", err)
	}
	if _, err = s.EncryptKeystore(ctx, []byte(recovery), []byte(password), KeystoreParams{MemoryKib: 19456, Iterations: 2, Parallelism: 1}); err != nil {
		t.Fatal(err)
	}
	for _, account := range []*IDAccount{a, direct} {
		if err = account.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	memory, ok := s.module.Memory().Read(0, s.module.Memory().Size())
	if !ok {
		t.Fatal("no memory")
	}
	for _, needle := range []string{recovery, hex.EncodeToString([]byte(recovery)), password, hex.EncodeToString([]byte(password))} {
		if bytes.Contains(memory, []byte(needle)) {
			t.Fatalf("a secret remained in module memory: %.12s...", needle)
		}
	}
}
