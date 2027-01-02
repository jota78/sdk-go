package iceroot

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func nodeOp(kind, address, value, asset, lockID string) IDNodeOperation {
	op := IDNodeOperation{Type: kind, Status: "SUCCESS", Metadata: map[string]any{"lock_id": lockID}}
	op.Account.Address = address
	op.Amount = &struct {
		Value    string     `json:"value"`
		Currency IDCurrency `json:"currency"`
	}{Value: value}
	op.Amount.Currency.Symbol = "GLD"
	op.Amount.Currency.Metadata.AssetID = asset
	return op
}

// The claims and the refund of a lock carry the lock's id and nothing else: the amount, the asset
// and the account paid come from the node's operations.
func TestHistoryRowsOfLockClaimsHaveAmounts(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	asset := strings.Repeat("a1", 32)
	sign := func(a *IDAccount) IDSigner { return IDSigner{Account: a} }

	node := func(draft *IDDraft, signer *IDAccount, operations ...IDNodeOperation) IDNodeTransaction {
		t.Helper()
		signed, err := draft.Sign(ctx, sign(signer))
		if err != nil {
			t.Fatal(err)
		}
		var n IDNodeTransaction
		n.TransactionIdentifier.Hash = signed.ID
		n.Metadata.Raw = hex.EncodeToString(signed.Bytes)
		n.Operations = append([]IDNodeOperation{nodeOp("FEE", signer.Address, "-31250000000000", "", "")}, operations...)
		return n
	}

	entries := []IDTimeLockEntry{{Address: bob.Address, Amount: "5000000", UnlockSlot: 100}, {Address: bob.Address, Amount: "1000000", UnlockSlot: 120}}
	lock := e.mustDraft(e.chain.DraftTimeLockTransfer(ctx, alice.Address, 5, asset, entries, e.opts()))
	defer lock.Release(ctx)

	// TIME_LOCK_CLAIM of both locks: each line gets the amount of its own lock, whatever the node's order.
	claim := e.mustDraft(e.chain.DraftTimeLockClaim(ctx, bob.Address, 5, asset, lock.EscrowIDs, e.opts()))
	defer claim.Release(ctx)
	row, err := e.chain.NodeActivity(ctx, node(claim, bob,
		nodeOp("TIME_LOCK_CLAIM", bob.Address, "1000000", asset, lock.EscrowIDs[1]),
		nodeOp("TIME_LOCK_CLAIM", bob.Address, "5000000", asset, lock.EscrowIDs[0])), e.idRelay.Configuration, bob.Address)
	if err != nil || row.Label != "claim time locks" || len(row.Lines) != 2 {
		t.Fatalf("%+v %v", row, err)
	}
	for i, want := range []string{"5000000", "1000000"} {
		line := row.Lines[i]
		if line.Role != "lock" || line.Note != lock.EscrowIDs[i] || line.Amount != want || line.Asset != asset || line.Address != bob.Address {
			t.Fatalf("line %d: %+v", i, line)
		}
	}

	// A row made without the node's operations is what Activity gives: the lock ids, no amounts.
	bare, err := e.chain.DecodeNodeTransaction(ctx, node(claim, bob), e.idRelay.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := bare.Activity()
	if len(plain.Lines) != 2 || plain.Lines[0].Amount != "" {
		t.Fatalf("%+v", plain)
	}
	merged := plain.WithNodeOperations(nil)
	if len(merged.Lines) != 2 || merged.Lines[0].Amount != "" {
		t.Fatalf("no credits listed: %+v", merged)
	}
	if again := plain.WithNodeOperations([]IDNodeOperation{nodeOp("TIME_LOCK_CLAIM", bob.Address, "9", asset, lock.EscrowIDs[0])}); plain.Lines[0].Amount != "" || again.Lines[0].Amount != "9" {
		t.Fatalf("the receiver was changed: %+v / %+v", plain, again)
	}

	// HTLC_LOCK, HTLC_CLAIM and HTLC_REFUND, with the credit of a ROOT lock too (no asset id on the currency).
	secret, _ := e.s.NewHTLCSecret(ctx)
	hashLock, _ := e.s.HTLCHashLock(ctx, secret)
	htlc := e.mustDraft(e.chain.DraftHTLCLock(ctx, alice.Address, 6, asset, bob.Address, "2000000", hashLock, 1000, e.opts()))
	defer htlc.Release(ctx)
	hclaim := e.mustDraft(e.chain.DraftHTLCClaim(ctx, bob.Address, 6, asset, htlc.ID, secret, e.opts()))
	defer hclaim.Release(ctx)
	row, err = e.chain.NodeActivity(ctx, node(hclaim, bob, nodeOp("HTLC_CLAIM", bob.Address, "+2000000", asset, htlc.ID)), e.idRelay.Configuration, "")
	if err != nil || row.Label != "claim hash lock" || !hasLine(row, "lock", bob.Address, asset, "2000000") || row.Lines[0].Note != htlc.ID {
		t.Fatalf("%+v %v", row, err)
	}
	refund := e.mustDraft(e.chain.DraftHTLCRefund(ctx, alice.Address, 7, asset, htlc.ID, e.opts()))
	defer refund.Release(ctx)
	row, err = e.chain.NodeActivity(ctx, node(refund, alice, nodeOp("HTLC_REFUND", alice.Address, "2000000", asset, htlc.ID)), e.idRelay.Configuration, alice.Address)
	if err != nil || row.Label != "refund hash lock" || !hasLine(row, "lock", alice.Address, asset, "2000000") {
		t.Fatalf("%+v %v", row, err)
	}
	rootClaim := e.mustDraft(e.chain.DraftHTLCClaim(ctx, bob.Address, 6, tnRoot, htlc.ID, secret, e.opts()))
	defer rootClaim.Release(ctx)
	// With the signed bytes too, the credit is the node's word only: one that cannot exist is refused.
	for _, value := range []string{"340282366920938463463374607431768211456", "1.5", "++1", "abc", ""} {
		if _, err := e.chain.NodeActivity(ctx, node(hclaim, bob, nodeOp("HTLC_CLAIM", bob.Address, value, asset, htlc.ID)), e.idRelay.Configuration, ""); errorCode(err) != "BadResponse" {
			t.Errorf("the credit %q gave %v, want BadResponse", value, err)
		}
	}
	row, err = e.chain.NodeActivity(ctx, node(rootClaim, bob, nodeOp("HTLC_CLAIM", bob.Address, "5", "", htlc.ID)), e.idRelay.Configuration, "")
	if err != nil || !hasLine(row, "lock", bob.Address, tnRoot, "5") {
		t.Fatalf("a ROOT credit: %+v %v", row, err)
	}
	// The debit of the fee is never taken for a payout, and an answer without includeRaw says so.
	if row.Lines[0].Amount == "-31250000000000" || len(row.Lines) != 1 {
		t.Fatalf("%+v", row)
	}
	noRaw := node(rootClaim, bob)
	noRaw.Metadata.Raw = ""
	if _, err = e.chain.NodeActivity(ctx, noRaw, e.idRelay.Configuration, ""); errorCode(err) != "InvalidArgument" {
		t.Fatalf("no raw: %v", err)
	}
	// A kind that is not a claim is returned as it is.
	transfer := e.mustDraft(e.chain.DraftTransfer(ctx, bob.Address, 9, []IDRecipient{{Address: alice.Address, Amount: "3"}}, e.opts()))
	defer transfer.Release(ctx)
	row, err = e.chain.NodeActivity(ctx, node(transfer, bob, nodeOp("TRANSFER", alice.Address, "3", "", "")), e.idRelay.Configuration, "")
	if err != nil || len(row.Lines) != 1 || !hasLine(row, "recipient", alice.Address, tnRoot, "3") {
		t.Fatalf("%+v %v", row, err)
	}
}

// A swap is one transaction, the taker's: each side reads it from its own side.
func TestSwapRowReadsFromBothSides(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	maker, taker, other := e.account("maker"), e.account("taker"), e.account("other")
	asset := strings.Repeat("b2", 32)
	offer, err := e.chain.DraftOffer(ctx, IDOfferTerms{Maker: maker.Address, Give: IDOfferSide{Asset: asset, Amount: "500"}, Want: IDOfferSide{Asset: "ROOT", Amount: "9000"}, ExpiryHeight: 5000, MakerNonce: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer offer.Release(ctx)
	signedOffer, err := offer.Sign(ctx, false, IDSigner{Account: maker})
	if err != nil {
		t.Fatal(err)
	}
	defer signedOffer.Release(ctx)
	swap := e.mustDraft(e.chain.DraftSwap(ctx, taker.Address, 3, signedOffer, e.opts()))
	defer swap.Release(ctx)
	signed, err := swap.Sign(ctx, IDSigner{Account: taker})
	if err != nil {
		t.Fatal(err)
	}
	read, err := e.chain.DecodeTransaction(ctx, signed.Bytes, e.idRelay.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	for _, viewer := range []string{"", taker.Address, other.Address} {
		row, _ := read.ActivityFor(viewer)
		if !hasLine(row, "received", maker.Address, asset, "500") || !hasLine(row, "paid", maker.Address, tnRoot, "9000") || row.Label != "swap" {
			t.Fatalf("viewer %q: %+v", viewer, row)
		}
	}
	row, err := read.ActivityFor(maker.Address)
	if err != nil || row.Label != "swap (offer taken)" || len(row.Lines) != 2 ||
		!hasLine(row, "gave", taker.Address, asset, "500") || !hasLine(row, "got", taker.Address, tnRoot, "9000") {
		t.Fatalf("the maker's row: %+v %v", row, err)
	}
	// An address in upper case, as a QR code holds it, is the same account.
	for _, viewer := range []string{maker.Address, taker.Address} {
		lower, lowerErr := read.ActivityFor(viewer)
		upper, upperErr := read.ActivityFor(strings.ToUpper(viewer))
		if lowerErr != nil || upperErr != nil || !reflect.DeepEqual(lower, upper) {
			t.Errorf("the row of %s in upper case: %+v %v, want %+v %v", viewer, upper, upperErr, lower, lowerErr)
		}
	}
	if plain, _ := read.Activity(); !hasLine(plain, "received", maker.Address, asset, "500") {
		t.Fatalf("Activity is the sender's row: %+v", plain)
	}
	// Without a viewer the row is the sender's, also when the offer names no maker.
	unnamed := read
	unnamed.Operation = json.RawMessage(strings.Replace(string(read.Operation), maker.Address, "", 1))
	if row, err := unnamed.ActivityFor(""); err != nil || row.Label != "swap" ||
		!hasLine(row, "received", "", asset, "500") || !hasLine(row, "paid", "", tnRoot, "9000") {
		t.Fatalf("no viewer and no maker: %+v %v", row, err)
	}
}

func TestNegotiatedActivityMatchesSignedTransactions(t *testing.T) {
	ctx := t.Context()
	chain := idChain(t, testSDK(t), "iceroot-devnet", idGenesis)
	check := func(view, signed IDNodeTransaction) {
		t.Helper()
		want, err := chain.NodeActivity(ctx, signed, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := chain.NodeActivity(ctx, view, nil, "")
		if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(view.Operations, signed.Operations) {
			t.Fatalf("position %v: %+v, want %+v (%v)", view.Metadata.Position, got, want, err)
		}
	}
	check(historyTransaction(t, "sealed"), historyTransaction(t, "full-negotiated"))
	_, full := historyBlock(t, "mixed-full")
	_, mixed := historyBlock(t, "mixed")
	if len(mixed) != 4 || len(full) != len(mixed) {
		t.Fatal("incomplete mixed block")
	}
	for i, view := range mixed {
		if (view.Metadata.WitnessStatus == "full") != (i == 2) ||
			(view.Metadata.Size == nil) != (i == 1 || i == 3) || view.Metadata.Finalized == nil || !*view.Metadata.Finalized {
			t.Fatalf("status, size or finality at position %d", i)
		}
		check(view, full[i])
	}
	for _, name := range []string{"search.mixed", "search.full-negotiated"} {
		page := historyPage(t, name)
		if len(page) != len(full) {
			t.Fatalf("%s: got %d transactions", name, len(page))
		}
		for i, entry := range page {
			check(entry, full[len(full)-1-i])
		}
	}
	broken := mixed[0]
	broken.Metadata.Body = nil
	if _, err := chain.NodeActivity(ctx, broken, nil, ""); errorCode(err) != "BadResponse" {
		t.Fatalf("missing body: %v", err)
	}
}

func historyPage(t testing.TB, name string) []IDNodeTransaction {
	t.Helper()
	var page struct {
		Transactions []struct {
			Transaction IDNodeTransaction `json:"transaction"`
		} `json:"transactions"`
	}
	if err := json.Unmarshal(historyFixture(t, name), &page); err != nil {
		t.Fatal(err)
	}
	rows := make([]IDNodeTransaction, len(page.Transactions))
	for i, entry := range page.Transactions {
		rows[i] = entry.Transaction
	}
	return rows
}

func TestHistoryRejectsMalformedViewFields(t *testing.T) {
	chain := idChain(t, testSDK(t), "iceroot-devnet", idGenesis)
	row := historyTransaction(t, "sealed")
	for _, change := range []func(*IDNodeTransaction){
		func(tx *IDNodeTransaction) { tx.Metadata.Unsigned = "x" },
		func(tx *IDNodeTransaction) { tx.Metadata.WitnessDigest = strings.Repeat("z", 64) },
		func(tx *IDNodeTransaction) {
			tx.Metadata.Body = bytes.Replace(tx.Metadata.Body, []byte("asset_id"), []byte("missing"), 1)
		},
		func(tx *IDNodeTransaction) {
			tx.Metadata.Body = bytes.Replace(tx.Metadata.Body, []byte(`"1000"`), []byte(`"340282366920938463463374607431768211456"`), 1)
		},
	} {
		bad := row
		change(&bad)
		if _, err := chain.NodeActivity(t.Context(), bad, nil, ""); errorCode(err) != "BadResponse" {
			t.Fatalf("malformed history: %v", err)
		}
	}
}

// Every amount of a view is bounded, not only those of a list of recipients: the text is a node's.
func TestViewAmountsThatCannotExistAreRefused(t *testing.T) {
	ctx := t.Context()
	chain := idChain(t, testSDK(t), "iceroot-devnet", idGenesis)
	sealed := historyTransaction(t, "sealed")
	account, id := sealed.Metadata.Sender, strings.Repeat("a1", 32)
	read := func(kind string, body map[string]any, edit func(row *IDNodeTransaction)) error {
		t.Helper()
		row := sealed
		row.Metadata.TypeName = kind
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		row.Metadata.Body = raw
		if edit != nil {
			edit(&row)
		}
		_, err = chain.NodeActivity(ctx, row, nil, "")
		return err
	}
	swap := func(give, want any) map[string]any {
		return map[string]any{"offer_id": id, "maker": account, "give_asset": id, "give_amount": give, "want_asset": rootAsset, "want_amount": want, "expiry_height": 9}
	}
	places := map[string]func(amount any) error{
		"burn": func(amount any) error { return read("BURN", map[string]any{"asset_id": id, "amount": amount}, nil) },
		"exit": func(amount any) error {
			return read("ASSET_EXIT", map[string]any{"asset_id": id, "amount": amount}, nil)
		},
		"hash lock": func(amount any) error {
			return read("HTLC_LOCK", map[string]any{"asset_id": id, "recipient": account, "amount": amount, "hash_lock": id, "expiry_height": 9}, nil)
		},
		"swap, given":  func(amount any) error { return read("SWAP", swap(amount, "1"), nil) },
		"swap, wanted": func(amount any) error { return read("SWAP", swap("1", amount), nil) },
		"fee": func(amount any) error {
			text, _ := amount.(string)
			return read("BURN", map[string]any{"asset_id": id, "amount": "1"}, func(row *IDNodeTransaction) { row.Metadata.Fee = text })
		},
		"credit of a lock": func(amount any) error {
			text, _ := amount.(string)
			return read("HTLC_CLAIM", map[string]any{"asset_id": id, "lock_id": id}, func(row *IDNodeTransaction) {
				row.Operations = []IDNodeOperation{nodeOp("HTLC_CLAIM", account, text, id, id)}
			})
		},
	}
	largest := "340282366920938463463374607431768211455"
	for place, take := range places {
		for _, amount := range []any{"0", "1", largest} {
			if err := take(amount); err != nil {
				t.Errorf("%s: %v was refused: %v", place, amount, err)
			}
		}
		for _, amount := range []any{"340282366920938463463374607431768211456", strings.Repeat("9", 60), "01", "1.5", "1e3", "abc", "--1", "", nil} {
			if err := take(amount); errorCode(err) != "BadResponse" {
				t.Errorf("%s: %v gave %v, want BadResponse", place, amount, err)
			}
		}
	}
	// A debit has a sign in the list of operations and nowhere else.
	for _, value := range []string{"-1", "-" + largest, "+1"} {
		if err := places["credit of a lock"](value); err != nil {
			t.Errorf("the operation %s was refused: %v", value, err)
		}
	}
	for _, place := range []string{"burn", "exit", "hash lock", "swap, given", "swap, wanted", "fee"} {
		if err := places[place]("-1"); errorCode(err) != "BadResponse" {
			t.Errorf("%s: -1 gave %v, want BadResponse", place, err)
		}
	}
}
