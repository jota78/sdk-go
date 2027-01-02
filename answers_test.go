package iceroot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReceivedAnswerKinds(t *testing.T) {
	const (
		recipient = "tice1wehryftvx7hd6wgmx846x6u562f4gq6lzeupy0uxvnasz0rnkujqg27fry"
		sender    = "tice1clkfm76tejny4mk93mwzu7pstkxtc90j6tcnsv0cwkz9tu9kn7nqz9jaye"
		blockHash = "a6e1edb0c522f458fa609ad9d1c8afbc3690da80b37ff91f383bbfbf6d48ccbe"
		txHash    = "ab5de93e311dd1430b1c69616b8b693028ba985dcfaef649f9a8071256f3c378"
		goldID    = "11111111111111111111111111111111111111111111111111111111111111aa"
	)
	rootCurrency := map[string]any{
		"symbol": "ROOT", "decimals": 18, "metadata": map[string]any{"asset_id": RootAssetID},
	}
	goldCurrency := map[string]any{
		"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": goldID},
	}

	cases := []struct {
		kind      IDReceivedKind
		withSend  bool
		currency  map[string]any
		amountVal string
	}{
		{ReceivedKindIssue, false, rootCurrency, "60000000000000000000000000"},
		{ReceivedKindTransfer, true, rootCurrency, "1000"},
		{ReceivedKindDonation, false, rootCurrency, "95000000000000000"},
		{ReceivedKindReward, false, rootCurrency, "1710000000000000000"},
		{ReceivedKindAssetCreate, true, goldCurrency, "250000000"},
		{ReceivedKindTimeLockClaim, true, goldCurrency, "5000000"},
		{ReceivedKindHTLCClaim, true, goldCurrency, "2000000"},
		{ReceivedKindHTLCRefund, true, goldCurrency, "1000000"},
		{ReceivedKindSwap, true, goldCurrency, "500"},
		{IDReceivedKind("future_credit_kind"), false, goldCurrency, "42"},
	}

	rows := make([]map[string]any, len(cases))
	for i, c := range cases {
		row := map[string]any{
			"block_identifier":       map[string]any{"index": 2, "hash": blockHash},
			"timestamp":              1767225608000,
			"transaction_identifier": map[string]any{"hash": txHash},
			"index":                  i,
			"kind":                   string(c.kind),
			"address":                recipient,
			"amount":                 map[string]any{"value": c.amountVal, "currency": c.currency},
		}
		if c.withSend {
			row["sender"] = sender
		}
		rows[i] = row
	}
	payload, err := json.Marshal(map[string]any{
		"block_identifier": map[string]any{"index": 2, "hash": blockHash},
		"timestamp":        1767225608000,
		"rows":             rows,
		"total_count":      15,
		"next_offset":      10,
	})
	if err != nil {
		t.Fatal(err)
	}

	var got IDReceivedAnswer
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("unmarshal received answer: %v", err)
	}
	if len(got.Rows) != len(cases) || got.TotalCount != 15 || got.NextOffset == nil || *got.NextOffset != 10 {
		t.Fatalf("answer summary: len=%d total=%d next=%v", len(got.Rows), got.TotalCount, got.NextOffset)
	}
	for i, c := range cases {
		row := got.Rows[i]
		if row.Kind != c.kind {
			t.Fatalf("row %d: kind %q, want %q", i, row.Kind, c.kind)
		}
		if row.Amount.Value != c.amountVal {
			t.Fatalf("row %d: amount %q, want %q", i, row.Amount.Value, c.amountVal)
		}
		if c.withSend {
			if row.Sender == nil || *row.Sender != sender {
				t.Fatalf("row %d (%s): sender %v, want %q", i, c.kind, row.Sender, sender)
			}
		} else if row.Sender != nil {
			t.Fatalf("row %d (%s): unexpected sender %q", i, c.kind, *row.Sender)
		}
	}

	// Round-trip preserves a future kind and omits an absent next_offset / sender.
	got.NextOffset = nil
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var again IDReceivedAnswer
	if err := json.Unmarshal(wire, &again); err != nil {
		t.Fatal(err)
	}
	if again.Rows[len(cases)-1].Kind != IDReceivedKind("future_credit_kind") || again.NextOffset != nil {
		t.Fatalf("round-trip lost future kind or next_offset: %+v", again.Rows[len(cases)-1])
	}
}

func TestNetworkStatusSyncStagesAndWaitFinal(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	const epoch = 1797012000
	tip := time.Unix(epoch+60*8, 0)

	makeStatus := func(stage string, synced bool, withTarget, withFinalized bool) map[string]any {
		syncStatus := map[string]any{
			"current_index": 2,
			"stage":         stage,
			"synced":        synced,
		}
		if withTarget {
			syncStatus["target_index"] = 2
		}
		meta := map[string]any{
			"chain_id":         17668,
			"protocol_version": 1,
			"software_version": "0.1.0",
			"round":            2,
			"seats":            53,
		}
		if withFinalized {
			meta["finalized_height"] = 1
		}
		if stage == "upgrade_required" {
			meta["unknown_activation"] = map[string]any{"height": 3, "name": "future"}
		}
		return map[string]any{
			"current_block_identifier": map[string]any{"index": 2, "hash": finTip},
			"current_block_timestamp":  tip.UnixMilli(),
			"genesis_block_identifier": map[string]any{"index": 1, "hash": tnGenesis},
			"sync_status":              syncStatus,
			"metadata":                 meta,
		}
	}

	for _, tc := range []struct {
		stage         string
		want          IDSyncStage
		synced        bool
		withTarget    bool
		withFinalized bool
	}{
		{"idle", SyncStageIdle, true, true, true},
		{"syncing", SyncStageSyncing, false, true, true},
		{"upgrade_required", SyncStageUpgradeRequired, false, true, false},
		{"checkpoint_catchup", IDSyncStage("checkpoint_catchup"), false, false, false},
	} {
		e.relay.set("/network/status", makeStatus(tc.stage, tc.synced, tc.withTarget, tc.withFinalized))
		decoded, err := e.idRelay.Read(ctx, e.transport, "networkStatus", nil)
		if err != nil {
			t.Fatalf("networkStatus stage=%q: %v", tc.stage, err)
		}
		var status IDNetworkStatus
		if err := json.Unmarshal(decoded, &status); err != nil {
			t.Fatalf("unmarshal stage=%q: %v", tc.stage, err)
		}
		if status.SyncStatus.Stage != tc.want || status.SyncStatus.Synced != tc.synced {
			t.Fatalf("stage=%q: got %+v", tc.stage, status.SyncStatus)
		}
		if (status.SyncStatus.TargetIndex != nil) != tc.withTarget {
			t.Fatalf("stage=%q: target_index=%v wantPresent=%v", tc.stage, status.SyncStatus.TargetIndex, tc.withTarget)
		}
		if (status.Metadata.FinalizedHeight != nil) != tc.withFinalized {
			t.Fatalf("stage=%q: finalized_height=%v wantPresent=%v", tc.stage, status.Metadata.FinalizedHeight, tc.withFinalized)
		}
	}

	// TimeLockWindow succeeds while a relay is holding with upgrade_required.
	e.relay.set("/network/status", makeStatus("upgrade_required", false, true, true))
	if w, err := e.idRelay.TimeLockWindow(ctx, e.transport, tip); err != nil || w.TipSlot != 60 {
		t.Fatalf("TimeLockWindow on upgrade_required: %+v err=%v", w, err)
	}

	// WaitFinal keeps polling on upgrade_required instead of failing with BadResponse.
	s := testSDK(t)
	var upgradeStatus map[string]any
	if err := json.Unmarshal(finFixture(t, "network-status.enforced.answer.json"), &upgradeStatus); err != nil {
		t.Fatal(err)
	}
	syncObj := upgradeStatus["sync_status"].(map[string]any)
	syncObj["stage"] = "upgrade_required"
	syncObj["synced"] = false
	upgradeBody, err := json.Marshal(upgradeStatus)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	statusCalls := 0
	blockCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/network/configuration":
			_, _ = w.Write(finFixture(t, "network-configuration.answer.json"))
		case "/api/block/transaction":
			blockCalls++
			if blockCalls == 1 {
				_, _ = w.Write(finFixture(t, "block-transaction.pending.answer.json"))
			} else {
				_, _ = w.Write(finFixture(t, "block-transaction.pending-final.answer.json"))
			}
		case "/api/network/status":
			statusCalls++
			if statusCalls == 1 {
				_, _ = w.Write(upgradeBody)
			} else {
				_, _ = w.Write(finFixture(t, "network-status.enforced-two.answer.json"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{server.URL + "/api"}, ChainID: "27668", GenesisHash: finGenesis})
	chain, err := s.LoadIDChain(ctx, profile, idNetwork(t, "iceroot-devnet", finGenesis))
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Release(context.Background())
	transport, err := s.NewTransport(ctx, profile, TransportOptions{MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	var sleeps finSleeps
	result, err := chain.WaitFinal(ctx, transport, finTx, FinalityWaitOptions{Block: &finTipBlock, Sleep: sleeps.sleep})
	if err != nil || !result.Final || result.Block != finTipBlock {
		t.Fatalf("WaitFinal across upgrade_required: %+v err=%v", result, err)
	}
	if statusCalls != 2 || blockCalls != 2 {
		t.Fatalf("expected 2 status and 2 block calls, got status=%d block=%d", statusCalls, blockCalls)
	}
}

// The optional metadata of /network/status (api.md section 4.2, indexer.md for indexed_lag) stays in
// the typed answer, and what the node leaves out stays nil and unwritten.
func TestNetworkStatusKeepsOptionalMetadata(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	activation := map[string]any{
		"height": 250000, "protocol_version": 2, "seats": 30, "of": 53, "quorum": 36, "upgrade_required": false,
	}
	cases := []struct {
		name   string
		extra  map[string]any
		wanted func(IDNetworkStatusMetadata) bool
	}{
		{"a relay that is told of an unknown activation", map[string]any{"release": "v0.2.3-testnet.1", "unknown_activation": activation},
			func(m IDNetworkStatusMetadata) bool {
				return m.Release != nil && *m.Release == "v0.2.3-testnet.1" && m.IndexedLag == nil && m.UnknownActivation != nil &&
					*m.UnknownActivation == IDUnknownActivation{Height: 250000, ProtocolVersion: 2, Seats: 30, Of: 53, Quorum: 36}
			}},
		{"an indexer that is behind", map[string]any{"release": "v0.2.3-testnet.1", "indexed_lag": 12},
			func(m IDNetworkStatusMetadata) bool {
				return m.Release != nil && m.IndexedLag != nil && *m.IndexedLag == 12 && m.UnknownActivation == nil
			}},
		{"an indexer at the tip", map[string]any{"indexed_lag": 0},
			func(m IDNetworkStatusMetadata) bool {
				return m.Release == nil && m.IndexedLag != nil && *m.IndexedLag == 0 && m.UnknownActivation == nil
			}},
		{"nothing optional", nil,
			func(m IDNetworkStatusMetadata) bool {
				return m.Release == nil && m.IndexedLag == nil && m.UnknownActivation == nil
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var answer map[string]any
			if err := json.Unmarshal(tnFile(t, "network-status.enforced.answer.json"), &answer); err != nil {
				t.Fatal(err)
			}
			answer["genesis_block_identifier"].(map[string]any)["hash"] = tnGenesis
			metadata := answer["metadata"].(map[string]any)
			metadata["chain_id"] = 17668
			for _, field := range []string{"release", "indexed_lag", "unknown_activation"} {
				delete(metadata, field)
				if value, ok := c.extra[field]; ok {
					metadata[field] = value
				}
			}
			e.relay.set("/network/status", answer)
			raw, err := e.idRelay.Read(ctx, e.transport, "networkStatus", nil)
			if err != nil {
				t.Fatal(err)
			}
			var status IDNetworkStatus
			if err = json.Unmarshal(raw, &status); err != nil {
				t.Fatal(err)
			}
			if !c.wanted(status.Metadata) {
				t.Fatalf("metadata %+v from %s", status.Metadata, raw)
			}
			wire, err := json.Marshal(status.Metadata)
			if err != nil {
				t.Fatal(err)
			}
			var written map[string]any
			if err = json.Unmarshal(wire, &written); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"release", "indexed_lag", "unknown_activation"} {
				_, sent := c.extra[field]
				if _, kept := written[field]; kept != sent {
					t.Errorf("%s: sent %t, written %t", field, sent, kept)
				}
			}
		})
	}
}

func TestLockNotFoundNodeError(t *testing.T) {
	s := testSDK(t)
	ctx := t.Context()
	lockID := strings.Repeat("e5", 32)
	cfg := tnFile(t, "network-configuration.testnet.answer.json")

	var mu sync.Mutex
	lockStatus := http.StatusNotFound
	lockBody := `{"code":2006,"message":"lock_not_found","retriable":false}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st, body := lockStatus, lockBody
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/api") {
		case "/network/configuration":
			_, _ = w.Write(cfg)
		case "/lock":
			w.WriteHeader(st)
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	profile := NewIDDevnet(IDDevnetOptions{Relays: []string{server.URL + "/api"}, ChainID: "17668", GenesisHash: tnGenesis})
	chain, err := s.LoadIDChain(ctx, profile, testnetNetwork(t))
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Release(context.Background())
	transport, err := s.NewTransport(ctx, profile, TransportOptions{MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	relay, err := chain.ConnectRelay(ctx, transport)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Release(context.Background())

	// Listed code 2006 carries the stable message "lock_not_found".
	_, err = relay.Lock(ctx, transport, lockID)
	var sdkErr *Error
	if !asError(err, &sdkErr) || sdkErr.Code != "Node" {
		t.Fatalf("missing lock: got %v, want *Error Node", err)
	}
	details, ok := sdkErr.NodeDetails()
	if !ok || details.Status != http.StatusNotFound || details.Code != NodeErrorCodeLockNotFound ||
		details.Message == nil || *details.Message != NodeErrorLockNotFound || details.Retriable {
		t.Fatalf("lock_not_found details: ok=%v %+v (raw=%s)", ok, details, sdkErr.Details)
	}
	if details.Refusal != nil || details.Field != nil || details.CurrentRound != nil || details.ServedBy != nil {
		t.Fatalf("unexpected optional node error fields: %+v", details)
	}

	// An unlisted error code omits message (recognisable as nil).
	mu.Lock()
	lockStatus = http.StatusNotFound
	lockBody = `{"code":2999,"message":"future_missing","retriable":false}`
	mu.Unlock()
	_, err = relay.Lock(ctx, transport, lockID)
	if !asError(err, &sdkErr) || sdkErr.Code != "Node" {
		t.Fatalf("unlisted code: got %v, want *Error Node", err)
	}
	details, ok = sdkErr.NodeDetails()
	if !ok || details.Code != 2999 || details.Message != nil {
		t.Fatalf("unlisted code details: ok=%v %+v", ok, details)
	}

	// Code 2006 with a mismatched HTTP status (400 instead of 404) is refused as BadResponse.
	mu.Lock()
	lockStatus = http.StatusBadRequest
	lockBody = `{"code":2006,"message":"lock_not_found","retriable":false}`
	mu.Unlock()
	if _, err = relay.Lock(ctx, transport, lockID); errorCode(err) != "BadResponse" {
		t.Fatalf("mismatched HTTP status for lock_not_found: got %v, want BadResponse", err)
	}
}

func TestValidatorAndListAnswersKeepExtendedFields(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	valAddr := e.account("validator alpha").Address
	otherAddr := e.account("validator beta").Address
	thirdAddr := e.account("validator gamma").Address
	consKey := strings.Repeat("54", 32)
	nodeKey := strings.Repeat("8e", 32)

	validatorRecord := func(name, addr, status string, rank any, seated bool, withinCutoff any, release any, voteOffline any, resignation any) map[string]any {
		ranking := map[string]any{
			"round":       2,
			"seated":      seated,
			"vote_weight": "250000000000000000000",
			"voters":      2,
		}
		if rank != nil {
			ranking["rank"] = rank
		}
		if withinCutoff != nil {
			ranking["within_cutoff"] = withinCutoff
		}
		attestation := map[string]any{
			"round":            2,
			"software_version": "0.1.0",
		}
		if release != nil {
			attestation["release"] = release
		}
		rec := map[string]any{
			"name":                name,
			"address":             addr,
			"status":              status,
			"registration_height": 1,
			"keys": map[string]any{
				"consensus": map[string]any{"key_id": consKey, "since_height": 1},
				"node":      map[string]any{"key_id": nodeKey, "since_height": 1},
			},
			"ranking":     ranking,
			"attestation": attestation,
		}
		if resignation != nil {
			rec["resignation"] = resignation
		}
		if voteOffline != nil {
			rec["vote_offline"] = voteOffline
		}
		return rec
	}

	// Current node answer with all extended fields (including earliest_revoke_height integer).
	resignWithHeight := map[string]any{
		"reason":                 "inactivity",
		"height":                 120,
		"last_inactive_round":    10,
		"earliest_revoke_height": 221,
	}
	e.relay.set("/validator", tnAnswer(map[string]any{
		"validator": validatorRecord("alphaval", valAddr, ValidatorStatusResignedTemporary, nil, false, false, "v0.2.0-testnet.1", true, resignWithHeight),
	}))
	raw, err := e.idRelay.Read(ctx, e.transport, "validator", map[string]any{"name": "alphaval"})
	if err != nil {
		t.Fatalf("validator read: %v", err)
	}
	var ans IDValidatorAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatalf("unmarshal validator: %v", err)
	}
	v := ans.Validator
	if v.Resignation == nil || v.Resignation.Reason != "inactivity" || v.Resignation.Height != 120 ||
		v.Resignation.LastInactiveRound != 10 || v.Resignation.EarliestRevokeHeight == nil || *v.Resignation.EarliestRevokeHeight != 221 {
		t.Fatalf("resignation: %+v", v.Resignation)
	}
	if v.VoteOffline == nil || !*v.VoteOffline {
		t.Fatalf("vote_offline: %v", v.VoteOffline)
	}
	if v.Attestation == nil || v.Attestation.Release == nil || *v.Attestation.Release != "v0.2.0-testnet.1" {
		t.Fatalf("attestation: %+v", v.Attestation)
	}
	if v.Ranking.WithinCutoff == nil || *v.Ranking.WithinCutoff != false || v.Ranking.Rank != nil {
		t.Fatalf("ranking: %+v", v.Ranking)
	}

	// Automatic resignation with earliest_revoke_height: null and explicit vote_offline: false.
	resignNull := map[string]any{
		"reason":                 "inactivity",
		"height":                 120,
		"last_inactive_round":    10,
		"earliest_revoke_height": nil,
	}
	e.relay.set("/validator", tnAnswer(map[string]any{
		"validator": validatorRecord("alphaval", valAddr, ValidatorStatusResignedTemporary, nil, false, false, "v0.2.0-testnet.1", false, resignNull),
	}))
	raw, err = e.idRelay.Read(ctx, e.transport, "validator", map[string]any{"name": "alphaval"})
	if err != nil {
		t.Fatalf("validator read (null revoke height): %v", err)
	}
	ans = IDValidatorAnswer{}
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Validator.Resignation == nil || ans.Validator.Resignation.EarliestRevokeHeight != nil {
		t.Fatalf("expected non-nil resignation with nil earliest_revoke_height: %+v", ans.Validator.Resignation)
	}
	if ans.Validator.VoteOffline == nil || *ans.Validator.VoteOffline {
		t.Fatalf("expected non-nil vote_offline=false: %v", ans.Validator.VoteOffline)
	}

	// Older node omitting resignation, vote_offline, attestation.release and ranking.within_cutoff:
	// every omitted field is nil and recognisable as missing.
	e.relay.set("/validator", tnAnswer(map[string]any{
		"validator": validatorRecord("alphaval", valAddr, ValidatorStatusActive, 1, true, nil, nil, nil, nil),
	}))
	raw, err = e.idRelay.Read(ctx, e.transport, "validator", map[string]any{"name": "alphaval"})
	if err != nil {
		t.Fatalf("older validator read: %v", err)
	}
	ans = IDValidatorAnswer{}
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Validator.Resignation != nil || ans.Validator.VoteOffline != nil ||
		ans.Validator.Attestation == nil || ans.Validator.Attestation.Release != nil ||
		ans.Validator.Ranking.WithinCutoff != nil || ans.Validator.Ranking.Rank == nil || *ans.Validator.Ranking.Rank != 1 {
		t.Fatalf("older validator answer must keep missing fields nil: %+v", ans.Validator)
	}

	// /validator/list keeps extended fields and accepts unranked active sorted with resigned by name.
	e.relay.set("/validator/list", tnAnswer(map[string]any{
		"validators": []any{
			validatorRecord("alphaval", valAddr, ValidatorStatusActive, 1, true, true, "v0.2.0-testnet.1", false, nil),
			validatorRecord("betaval", otherAddr, ValidatorStatusResignedTemporary, nil, false, false, nil, true, resignWithHeight),
			validatorRecord("gammaval", thirdAddr, ValidatorStatusActive, nil, false, false, "v0.2.0-testnet.1", nil, nil),
		},
		"total_count": 3,
	}))
	raw, err = e.idRelay.Read(ctx, e.transport, "validatorList", nil)
	if err != nil {
		t.Fatalf("validatorList read: %v", err)
	}
	var page IDValidatorPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Validators) != 3 || page.TotalCount != 3 {
		t.Fatalf("validatorList page: %+v", page)
	}
	if page.Validators[0].Ranking.WithinCutoff == nil || !*page.Validators[0].Ranking.WithinCutoff ||
		page.Validators[1].Resignation == nil || page.Validators[1].VoteOffline == nil || !*page.Validators[1].VoteOffline ||
		page.Validators[2].VoteOffline != nil {
		t.Fatalf("validatorList extended fields: %+v", page.Validators)
	}
}

func TestRoundValidatorsAnswerKeepsBySlotFields(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	valAddr := e.account("round seat validator").Address
	consKey := strings.Repeat("3c", 32)

	// By-slot network answer with consensus_key_id, vote_weight and ranking_rank.
	e.relay.set("/round/validators", tnAnswer(map[string]any{
		"round":        2,
		"first_height": 2,
		"seats":        53,
		"validators": []any{map[string]any{
			"rank":             1,
			"name":             "exampleval",
			"address":          valAddr,
			"forging_position": 0,
			"blocks_produced":  1,
			"consensus_key_id": consKey,
			"vote_weight":      "250000000000000000000",
			"ranking_rank":     4,
		}},
	}))
	raw, err := e.idRelay.Read(ctx, e.transport, "roundValidators", nil)
	if err != nil {
		t.Fatalf("roundValidators by-slot: %v", err)
	}
	var ans IDRoundAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	if len(ans.Validators) != 1 {
		t.Fatalf("round seats: %+v", ans)
	}
	seat := ans.Validators[0]
	if seat.ConsensusKeyID == nil || *seat.ConsensusKeyID != consKey ||
		seat.VoteWeight == nil || *seat.VoteWeight != "250000000000000000000" ||
		seat.RankingRank == nil || *seat.RankingRank != 4 || seat.Rank != 1 {
		t.Fatalf("by-slot seat: %+v", seat)
	}

	// Older / by-height answer omitting consensus_key_id, vote_weight and ranking_rank.
	e.relay.set("/round/validators", tnAnswer(map[string]any{
		"round":        2,
		"first_height": 2,
		"seats":        53,
		"validators": []any{map[string]any{
			"rank":             1,
			"name":             "exampleval",
			"address":          valAddr,
			"forging_position": 0,
			"blocks_produced":  1,
		}},
	}))
	raw, err = e.idRelay.Read(ctx, e.transport, "roundValidators", nil)
	if err != nil {
		t.Fatalf("roundValidators by-height: %v", err)
	}
	ans = IDRoundAnswer{}
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	seat = ans.Validators[0]
	if seat.ConsensusKeyID != nil || seat.VoteWeight != nil || seat.RankingRank != nil {
		t.Fatalf("by-height seat must leave optional fields nil: %+v", seat)
	}
}

func TestValidatorRoundsSnapshotAndIndexerStatusAnswers(t *testing.T) {
	const (
		valAddr = "tice17x0z0jclrp5znws7xhsf032pxxqg00r8dgqamx6jnex38kgd4p3q4tq3v5"
		consKey = "3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f3c1f"
	)

	// /validator/rounds: one by-slot entry with all extended fields and one older/by-height entry omitting them.
	roundsJSON := []byte(`{
		"block_identifier": {"index": 2, "hash": "` + finTip + `"},
		"timestamp": 1767225608000,
		"rounds": [
			{
				"round": 3,
				"snapshot_block_identifier": {"index": 2, "hash": "` + finTip + `"},
				"snapshot_time_ms": 1767225608000,
				"snapshot_time_seconds": 8,
				"rank": 4,
				"within_cutoff": true,
				"seated": true,
				"vote_weight": "250000000000000000000",
				"voters": 2,
				"ranking_rank": 4,
				"consensus_key_id": "` + consKey + `"
			},
			{
				"round": 2,
				"snapshot_block_identifier": {"index": 1, "hash": "` + finGenesis + `"},
				"snapshot_time_ms": 1767225600000,
				"snapshot_time_seconds": 0,
				"rank": 1,
				"seated": true,
				"vote_weight": "0",
				"voters": 0
			}
		],
		"total_count": 2
	}`)
	var rounds IDValidatorRounds
	if err := json.Unmarshal(roundsJSON, &rounds); err != nil {
		t.Fatalf("unmarshal validator rounds: %v", err)
	}
	if len(rounds.Rounds) != 2 {
		t.Fatalf("rounds: %+v", rounds)
	}
	r0, r1 := rounds.Rounds[0], rounds.Rounds[1]
	if r0.WithinCutoff == nil || !*r0.WithinCutoff ||
		r0.RankingRank == nil || *r0.RankingRank != 4 ||
		r0.ConsensusKeyID == nil || *r0.ConsensusKeyID != consKey {
		t.Fatalf("by-slot round entry: %+v", r0)
	}
	if r1.WithinCutoff != nil || r1.RankingRank != nil || r1.ConsensusKeyID != nil {
		t.Fatalf("older round entry must keep omitted fields nil: %+v", r1)
	}

	// /validator/snapshot: one resigned validator with resignation and one older/active entry without it.
	snapshotJSON := []byte(`{
		"block_identifier": {"index": 238126, "hash": "` + finTip + `"},
		"timestamp": 1769130600000,
		"window_days": 30,
		"seats": 53,
		"block_time_seconds": 8,
		"source": "indexer",
		"validators": [
			{
				"name": "alphaval",
				"address": "` + valAddr + `",
				"status": "resigned_temporary",
				"resignation": {
					"reason": "inactivity",
					"height": 238100,
					"last_inactive_round": 4490,
					"earliest_revoke_height": 238201
				},
				"registration_height": 1,
				"seated": false,
				"seated_seconds": 0,
				"vote_weight": "0",
				"voters": 0,
				"production": {"forged": 0, "assigned": 0},
				"self_funded_bp": 0
			},
			{
				"name": "exampleval",
				"address": "` + valAddr + `",
				"status": "active",
				"registration_height": 1,
				"rank": 1,
				"seated": true,
				"seated_seconds": 1905000,
				"vote_weight": "2000000000000000000000",
				"voters": 3,
				"production": {"forged": 6000, "assigned": 6003},
				"declarations": {"operator": "Example Operator", "host": "Example Hosting", "country": "DE", "complete": true},
				"payouts": {"intervals": 1, "expected": "1064000000000000000", "credited": "339400000000000000", "weight_days": "2000000000000000000000", "per_weight_ppb": 169700},
				"self_funded_bp": 0
			}
		],
		"total_count": 2
	}`)
	var snap IDValidatorSnapshotAnswer
	if err := json.Unmarshal(snapshotJSON, &snap); err != nil {
		t.Fatalf("unmarshal validator snapshot: %v", err)
	}
	if len(snap.Validators) != 2 {
		t.Fatalf("snapshot validators: %+v", snap)
	}
	s0, s1 := snap.Validators[0], snap.Validators[1]
	if s0.Resignation == nil || s0.Resignation.Reason != "inactivity" || s0.Resignation.Height != 238100 ||
		s0.Resignation.LastInactiveRound != 4490 || s0.Resignation.EarliestRevokeHeight == nil || *s0.Resignation.EarliestRevokeHeight != 238201 {
		t.Fatalf("snapshot resignation: %+v", s0.Resignation)
	}
	if s1.Resignation != nil || s1.Rank == nil || *s1.Rank != 1 {
		t.Fatalf("active snapshot entry must keep resignation nil: %+v", s1)
	}

	// /indexer/status: with release and without release.
	withRelease := []byte(`{
		"chain_id": 27668,
		"genesis_hash": "` + finGenesis + `",
		"ceremony_id": "73d16725844d5b7a7233fa854731dacfffe49b0dfee39812dd0cf33f2c8258a1",
		"indexed_block_identifier": {"index": 2, "hash": "` + finTip + `"},
		"indexed_timestamp": 1767225608000,
		"state": "following",
		"relay": {"tip_index": 2, "synced": true},
		"events": {"oldest_id": 1, "newest_id": 3},
		"software_version": "0.1.0",
		"release": "v0.2.0-testnet.1"
	}`)
	var idxStatus IDIndexerStatus
	if err := json.Unmarshal(withRelease, &idxStatus); err != nil {
		t.Fatalf("unmarshal indexer status with release: %v", err)
	}
	if idxStatus.Release == nil || *idxStatus.Release != "v0.2.0-testnet.1" {
		t.Fatalf("indexer release: %v", idxStatus.Release)
	}

	withoutRelease := []byte(`{
		"chain_id": 27668,
		"genesis_hash": "` + finGenesis + `",
		"ceremony_id": "73d16725844d5b7a7233fa854731dacfffe49b0dfee39812dd0cf33f2c8258a1",
		"indexed_block_identifier": {"index": 2, "hash": "` + finTip + `"},
		"indexed_timestamp": 1767225608000,
		"state": "following",
		"software_version": "0.1.0"
	}`)
	idxStatus = IDIndexerStatus{}
	if err := json.Unmarshal(withoutRelease, &idxStatus); err != nil {
		t.Fatalf("unmarshal indexer status without release: %v", err)
	}
	if idxStatus.Release != nil || idxStatus.Relay != nil || idxStatus.Events != nil || idxStatus.Sealing != nil {
		t.Fatalf("older indexer status must keep omitted fields nil: %+v", idxStatus)
	}
}

func TestNodeTransactionAssetTotals(t *testing.T) {
	ctx := t.Context()

	// 1. Older / pre-activation answer omitting asset_totals: nil (recognisable as missing).
	older, err := ParseNodeTransaction(finFixture(t, "block-transaction.answer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if older.Metadata.AssetTotals != nil {
		t.Fatalf("older transaction must have nil AssetTotals, got %+v", older.Metadata.AssetTotals)
	}

	// 2. Real live devnet answer carrying "asset_totals": [] (present but empty, non-nil slice).
	rawLive, err := os.ReadFile("testdata/v2/live-devnet-validator-history.answer.json")
	if err != nil {
		t.Fatal(err)
	}
	var livePage struct {
		Transactions []struct {
			Transaction json.RawMessage `json:"transaction"`
		} `json:"transactions"`
	}
	if err := json.Unmarshal(rawLive, &livePage); err != nil {
		t.Fatal(err)
	}
	checkedEmpty := false
	for _, entry := range livePage.Transactions {
		tx, err := ParseNodeTransaction(entry.Transaction)
		if err != nil {
			t.Fatal(err)
		}
		if !tx.IsBlockLevel() {
			if tx.Metadata.AssetTotals == nil || len(tx.Metadata.AssetTotals) != 0 {
				t.Fatalf("live devnet tx with asset_totals:[]: got nil=%v len=%d", tx.Metadata.AssetTotals == nil, len(tx.Metadata.AssetTotals))
			}
			checkedEmpty = true
			break
		}
	}
	if !checkedEmpty {
		t.Fatal("live devnet fixture had no account transaction")
	}

	// 3. Current node /block/transaction answer with non-empty asset_totals decoded through the core.
	var withTotals map[string]any
	if err := json.Unmarshal(finFixture(t, "block-transaction.answer.json"), &withTotals); err != nil {
		t.Fatal(err)
	}
	assetID := strings.Repeat("11", 31) + "aa"
	txMeta := withTotals["transaction"].(map[string]any)["metadata"].(map[string]any)
	txMeta["asset_totals"] = []any{map[string]any{
		"currency": map[string]any{
			"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": assetID},
		},
		"issued":  "1000000",
		"burned":  "0",
		"exited":  "0",
		"outflow": "0",
		"inflow":  "1000000",
	}}
	withTotalsBody, err := json.Marshal(withTotals)
	if err != nil {
		t.Fatal(err)
	}

	relay, transport, _ := connectHistory(t,
		historyExchange{"one.example", "/block/transaction", false, 200, withTotalsBody},
	)
	decoded, err := relay.Read(ctx, transport, "blockTransaction", map[string]any{
		"block":       map[string]any{"index": 1, "hash": finGenesis},
		"transaction": finGenTx,
	})
	if err != nil {
		t.Fatalf("blockTransaction with asset_totals: %v", err)
	}
	parsed, err := ParseNodeTransaction(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Metadata.AssetTotals) != 1 {
		t.Fatalf("asset_totals: %+v", parsed.Metadata.AssetTotals)
	}
	got := parsed.Metadata.AssetTotals[0]
	if got.Currency.Symbol != "GOLD" || got.Currency.Decimals != 6 || got.Currency.Metadata.AssetID != assetID ||
		got.Issued != "1000000" || got.Burned != "0" || got.Exited != "0" || got.Outflow != "0" || got.Inflow != "1000000" {
		t.Fatalf("asset total entry: %+v", got)
	}
}
