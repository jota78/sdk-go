package iceroot

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var tnStamp = map[string]any{"index": 1, "hash": tnGenesis}

func tnAnswer(extra map[string]any) map[string]any {
	answer := map[string]any{"block_identifier": tnStamp, "timestamp": 1797012000000}
	for k, v := range extra {
		answer[k] = v
	}
	return answer
}

// The relay's reads of an account and its locks, and the submission, over the Go transport and the
// module, against a local relay that answers as the node's API does.
func TestRelayReadsAndSubmission(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	asset := strings.Repeat("a1", 32)
	lockID := strings.Repeat("e5", 32)
	currency := map[string]any{"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": asset}}

	e.relay.set("/account/details", tnAnswer(map[string]any{
		"address": alice.Address, "exists": true, "ever_validator": false, "nonce": "7", "mempool_nonce": "9",
		"authentication": map[string]any{"state": "key", "key_id": keyID(t, alice)},
		"locks":          map[string]any{"as_recipient": []any{}, "as_sender": []any{}, "recipient_count": 0, "sender_count": 0},
	}))
	got, raw, err := e.idRelay.AccountDetails(ctx, e.transport, alice.Address)
	if err != nil {
		t.Fatal(err)
	}
	if got.Nonce != 7 || got.MempoolNonce != 9 || !got.Exists || got.Address != alice.Address {
		t.Fatalf("details %+v", got)
	}
	if request := e.relay.last("/account/details"); !strings.Contains(request.Body, alice.Address) {
		t.Fatalf("the request: %s", request.Body)
	}
	// The raw answer is what the signer plan reads.
	plan, err := e.chain.PlanSigners(ctx, raw, alice)
	if err != nil || plan.Address != alice.Address || plan.State != "key" {
		t.Fatalf("plan %+v %v", plan, err)
	}

	e.relay.set("/account/locks", tnAnswer(map[string]any{
		"locks": []any{map[string]any{
			"lock_id": lockID, "kind": "time-lock", "role": "recipient", "currency": currency, "amount": "5000000",
			"sender": alice.Address, "recipient": bob.Address, "claimable_now": true,
			"state": "open", "created": map[string]any{"transaction_identifier": map[string]any{"hash": strings.Repeat("d4", 32)}, "height": 1},
			"unlock_slot": 100, "unlock_time": 600,
		}},
		"total_count": 1,
	}))
	locks, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Role: LockRoleRecipient, Kind: LockKindTimeLock, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(locks.Locks) != 1 || locks.Locks[0].LockID != lockID || !locks.Locks[0].ClaimableNow || locks.Locks[0].Currency.Metadata.AssetID != asset || locks.Locks[0].Amount != "5000000" {
		t.Fatalf("locks %+v", locks)
	}
	var asked map[string]any
	if err = json.Unmarshal([]byte(e.relay.last("/account/locks").Body), &asked); err != nil || asked["role"] != "recipient" || asked["kind"] != "time-lock" {
		t.Fatalf("the locks request: %v %v", asked, err)
	}

	e.relay.set("/lock", tnAnswer(map[string]any{"lock": map[string]any{
		"lock_id": lockID, "kind": "time-lock", "currency": currency, "amount": "5000000",
		"sender": alice.Address, "recipient": bob.Address, "state": "open",
		"created": map[string]any{"transaction_identifier": map[string]any{"hash": strings.Repeat("d4", 32)}, "height": 1},
		"closed":  nil, "secret": nil, "unlock_slot": 100, "unlock_time": 600,
	}}))
	lock, err := e.idRelay.Lock(ctx, e.transport, lockID)
	if err != nil || lock.LockID != lockID || lock.Kind != "time-lock" || lock.State != "open" || lock.UnlockSlot == nil || *lock.UnlockSlot != 100 {
		t.Fatalf("lock %+v %v", lock, err)
	}

	// The submission of a signed transfer, accepted and broadcast.
	draft := e.mustDraft(e.chain.DraftTransfer(ctx, alice.Address, 8, []IDRecipient{{Address: bob.Address, Amount: "1"}}, e.opts()))
	signed, err := draft.Sign(ctx, IDSigner{Account: alice})
	if err != nil {
		t.Fatal(err)
	}
	e.relay.set("/transaction/submit", map[string]any{
		"accepted": []any{map[string]any{"hash": signed.ID}}, "broadcast": []any{map[string]any{"hash": signed.ID}},
		"excess": []any{}, "invalid": []any{},
	})
	answer, err := e.idRelay.Submit(ctx, e.transport, signed)
	if err != nil {
		t.Fatal(err)
	}
	var verdict struct {
		Accepted []struct{ Hash string } `json:"accepted"`
	}
	if err = json.Unmarshal(answer, &verdict); err != nil || len(verdict.Accepted) != 1 || verdict.Accepted[0].Hash != signed.ID {
		t.Fatalf("the verdict %s %v", answer, err)
	}
	if body := e.relay.last("/transaction/submit").Body; !strings.Contains(body, hexOf(signed.Bytes)) {
		t.Fatal("the transaction's bytes were not sent")
	}
}

// The lock read keeps the transactions that opened and closed a lock and the safe claim height of a
// hash lock (api.md section 4.29). An open lock has a null closing event.
func TestLockKeepsItsEventsAndSafeClaimHeight(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("lock events alice"), e.account("lock events bob")
	lockID, opening, closing := strings.Repeat("e5", 32), strings.Repeat("d4", 32), strings.Repeat("c3", 32)
	event := func(hash string, height int) map[string]any {
		return map[string]any{"transaction_identifier": map[string]any{"hash": hash}, "height": height}
	}
	hashLock := map[string]any{"hash_lock": strings.Repeat("92", 32), "expiry_height": 5000, "expiry_final": false, "safe_claim_until_height": 5000}
	timeLock := map[string]any{"unlock_slot": 100, "unlock_time": 600}
	noDeadline := map[string]any{"hash_lock": strings.Repeat("92", 32), "expiry_height": 5000, "expiry_final": false}
	cases := []struct {
		name   string
		kind   string
		state  string
		closed any
		secret any
		fields map[string]any
	}{
		{"an open hash lock", LockKindHTLC, "open", nil, nil, hashLock},
		{"a claimed hash lock", LockKindHTLC, "claimed", event(closing, 40), strings.Repeat("ab", 32), hashLock},
		{"an open time lock", LockKindTimeLock, "open", nil, nil, timeLock},
		{"a hash lock without the safe claim height", LockKindHTLC, "open", nil, nil, noDeadline},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sent := map[string]any{
				"lock_id": lockID, "kind": c.kind, "amount": "5000000", "sender": alice.Address, "recipient": bob.Address, "state": c.state,
				"currency": map[string]any{"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": strings.Repeat("a1", 32)}},
				"created":  event(opening, 10), "closed": c.closed, "secret": c.secret,
			}
			for field, value := range c.fields {
				sent[field] = value
			}
			e.relay.set("/lock", tnAnswer(map[string]any{"lock": sent}))
			lock, err := e.idRelay.Lock(ctx, e.transport, lockID)
			if err != nil {
				t.Fatal(err)
			}
			if lock.Created == nil || lock.Created.TransactionIdentifier.Hash != opening || lock.Created.Height != 10 {
				t.Errorf("created %+v", lock.Created)
			}
			if c.closed == nil {
				if lock.Closed != nil {
					t.Errorf("an open lock reads closed %+v", lock.Closed)
				}
			} else if lock.Closed == nil || lock.Closed.TransactionIdentifier.Hash != closing || lock.Closed.Height != 40 {
				t.Errorf("closed %+v", lock.Closed)
			}
			if _, given := c.fields["safe_claim_until_height"]; !given {
				if lock.SafeClaimUntilHeight != nil {
					t.Errorf("an omitted safe claim height reads %d", *lock.SafeClaimUntilHeight)
				}
			} else if lock.SafeClaimUntilHeight == nil || *lock.SafeClaimUntilHeight != 5000 {
				t.Errorf("safe claim height %v", lock.SafeClaimUntilHeight)
			}
		})
	}
}

func TestAccountLocksNextPageWithTheDefaultLimit(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("locks alice"), e.account("locks bob")
	asset := strings.Repeat("a1", 32)
	currency := map[string]any{"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": asset}}
	txHash := strings.Repeat("d4", 32)
	lockID := func(i int) string { return fmt.Sprintf("%064x", i+1) }
	makeLocks := func(from, count int) []any {
		rows := make([]any, count)
		for i := range count {
			rows[i] = map[string]any{
				"lock_id": lockID(from + i), "kind": "time-lock", "role": "recipient", "currency": currency, "amount": "5000000",
				"sender": alice.Address, "recipient": bob.Address, "claimable_now": true,
				"state": "open", "created": map[string]any{"transaction_identifier": map[string]any{"hash": txHash}, "height": 1},
				"unlock_slot": 100, "unlock_time": 600,
			}
		}
		return rows
	}

	e.relay.set("/account/locks", tnAnswer(map[string]any{
		"locks": makeLocks(0, 100), "total_count": 150, "next_offset": 100,
	}))
	first, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Role: LockRoleRecipient})
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	if len(first.Locks) != 100 || first.TotalCount != 150 || first.NextOffset == nil || *first.NextOffset != 100 {
		t.Fatalf("first page = len %d total %d next %v", len(first.Locks), first.TotalCount, first.NextOffset)
	}

	e.relay.set("/account/locks", tnAnswer(map[string]any{
		"locks": makeLocks(100, 50), "total_count": 150, "next_offset": nil,
	}))
	second, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{
		Role: LockRoleRecipient, Offset: *first.NextOffset,
	})
	if err != nil {
		t.Fatalf("second page with Offset=100 and Limit=0: %v", err)
	}
	if len(second.Locks) != 50 || second.TotalCount != 150 || second.NextOffset != nil {
		t.Fatalf("second page = len %d total %d next %v", len(second.Locks), second.TotalCount, second.NextOffset)
	}
	if second.Locks[0].LockID != lockID(100) || second.Locks[49].LockID != lockID(149) {
		t.Fatalf("second page ids %s .. %s", second.Locks[0].LockID, second.Locks[49].LockID)
	}
	var asked struct {
		Offset uint64 `json:"offset"`
		Limit  uint64 `json:"limit"`
	}
	if err := json.Unmarshal([]byte(e.relay.last("/account/locks").Body), &asked); err != nil || asked.Offset != 100 || asked.Limit != 100 {
		t.Fatalf("second page request body = %s (err=%v), want offset=100 limit=100", e.relay.last("/account/locks").Body, err)
	}

	// Out-of-range limits and offsets are still rejected.
	if _, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Offset: 100, Limit: 101}); errorCode(err) != "InvalidRequest" {
		t.Fatalf("limit 101: got %v, want InvalidRequest", err)
	}
	if _, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Offset: 1_000_001}); errorCode(err) != "InvalidRequest" {
		t.Fatalf("offset 1000001: got %v, want InvalidRequest", err)
	}
}

func TestPagedReadsUseCoreDefaults(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	bob := e.account("paging bob")
	asset := strings.Repeat("a1", 32)

	// IDPage omits zero Offset and zero Limit so the core supplies its own defaults.
	if raw, err := json.Marshal(IDPage{Offset: 100}); err != nil || string(raw) != `{"offset":100}` {
		t.Fatalf("IDPage{Offset: 100} = %s (%v)", raw, err)
	}
	if raw, err := json.Marshal(IDPage{Limit: 25}); err != nil || string(raw) != `{"limit":25}` {
		t.Fatalf("IDPage{Limit: 25} = %s (%v)", raw, err)
	}
	if raw, err := json.Marshal(IDPage{}); err != nil || string(raw) != `{}` {
		t.Fatalf("IDPage{} = %s (%v)", raw, err)
	}

	e.relay.set("/mempool", map[string]any{"transaction_identifiers": []any{}, "total_count": 0})
	e.relay.set("/validator/list", tnAnswer(map[string]any{"validators": []any{}, "total_count": 0}))
	e.relay.set("/validator/voters", tnAnswer(map[string]any{"voters": []any{}, "total_count": 0}))
	e.relay.set("/asset/list", tnAnswer(map[string]any{"assets": []any{}, "total_count": 0}))
	e.relay.set("/asset/exits", tnAnswer(map[string]any{
		"asset_id": asset, "migrated_out": "0", "exits": []any{}, "total_count": 0,
		"note": "the chain does not check the memo or the destination",
	}))
	e.relay.set("/account/locks", tnAnswer(map[string]any{"locks": []any{}, "total_count": 0}))
	e.relay.set("/finality/election", tnAnswer(map[string]any{"enforced": false}))

	routes := []struct {
		op   string
		path string
		base map[string]any
	}{
		{"mempool", "/mempool", map[string]any{}},
		{"validatorList", "/validator/list", map[string]any{}},
		{"validatorVoters", "/validator/voters", map[string]any{"name": "exampleval"}},
		{"assetList", "/asset/list", map[string]any{}},
		{"assetExits", "/asset/exits", map[string]any{"assetId": asset}},
		{"accountLocks", "/account/locks", map[string]any{"address": bob.Address}},
		{"finalityElection", "/finality/election", map[string]any{}},
	}

	pages := []struct {
		name       string
		page       any
		wantOffset uint64
		wantLimit  uint64
	}{
		{"offset only (IDPage)", IDPage{Offset: 100}, 100, 100},
		{"limit only (IDPage)", IDPage{Limit: 25}, 0, 25},
		{"both omitted (IDPage)", IDPage{}, 0, 100},
		{"offset only (map)", map[string]any{"offset": 100}, 100, 100},
		{"limit only (map)", map[string]any{"limit": 25}, 0, 25},
		{"empty map", map[string]any{}, 0, 100},
		{"null offset and limit", map[string]any{"offset": nil, "limit": nil}, 0, 100},
	}

	for _, r := range routes {
		for _, p := range pages {
			args := map[string]any{"page": p.page}
			for k, v := range r.base {
				args[k] = v
			}
			if _, err := e.idRelay.Read(ctx, e.transport, r.op, args); err != nil {
				t.Fatalf("%s %s: %v", r.op, p.name, err)
			}
			var asked struct {
				Offset uint64 `json:"offset"`
				Limit  uint64 `json:"limit"`
			}
			body := e.relay.last(r.path).Body
			if err := json.Unmarshal([]byte(body), &asked); err != nil || asked.Offset != p.wantOffset || asked.Limit != p.wantLimit {
				t.Fatalf("%s %s: body=%s (err=%v), want offset=%d limit=%d", r.op, p.name, body, err, p.wantOffset, p.wantLimit)
			}
		}

		// Explicit limit: 0 is still refused by the core.
		zeroArgs := map[string]any{"page": map[string]any{"offset": 0, "limit": 0}}
		for k, v := range r.base {
			zeroArgs[k] = v
		}
		if _, err := e.idRelay.Read(ctx, e.transport, r.op, zeroArgs); errorCode(err) != "InvalidRequest" {
			t.Fatalf("%s explicit limit=0: got %v, want InvalidRequest", r.op, err)
		}
	}
}

func hexOf(b []byte) string { return strings.ToLower(hex.EncodeToString(b)) }

// A hash lock is refunded only once its expiry is final, and an early refund is refused clearly,
// before anything is built, with the node's own name (htlc_not_expired) in the sdk-rust spelling.
func TestIDLockRefundWaitsForFinalExpiry(t *testing.T) {
	yes, no := true, false
	height := uint64(1200)
	open := IDLock{Kind: LockKindHTLC, State: "open", ExpiryHeight: &height}

	cases := []struct {
		name    string
		lock    IDLock
		problem string
	}{
		{"expiry final", withFinal(open, &yes), ""},
		{"expiry passed by the tip only", withFinal(open, &no), "htlc-not-expired"},
		{"the relay does not say", open, "htlc-not-expired"},
		{"a time lock", IDLock{Kind: LockKindTimeLock, State: "open"}, "escrow-kind-mismatch"},
		{"already refunded", IDLock{Kind: LockKindHTLC, State: "refunded", ExpiryFinal: &yes}, "escrow-entry-not-found"},
		{"already claimed", IDLock{Kind: LockKindHTLC, State: "claimed", ExpiryFinal: &yes}, "escrow-entry-not-found"},
	}
	for _, c := range cases {
		err := c.lock.CheckRefund()
		if c.problem == "" {
			if err != nil || !c.lock.RefundOpen() {
				t.Fatalf("%s: %v, RefundOpen %v", c.name, err, c.lock.RefundOpen())
			}
			continue
		}
		if problemOf(err) != c.problem || c.lock.RefundOpen() {
			t.Fatalf("%s: %v (problem %q), RefundOpen %v", c.name, err, problemOf(err), c.lock.RefundOpen())
		}
	}
	err := withFinal(open, &no).CheckRefund()
	var refused *Error
	if !asError(err, &refused) || !strings.Contains(refused.Message, "1200") || !strings.Contains(refused.Message, "final") || !strings.Contains(string(refused.Details), `"expiry_height":"1200"`) || !strings.Contains(string(refused.Details), `"expiry_final":false`) {
		t.Fatalf("the refusal does not say what to wait for: %v", err)
	}
}

func withFinal(lock IDLock, final *bool) IDLock {
	lock.ExpiryFinal = final
	return lock
}

func TestHistoryUnconfiguredRequestBytes(t *testing.T) {
	ctx := t.Context()
	id, rows := historyBlock(t, "sealed")
	relay, transport, replay := connectHistory(t,
		historyExchange{"one.example", "/network/options", false, 200, historyCapture(t, "1")},
		historyExchange{"one.example", "/block", false, 200, historyCapture(t, "7")},
		historyExchange{"one.example", "/block/transaction", false, 200, historyCapture(t, "8")},
	)
	if _, err := relay.Read(ctx, transport, "networkOptions", nil); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"block": map[string]int{"index": 2}, "includeRaw": true, "historyVersion": 1}
	_, body, err := relay.Raw(ctx, transport, "block", args)
	if err != nil || !bytes.Equal(body, historyCapture(t, "7")) {
		t.Fatalf("original block: %v", err)
	}
	got, err := relay.Read(ctx, transport, "blockTransaction", historyQuery(id, rows[0]))
	if err != nil {
		t.Fatal(err)
	}
	row, err := ParseNodeTransaction(got)
	if err != nil || row.Metadata.Raw == "" || row.Metadata.WitnessStatus != "" {
		t.Fatalf("original transaction: %v", err)
	}
	const network = `"network_identifier":{"blockchain":"iceroot","network":"iceroot-devnet"}`
	want := []string{
		`{` + network + `}`,
		`{` + network + `,"block_identifier":{"index":2},"include_raw":true}`,
		`{` + network + `,"block_identifier":{"index":2,"hash":"` + id.Hash + `"},"transaction_identifier":{"hash":"` + rows[0].TransactionIdentifier.Hash + `"},"include_raw":true}`,
	}
	if !slices.Equal(replay.bodies[1:], want) {
		t.Fatalf("wire changed: %s", replay.bodies)
	}
}

func TestHistoryRefreshAndDowngrade(t *testing.T) {
	ctx := t.Context()
	id, rows := historyBlock(t, "sealed")
	relay, transport, _ := connectHistory(t,
		historyExchange{"one.example", "/block", false, 400, historyFixture(t, "error-history-version-required")},
		historyExchange{"one.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")},
		historyExchange{"one.example", "/block", true, 200, historyFixture(t, "block.sealed")},
		historyExchange{"one.example", "/block/transaction", true, 200, historyFixture(t, "block-transaction.sealed")},
		historyExchange{"one.example", "/mempool/transaction", false, 200, finFixture(t, "mempool-transaction.answer.json")},
		historyExchange{"one.example", "/block", true, 400, historyCapture(t, "16")},
		historyExchange{"one.example", "/block", false, 200, historyCapture(t, "7")},
	)
	args := map[string]any{"block": map[string]int{"index": 2}, "includeRaw": true}
	decoded, raw, err := relay.Raw(ctx, transport, "block", args)
	if err != nil || !bytes.Equal(raw, historyFixture(t, "block.sealed")) || !bytes.Contains(decoded, []byte(`"witness_status":"sealed"`)) || len(args) != 2 {
		t.Fatalf("block: %v", err)
	}
	query := historyQuery(id, rows[0])
	query["history_version"] = 1
	decoded, err = relay.Read(ctx, transport, "blockTransaction", query)
	row, parseErr := ParseNodeTransaction(decoded)
	if err != nil || parseErr != nil || row.Metadata.WitnessStatus != "sealed" || row.Metadata.Raw != "" {
		t.Fatalf("lookup: %v %v", err, parseErr)
	}
	if _, err := relay.Read(ctx, transport, "mempoolTransaction", map[string]any{"transaction": finTx, "historyVersion": 1}); err != nil {
		t.Fatal(err)
	}
	_, err = relay.Read(ctx, transport, "block", args)
	checkHistoryRefusal(t, err, "unknown_field")
	if _, err = relay.Read(ctx, transport, "block", args); err != nil {
		t.Fatal(err)
	}
}

func checkHistoryRefusal(t testing.TB, err error, want string) {
	t.Helper()
	e, ok := err.(*Error)
	var d struct {
		Status, Code   int
		Field, Refusal string
	}
	if !ok || e.Code != "Node" || json.Unmarshal(e.Details, &d) != nil || d.Status != 400 || d.Code != 1000 ||
		d.Field != "history_version" || d.Refusal != want {
		t.Fatalf("missing %s details: %+v", want, err)
	}
}

func TestHistoryRefusalIsBounded(t *testing.T) {
	refusal := historyExchange{"one.example", "/block", false, 400, historyFixture(t, "error-history-version-required")}
	options := historyExchange{"one.example", "/network/options", false, 200, historyFixture(t, "options.history.relay")}
	retry := refusal
	retry.version = true
	for _, supported := range []bool{true, false} {
		steps := []historyExchange{refusal, options}
		if supported {
			steps = append(steps, retry)
		} else {
			steps[1].body = historyFixture(t, "options.unconfigured.relay")
		}
		relay, transport, _ := connectHistory(t, steps...)
		_, err := relay.Read(t.Context(), transport, "block", nil)
		checkHistoryRefusal(t, err, "history_version_required")
	}
}

func TestTheRulesFollowAMilestoneThatBeginsAfterTheConnection(t *testing.T) {
	e := newTNEnvWith(t, func(configuration map[string]any) {
		milestone := configuration["milestone"].(map[string]any)
		milestone["seedbed.assets"] = false
		milestone["activeValidators"] = 21
	})
	ctx := t.Context()
	alice := e.account("milestone change alice")

	const epoch = 1797012000
	tip := time.Unix(epoch+60*8, 0)
	var status map[string]any
	if err := json.Unmarshal(tnFile(t, "network-status.enforced.answer.json"), &status); err != nil {
		t.Fatal(err)
	}
	status["current_block_timestamp"] = tip.UnixMilli()
	status["metadata"].(map[string]any)["chain_id"] = 17668
	status["genesis_block_identifier"].(map[string]any)["hash"] = tnGenesis
	e.relay.set("/network/status", status)

	opts, err := e.idRelay.DraftOptions(ctx, e.transport, IDDraftOptions{})
	if err != nil {
		t.Fatalf("initial DraftOptions: %v", err)
	}
	if _, err := e.chain.DraftAssetCreate(ctx, alice.Address, 5, IDAssetSpec{
		Name: "Gold", Symbol: "GLD", Decimals: 6, Supply: "1000000",
	}, opts); errorCode(err) != "BuildRefused" {
		t.Fatalf("DraftAssetCreate before milestone: got %v, want BuildRefused", err)
	}
	w, err := e.idRelay.TimeLockWindow(ctx, e.transport, tip)
	if err != nil || w.RoundSlots != 21 || w.EarliestUnlockSlot != 63 {
		t.Fatalf("TimeLockWindow before milestone: %+v err=%v", w, err)
	}

	// The milestone activates on the live relay: the existing IDRelay picks up the new rules.
	e.relay.set("/network/configuration", tnFile(t, "network-configuration.testnet.answer.json"))
	opts, err = e.idRelay.DraftOptions(ctx, e.transport, IDDraftOptions{})
	if err != nil {
		t.Fatalf("DraftOptions after milestone: %v", err)
	}
	draft, err := e.chain.DraftAssetCreate(ctx, alice.Address, 5, IDAssetSpec{
		Name: "Gold", Symbol: "GLD", Decimals: 6, Supply: "1000000",
	}, opts)
	if err != nil {
		t.Fatalf("DraftAssetCreate after milestone: %v", err)
	}
	_ = draft.Release(ctx)
	w, err = e.idRelay.TimeLockWindow(ctx, e.transport, tip)
	if err != nil || w.RoundSlots != 53 || w.EarliestUnlockSlot != 106 {
		t.Fatalf("TimeLockWindow after milestone: %+v err=%v", w, err)
	}

	// A relay that switches chain on a later configuration read is refused as WrongChain.
	e.relay.set("/network/configuration", testnetConfiguration(t, otherGenesis))
	if _, err := e.idRelay.DraftOptions(ctx, e.transport, IDDraftOptions{}); errorCode(err) != "WrongChain" {
		t.Fatalf("DraftOptions on wrong chain: got %v, want WrongChain", err)
	}
	if _, err := e.idRelay.TimeLockWindow(ctx, e.transport, tip); errorCode(err) != "WrongChain" {
		t.Fatalf("TimeLockWindow on wrong chain: got %v, want WrongChain", err)
	}
}
