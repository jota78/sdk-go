package iceroot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Every user transaction type through the Go API, on the rules and fees of the public testnet
// (testdata/v2/network-configuration.testnet.answer.json and network-fees.testnet.answer.json, the
// relay's own answers with the native assets, time locks, hash locks and swaps on from height 1):
// each is drafted from a relay's answers, reviewed in its preview, signed with real keys, verified,
// read back with the chain's decoder and written as a history row. A local relay serves the
// answers; nothing leaves the machine.

const (
	tnGenesis = "355df584875be7a1f2d5c581afc3e6cb161e70fc9ea114922336139c16a9f454"
	tnRoot    = "0000000000000000000000000000000000000000000000000000000000000000"
)

type tnRelay struct {
	*httptest.Server
	mu       sync.Mutex
	answers  map[string][]byte
	requests []tnRequest
}

type tnRequest struct{ Path, Body string }

func (r *tnRelay) set(path string, answer any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch v := answer.(type) {
	case []byte:
		r.answers[path] = v
	case string:
		r.answers[path] = []byte(v)
	default:
		data, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		r.answers[path] = data
	}
}

func (r *tnRelay) last(path string) tnRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.requests) - 1; i >= 0; i-- {
		if r.requests[i].Path == path {
			return r.requests[i]
		}
	}
	return tnRequest{}
}

type tnEnv struct {
	t         *testing.T
	s         *SDK
	chain     *IDChain
	transport *Transport
	relay     *tnRelay
	idRelay   *IDRelay
	options   IDDraftOptions
}

func tnFile(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "v2", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newTNEnv(t *testing.T) *tnEnv { return newTNEnvWith(t, nil) }

// newTNEnvWith is newTNEnv with the relay's configuration changed by edit first.
func newTNEnvWith(t *testing.T, edit func(configuration map[string]any)) *tnEnv {
	t.Helper()
	relay := &tnRelay{answers: map[string][]byte{}}
	relay.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		relay.mu.Lock()
		path := strings.TrimPrefix(r.URL.Path, "/api")
		relay.requests = append(relay.requests, tnRequest{Path: path, Body: string(body)})
		answer, ok := relay.answers[path]
		relay.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(relay.Close)
	configuration := tnFile(t, "network-configuration.testnet.answer.json")
	if edit != nil {
		var parsed map[string]any
		if err := json.Unmarshal(configuration, &parsed); err != nil {
			t.Fatal(err)
		}
		edit(parsed)
		var err error
		if configuration, err = json.Marshal(parsed); err != nil {
			t.Fatal(err)
		}
	}
	relay.set("/network/configuration", configuration)
	relay.set("/network/fees", tnFile(t, "network-fees.testnet.answer.json"))

	s := testSDK(t)
	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{relay.URL + "/api"}, ChainID: "17668", GenesisHash: tnGenesis})
	network, err := json.Marshal(map[string]any{
		"name": "testnet", "chainId": 17668, "hrp": "tice", "genesisHash": tnGenesis,
		"epoch": "2026-12-11T18:00:00Z", "token": map[string]any{"symbol": "ROOT", "decimals": 18}, "slip44": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	chain, err := s.LoadIDChain(ctx, profile, network)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Release(context.Background()) })
	transport, err := s.NewTransport(ctx, profile, TransportOptions{MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	idRelay, err := chain.ConnectRelay(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idRelay.Release(context.Background()) })
	options, err := idRelay.DraftOptions(ctx, transport, IDDraftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return &tnEnv{t: t, s: s, chain: chain, transport: transport, relay: relay, idRelay: idRelay, options: options}
}

func (e *tnEnv) account(label string) *IDAccount {
	e.t.Helper()
	seed := sha256.Sum256([]byte("all types test/" + label))
	account, err := e.s.IDAccountFromSeed(e.t.Context(), e.chain, seed[:])
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = account.Release(context.Background()) })
	return account
}

func (e *tnEnv) opts() IDDraftOptions { return e.options }

func (e *tnEnv) withMemo(memo string) IDDraftOptions {
	o := e.options
	o.Memo = memo
	return o
}

// finish signs the draft with signers, verifies the signatures, reads the transaction back with
// the decoder under the relay's configuration and holds it to the draft: the same id, kind,
// sender, nonce and fee, and the preview's operation. It returns the decoded transaction and its
// history row.
func (e *tnEnv) finish(draft *IDDraft, kind string, signers ...IDSigner) (IDTransactionSummary, IDActivity) {
	e.t.Helper()
	ctx := e.t.Context()
	e.t.Cleanup(func() { _ = draft.Release(context.Background()) })
	if draft.Preview.Kind != kind {
		e.t.Fatalf("preview kind %q, want %q", draft.Preview.Kind, kind)
	}
	signed, err := draft.Sign(ctx, signers...)
	if err != nil {
		e.t.Fatalf("%s: %v", kind, err)
	}
	if signed.ID != draft.ID {
		e.t.Fatalf("%s: id %s != %s", kind, signed.ID, draft.ID)
	}
	if err = e.chain.VerifyTransaction(ctx, signed.Bytes, e.idRelay.Configuration, signers...); err != nil {
		e.t.Fatalf("%s: signatures: %v", kind, err)
	}
	read, err := e.chain.DecodeTransaction(ctx, signed.Bytes, e.idRelay.Configuration)
	if err != nil {
		e.t.Fatalf("%s: decode: %v", kind, err)
	}
	if read.ID != draft.ID || read.Kind != kind || read.Sender != draft.Preview.Sender || read.Nonce != draft.Preview.Nonce ||
		read.Fee != draft.Preview.Fee || read.Memo != draft.Preview.Memo {
		e.t.Fatalf("%s: decoded %+v, previewed %+v", kind, read, draft.Preview)
	}
	if string(read.Operation) != string(draft.Preview.Operation) && !jsonEqual(read.Operation, draft.Preview.Operation) {
		e.t.Fatalf("%s: decoded operation %s, previewed %s", kind, read.Operation, draft.Preview.Operation)
	}
	activity, err := read.Activity()
	if err != nil || activity.Label == "unknown operation" || len(activity.Lines) == 0 && kind != "validator-resign" {
		e.t.Fatalf("%s: activity %+v %v", kind, activity, err)
	}
	return read, activity
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}

func (e *tnEnv) mustDraft(draft *IDDraft, err error) *IDDraft {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
	return draft
}

func hasLine(activity IDActivity, role, address, asset, amount string) bool {
	for _, line := range activity.Lines {
		if line.Role == role && (address == "" || line.Address == address) && (asset == "" || line.Asset == asset) && (amount == "" || line.Amount == amount) {
			return true
		}
	}
	return false
}

func TestAllTypesNativeAssets(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob, carol := e.account("alice"), e.account("bob"), e.account("carol")
	sign := func(a *IDAccount) IDSigner { return IDSigner{Account: a} }

	// ASSET_CREATE: the asset's id is known before anyone signs.
	create := e.mustDraft(e.chain.DraftAssetCreate(ctx, alice.Address, 5, IDAssetSpec{
		Name: "Gold", Symbol: "GLD", Decimals: 6, Supply: "1000000000",
		Metadata:     &IDAssetMetadata{URI: "https://example.org/gold.json", ContentHash: strings.Repeat("ab", 32)},
		Distribution: []IDRecipient{{Address: bob.Address, Amount: "250000000"}},
	}, e.opts()))
	if len(create.CreatedAsset) != 64 {
		t.Fatalf("created asset %q", create.CreatedAsset)
	}
	asset := create.CreatedAsset
	_, activity := e.finish(create, "asset-create", sign(alice))
	if !hasLine(activity, "recipient", bob.Address, "", "250000000") || !hasLine(activity, "creator", alice.Address, "", "750000000") {
		t.Fatalf("asset create row: %+v", activity)
	}

	// TRANSFER of a native asset, not only ROOT.
	transfer := e.mustDraft(e.chain.DraftAssetTransfer(ctx, bob.Address, 5, asset, []IDRecipient{{Address: carol.Address, Amount: "42"}, {Address: alice.Address, Amount: "7"}}, e.opts()))
	_, activity = e.finish(transfer, "transfer", sign(bob))
	if !hasLine(activity, "recipient", carol.Address, asset, "42") || !hasLine(activity, "recipient", alice.Address, asset, "7") {
		t.Fatalf("asset transfer row: %+v", activity)
	}
	// ... and of ROOT, which a history row names with the zero asset.
	rootTransfer := e.mustDraft(e.chain.DraftTransfer(ctx, bob.Address, 6, []IDRecipient{{Address: carol.Address, Amount: "1000"}}, e.opts()))
	_, activity = e.finish(rootTransfer, "transfer", sign(bob))
	if !hasLine(activity, "recipient", carol.Address, tnRoot, "1000") {
		t.Fatalf("ROOT transfer row: %+v", activity)
	}

	// BURN of a native asset, and of ROOT.
	burn := e.mustDraft(e.chain.DraftBurnAsset(ctx, bob.Address, 7, asset, "5", e.opts()))
	_, activity = e.finish(burn, "burn", sign(bob))
	if !hasLine(activity, "burned", "", asset, "5") {
		t.Fatalf("asset burn row: %+v", activity)
	}
	rootBurn := e.mustDraft(e.chain.DraftBurn(ctx, bob.Address, 8, "20000000000000000", e.opts()))
	_, activity = e.finish(rootBurn, "burn", sign(bob))
	if !hasLine(activity, "burned", "", tnRoot, "20000000000000000") {
		t.Fatalf("ROOT burn row: %+v", activity)
	}

	// ASSET_METADATA_UPDATE: a new pointer, and its removal.
	update := e.mustDraft(e.chain.DraftAssetMetadataUpdate(ctx, alice.Address, 6, asset, &IDAssetMetadata{URI: "https://example.org/gold-2.json", ContentHash: strings.Repeat("cd", 32)}, e.opts()))
	_, activity = e.finish(update, "asset-metadata-update", sign(alice))
	if !hasLine(activity, "asset", "", asset, "") || activity.Lines[0].Note != "https://example.org/gold-2.json" {
		t.Fatalf("metadata row: %+v", activity)
	}
	removed := e.mustDraft(e.chain.DraftAssetMetadataUpdate(ctx, alice.Address, 7, asset, nil, e.opts()))
	if _, activity = e.finish(removed, "asset-metadata-update", sign(alice)); activity.Lines[0].Note != "removed" {
		t.Fatalf("metadata removal row: %+v", activity)
	}

	// AUTHORITY_PROPOSE, ACCEPT, CANCEL, RENOUNCE.
	propose := e.mustDraft(e.chain.DraftAuthorityPropose(ctx, alice.Address, 8, asset, bob.Address, e.opts()))
	_, activity = e.finish(propose, "authority-propose", sign(alice))
	if !hasLine(activity, "holder", bob.Address, asset, "") {
		t.Fatalf("propose row: %+v", activity)
	}
	accept := e.mustDraft(e.chain.DraftAuthorityAccept(ctx, bob.Address, 9, asset, e.opts()))
	_, activity = e.finish(accept, "authority-accept", sign(bob))
	if activity.Label != "accept asset authority" || !hasLine(activity, "asset", "", asset, "") {
		t.Fatalf("accept row: %+v", activity)
	}
	cancel := e.mustDraft(e.chain.DraftAuthorityCancel(ctx, alice.Address, 9, asset, e.opts()))
	if _, activity = e.finish(cancel, "authority-cancel", sign(alice)); activity.Label != "cancel authority proposal" {
		t.Fatalf("cancel row: %+v", activity)
	}
	renounce := e.mustDraft(e.chain.DraftAuthorityRenounce(ctx, alice.Address, 10, asset, e.opts()))
	if _, activity = e.finish(renounce, "authority-renounce", sign(alice)); activity.Label != "renounce asset authority" {
		t.Fatalf("renounce row: %+v", activity)
	}

	// ASSET_EXIT: refused without a memo that names the destination, whatever the memo's blanks.
	for _, memo := range []string{"", " ", " \t\n"} {
		_, err := e.chain.DraftAssetExit(ctx, bob.Address, 9, asset, "3", e.withMemo(memo))
		var refused *Error
		if err == nil || !asError(err, &refused) || refused.Code != "BuildRefused" || !strings.Contains(string(refused.Details), "exit-needs-memo") {
			t.Fatalf("exit with memo %q: %v", memo, err)
		}
	}
	if _, err := e.chain.DraftAssetExit(ctx, bob.Address, 9, tnRoot, "3", e.withMemo("ethereum:0xabc")); problemOf(err) != "root-cannot-exit" {
		t.Fatalf("ROOT never exits: %v", err)
	}
	exit := e.mustDraft(e.chain.DraftAssetExit(ctx, bob.Address, 9, asset, "3", e.withMemo("ethereum:0xabc")))
	read, activity := e.finish(exit, "asset-exit", sign(bob))
	if read.Memo != "ethereum:0xabc" || !hasLine(activity, "exited", "", asset, "3") {
		t.Fatalf("exit row: %+v", activity)
	}
}

// problemOf is the problem named in the details of a BuildRefused, empty for any other error.
func problemOf(err error) string {
	var refused *Error
	if !asError(err, &refused) || refused.Code != "BuildRefused" {
		return ""
	}
	var details struct {
		Problem string `json:"problem"`
	}
	if json.Unmarshal(refused.Details, &details) != nil {
		return ""
	}
	return details.Problem
}

func asError(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}

func TestAllTypesTimeLocksAndHashLocks(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	sign := func(a *IDAccount) IDSigner { return IDSigner{Account: a} }
	asset := strings.Repeat("a1", 32)

	// TIME_LOCK_TRANSFER: the network's minimum is a whole unit of the asset, which the node judges
	// against the asset's record, so the check is made before building.
	entries := []IDTimeLockEntry{{Address: bob.Address, Amount: "5000000", UnlockSlot: 100}, {Address: alice.Address, Amount: "1000000", UnlockSlot: 200}}
	if err := e.chain.CheckTimeLockMinimum(ctx, alice.Address, 6, entries, e.opts()); err != nil {
		t.Fatal(err)
	}
	small := []IDTimeLockEntry{{Address: bob.Address, Amount: "999999", UnlockSlot: 100}}
	if err := e.chain.CheckTimeLockMinimum(ctx, alice.Address, 6, small, e.opts()); problemOf(err) != "time-lock-entry-below-minimum" {
		t.Fatalf("an entry below a whole unit: %v", err)
	}
	lock := e.mustDraft(e.chain.DraftTimeLockTransfer(ctx, alice.Address, 5, asset, entries, e.opts()))
	if len(lock.EscrowIDs) != 2 || lock.EscrowIDs[0] == lock.EscrowIDs[1] {
		t.Fatalf("escrow ids %v", lock.EscrowIDs)
	}
	_, activity := e.finish(lock, "time-lock-transfer", sign(alice))
	if !hasLine(activity, "recipient", bob.Address, asset, "5000000") || activity.Lines[0].Note != "unlocks at slot 100" {
		t.Fatalf("time lock row: %+v", activity)
	}
	// TIME_LOCK_CLAIM of the first lock.
	claim := e.mustDraft(e.chain.DraftTimeLockClaim(ctx, bob.Address, 5, asset, lock.EscrowIDs[:1], e.opts()))
	_, activity = e.finish(claim, "time-lock-claim", sign(bob))
	if !hasLine(activity, "lock", "", asset, "") || activity.Lines[0].Note != lock.EscrowIDs[0] {
		t.Fatalf("time lock claim row: %+v", activity)
	}
	if _, err := e.chain.DraftTimeLockClaim(ctx, bob.Address, 6, asset, []string{lock.EscrowIDs[0], lock.EscrowIDs[0]}, e.opts()); errorCode(err) != "BuildRefused" {
		t.Fatalf("a lock claimed twice in one transaction: %v", err)
	}

	// HTLC_LOCK, HTLC_CLAIM, HTLC_REFUND with a secret the SDK makes.
	secret, err := e.s.NewHTLCSecret(ctx)
	if err != nil || len(secret) != 64 {
		t.Fatal(secret, err)
	}
	hashLock, err := e.s.HTLCHashLock(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(mustHex(t, secret)); hex.EncodeToString(sum[:]) != hashLock {
		t.Fatal("the hash lock is not the SHA-256 of the secret")
	}
	if err = e.chain.CheckHTLCExpiry(ctx, alice.Address, 100, 150, e.opts()); problemOf(err) != "htlc-expiry-too-soon" {
		t.Fatalf("an expiry 50 blocks away (the network wants 900): %v", err)
	}
	if err = e.chain.CheckHTLCExpiry(ctx, alice.Address, 100, 1000, e.opts()); err != nil {
		t.Fatal(err)
	}
	htlc := e.mustDraft(e.chain.DraftHTLCLock(ctx, alice.Address, 6, asset, bob.Address, "77", hashLock, 1000, e.opts()))
	if len(htlc.EscrowIDs) != 1 || htlc.EscrowIDs[0] != htlc.ID {
		t.Fatalf("a hash lock's id is its transaction's: %v %s", htlc.EscrowIDs, htlc.ID)
	}
	_, activity = e.finish(htlc, "htlc-lock", sign(alice))
	if !hasLine(activity, "recipient", bob.Address, asset, "77") || !strings.Contains(activity.Lines[0].Note, hashLock) || !strings.Contains(activity.Lines[0].Note, "1000") {
		t.Fatalf("hash lock row: %+v", activity)
	}
	hclaim := e.mustDraft(e.chain.DraftHTLCClaim(ctx, bob.Address, 7, asset, htlc.ID, secret, e.opts()))
	if _, activity = e.finish(hclaim, "htlc-claim", sign(bob)); activity.Lines[0].Note != htlc.ID {
		t.Fatalf("hash lock claim row: %+v", activity)
	}
	if _, err = e.chain.DraftHTLCClaim(ctx, bob.Address, 8, asset, htlc.ID, "00", e.opts()); err == nil {
		t.Fatal("a secret of the wrong length was taken")
	}
	refund := e.mustDraft(e.chain.DraftHTLCRefund(ctx, alice.Address, 7, asset, htlc.ID, e.opts()))
	if _, activity = e.finish(refund, "htlc-refund", sign(alice)); activity.Lines[0].Note != htlc.ID {
		t.Fatalf("hash lock refund row: %+v", activity)
	}
}

func TestAllTypesSwap(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	maker, taker := e.account("maker"), e.account("taker")
	asset := strings.Repeat("b2", 32)
	terms := IDOfferTerms{
		Maker: maker.Address, Give: IDOfferSide{Asset: asset, Amount: "500"}, Want: IDOfferSide{Asset: tnRoot, Amount: "9000"},
		ExpiryHeight: 5000, MakerNonce: 4,
	}
	offer, err := e.chain.DraftOffer(ctx, terms)
	if err != nil {
		t.Fatal(err)
	}
	defer offer.Release(ctx)
	if offer.Preview.Kind != "offer" || offer.Preview.Maker != maker.Address || offer.Preview.Give != terms.Give || offer.Preview.Want != terms.Want || offer.Preview.MakerNonce != 4 {
		t.Fatalf("offer preview %+v", offer.Preview)
	}
	signedOffer, err := offer.Sign(ctx, false, IDSigner{Account: maker})
	if err != nil {
		t.Fatal(err)
	}
	defer signedOffer.Release(ctx)
	if err = signedOffer.Verify(ctx, maker, nil); err != nil {
		t.Fatal(err)
	}
	if err = signedOffer.Verify(ctx, taker, nil); errorCode(err) != "InvalidSignature" {
		t.Fatalf("an offer verified against another key: %v", err)
	}
	// The offer file and the offer's bytes read back to the same offer.
	fromFile, err := e.chain.ReadOffer(ctx, signedOffer.File)
	if err != nil {
		t.Fatal(err)
	}
	defer fromFile.Release(ctx)
	fromBytes, err := e.chain.ReadOfferBytes(ctx, signedOffer.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	defer fromBytes.Release(ctx)
	if fromFile.Summary.ID != offer.ID || fromBytes.Summary.ID != offer.ID || fromFile.File != signedOffer.File {
		t.Fatalf("the offer file does not read back: %+v", fromFile.Summary)
	}
	if err = fromFile.Verify(ctx, maker, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = e.chain.ReadOffer(ctx, `{"version":1}`); errorCode(err) != "BuildRefused" {
		t.Fatalf("a malformed offer file: %v", err)
	}
	// The maker's witness made on another device gives the same offer.
	witness, err := offer.Witness(ctx, 0, maker, false)
	if err != nil {
		t.Fatal(err)
	}
	attached, err := offer.Attach(ctx, []IDWitness{witness})
	if err != nil {
		t.Fatal(err)
	}
	defer attached.Release(ctx)
	if attached.Summary.ID != offer.ID || attached.Summary.MakerNonce != 4 {
		t.Fatalf("attached offer %+v", attached.Summary)
	}

	if err = e.chain.CheckOfferExpiry(ctx, 4999, 5000); err != nil {
		t.Fatal(err)
	}
	if err = e.chain.CheckOfferExpiry(ctx, 5000, 5000); problemOf(err) != "offer-expired" {
		t.Fatalf("an offer open at its expiry height: %v", err)
	}

	// SWAP: the taker carries the offer.
	swap := e.mustDraft(e.chain.DraftSwap(ctx, taker.Address, 3, fromFile, e.opts()))
	read, activity := e.finish(swap, "swap", IDSigner{Account: taker})
	if !hasLine(activity, "received", maker.Address, asset, "500") || !hasLine(activity, "paid", maker.Address, tnRoot, "9000") {
		t.Fatalf("swap row: %+v", activity)
	}
	// The offer reads back out of the swap's bytes.
	signedSwap, err := swap.Sign(ctx, IDSigner{Account: taker})
	if err != nil {
		t.Fatal(err)
	}
	carried, err := e.chain.SwapOffer(ctx, signedSwap.Bytes, e.idRelay.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	defer carried.Release(ctx)
	if carried.Summary.ID != offer.ID || carried.Summary.Maker != maker.Address || read.Kind != "swap" {
		t.Fatalf("the swap's offer: %+v", carried.Summary)
	}
	if err = carried.Verify(ctx, maker, nil); err != nil {
		t.Fatal(err)
	}
	// The maker cannot be the taker.
	if _, err = e.chain.DraftSwap(ctx, maker.Address, 5, fromFile, e.opts()); errorCode(err) != "BuildRefused" {
		t.Fatalf("a swap with oneself: %v", err)
	}
	if _, err = e.chain.DraftSwap(ctx, taker.Address, 3, nil, e.opts()); errorCode(err) != "InvalidArgument" {
		t.Fatalf("a swap with no offer: %v", err)
	}
}

func TestAllTypesFollowTheMilestone(t *testing.T) {
	// A network whose switches are off refuses the operations of the asset release as the node does,
	// before anything is signed.
	e := newTNEnvWith(t, func(configuration map[string]any) {
		milestone := configuration["milestone"].(map[string]any)
		for _, key := range []string{"seedbed.assets", "seedbed.timeLocks", "seedbed.htlc", "seedbed.swaps"} {
			milestone[key] = false
		}
	})
	ctx := t.Context()
	a := e.account("milestone alice")
	asset := strings.Repeat("a1", 32)
	_, err := e.chain.DraftTimeLockTransfer(ctx, a.Address, 2, asset, []IDTimeLockEntry{{Address: a.Address, Amount: "1", UnlockSlot: 1}}, e.opts())
	if errorCode(err) != "BuildRefused" {
		t.Fatalf("a time lock before the milestone turns it on: %v", err)
	}
	if _, err = e.chain.DraftAssetCreate(ctx, a.Address, 2, IDAssetSpec{Name: "A", Symbol: "A", Supply: "1"}, e.opts()); errorCode(err) != "BuildRefused" {
		t.Fatalf("an asset before the milestone turns assets on: %v", err)
	}
	if _, err = e.chain.DraftHTLCRefund(ctx, a.Address, 2, asset, strings.Repeat("c3", 32), e.opts()); errorCode(err) != "BuildRefused" {
		t.Fatalf("a hash lock with the switch off: %v", err)
	}
	// Offline, with no relay answer, the rules are the host's to say: none in force refuses.
	if _, err = e.chain.DraftHTLCRefund(ctx, a.Address, 2, asset, strings.Repeat("c3", 32), IDDraftOptions{}); errorCode(err) != "BuildRefused" {
		t.Fatalf("a hash lock with no rules in force: %v", err)
	}
	d, err := e.chain.DraftHTLCRefund(ctx, a.Address, 2, asset, strings.Repeat("c3", 32), IDDraftOptions{Offline: &IDOfflineRules{AssetFees: true, Assets: true, HTLC: true}})
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Release(ctx)
}

// A text that is not UTF-8 is refused: JSON carries its bytes to the module as U+FFFD, and the
// draft would commit to another text than the caller's. A U+FFFD that the caller wrote stays.
func TestDraftRefusesTextThatIsNotUTF8(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	outputs := []IDRecipient{{Address: bob.Address, Amount: "1000000000000000000"}}
	spec := func(name string) IDAssetSpec {
		return IDAssetSpec{Name: name, Symbol: "GOLD", Decimals: 6, Supply: "1000000"}
	}
	for _, text := range []string{"caf\u00e9 7", "caf\ufffd 7"} {
		draft := e.mustDraft(e.chain.DraftTransfer(ctx, alice.Address, 2, outputs, e.withMemo(text)))
		if read, _ := e.finish(draft, "transfer", IDSigner{Account: alice}); read.Memo != text {
			t.Fatalf("memo %q was signed as %q", text, read.Memo)
		}
		e.finish(e.mustDraft(e.chain.DraftAssetCreate(ctx, alice.Address, 2, spec(text), e.opts())), "asset-create", IDSigner{Account: alice})
	}
	for _, text := range []string{"caf\xe9 7", "caf\xc3"} {
		if draft, err := e.chain.DraftTransfer(ctx, alice.Address, 2, outputs, e.withMemo(text)); errorCode(err) != "InvalidArgument" {
			t.Errorf("memo %q: draft %+v, error %v", text, draft, err)
		}
		if draft, err := e.chain.DraftAssetCreate(ctx, alice.Address, 2, spec(text), e.opts()); errorCode(err) != "InvalidArgument" {
			t.Errorf("asset name %q: draft %+v, error %v", text, draft, err)
		}
	}
}
