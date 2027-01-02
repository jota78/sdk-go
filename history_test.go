package iceroot

import (
	"encoding/hex"
	"encoding/json"
	"testing"
)

// A history row from the node's own answer: the answer is parsed, its raw bytes decoded with the
// chain's decoder, and the row says what happened, whichever the kind.
func TestHistoryRowFromTheNodesAnswer(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	draft := e.mustDraft(e.chain.DraftTransfer(ctx, alice.Address, 3, []IDRecipient{{Address: bob.Address, Amount: "123"}}, e.withMemo("hello")))
	signed, err := draft.Sign(ctx, IDSigner{Account: alice})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := json.Marshal(map[string]any{"transaction": map[string]any{
		"transaction_identifier": map[string]any{"hash": signed.ID},
		"operations":             []any{},
		"metadata": map[string]any{
			"kind": "transaction", "position": 0, "type_name": "TRANSFER", "nonce": "3", "sender": alice.Address,
			"fee": draft.Preview.Fee, "memo": "hello", "raw": hex.EncodeToString(signed.Bytes),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	node, err := ParseNodeTransaction(answer)
	if err != nil || node.TransactionIdentifier.Hash != signed.ID || node.Metadata.TypeName != "TRANSFER" {
		t.Fatalf("%+v %v", node, err)
	}
	read, err := e.chain.DecodeNodeTransaction(ctx, node, e.idRelay.Configuration)
	if err != nil || read.ID != signed.ID || read.Memo != "hello" {
		t.Fatalf("%+v %v", read, err)
	}
	activity, err := read.Activity()
	if err != nil || !hasLine(activity, "recipient", bob.Address, tnRoot, "123") {
		t.Fatalf("%+v %v", activity, err)
	}
	// An answer asked without includeRaw cannot be decoded, and says so.
	node.Metadata.Raw = ""
	if _, err = e.chain.DecodeNodeTransaction(ctx, node, nil); errorCode(err) != "InvalidArgument" {
		t.Fatalf("no raw bytes: %v", err)
	}
	// Bytes the decoder refuses are DecodeRefused, not a panic or a partial row.
	if _, err = e.chain.DecodeTransaction(ctx, signed.Bytes[:len(signed.Bytes)-1], nil); errorCode(err) != "DecodeRefused" {
		t.Fatalf("truncated bytes: %v", err)
	}
	if _, err = ParseNodeTransaction(json.RawMessage(`[1]`)); errorCode(err) != "BadResponse" {
		t.Fatalf("a malformed answer: %v", err)
	}
}

func TestNodeTransactionHashMatchesSignedBytes(t *testing.T) {
	ctx := t.Context()
	s := testSDK(t)
	chain := testChain(t, s)
	account := idAccount(t, s, chain, "history")
	signer := IDSigner{Account: account}
	draft, err := chain.DraftTransfer(ctx, account.Address, 1, []IDRecipient{{Address: account.Address, Amount: "1"}}, IDDraftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer draft.Release(ctx)
	signed := mustSign(t, draft, []IDSigner{signer})
	var node IDNodeTransaction
	node.Metadata.Kind, node.Metadata.Raw = "transaction", hex.EncodeToString(signed.Bytes)
	node.TransactionIdentifier.Hash = signed.ID
	if err := chain.VerifyNodeTransaction(ctx, node, nil, signer); err != nil {
		t.Fatal(err)
	}
	node.TransactionIdentifier.Hash = idOtherGenesis
	for _, status := range []string{"", "full"} {
		node.Metadata.WitnessStatus = status
		if _, err := chain.DecodeNodeTransaction(ctx, node, nil); errorCode(err) != "BadResponse" {
			t.Errorf("decode with status %q: %v", status, err)
		}
		if _, err := chain.NodeActivity(ctx, node, nil, ""); errorCode(err) != "BadResponse" {
			t.Errorf("activity with status %q: %v", status, err)
		}
		if err := chain.VerifyNodeTransaction(ctx, node, nil, signer); errorCode(err) != "BadResponse" {
			t.Errorf("verify with status %q: %v", status, err)
		}
	}
}

func historyFixture(t testing.TB, name string) []byte {
	t.Helper()
	return finFixture(t, "sealed-v1/"+name+".json")
}

func historyTransaction(t testing.TB, name string) IDNodeTransaction {
	t.Helper()
	tx, err := ParseNodeTransaction(historyFixture(t, "block-transaction."+name))
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestSealedHistoryNeverDecodesOrVerifiesSignedBytes(t *testing.T) {
	ctx := t.Context()
	chain := idChain(t, testSDK(t), "iceroot-devnet", idGenesis)
	full := historyTransaction(t, "full-negotiated")
	summary, err := chain.DecodeNodeTransaction(ctx, full, nil)
	if err != nil || full.Metadata.WitnessStatus != "full" || summary.ID != full.TransactionIdentifier.Hash {
		t.Fatalf("full transaction %s: %v", summary.ID, err)
	}
	sealed := historyTransaction(t, "sealed")
	m := sealed.Metadata
	if m.WitnessStatus != "sealed" || m.Raw != "" || m.Size == nil || *m.Size != summary.Length ||
		m.Unsigned == "" || m.Unsigned != full.Metadata.Unsigned || m.WitnessDigest == "" ||
		m.WitnessDigest != full.Metadata.WitnessDigest || m.CarriedKey == "" || m.CarriedKey != full.Metadata.CarriedKey {
		t.Fatal("the first send lost history fields")
	}
	unknown := historyTransaction(t, "sealed-unknown-size")
	if unknown.Metadata.Size != nil || unknown.Metadata.CarriedKey != "" {
		t.Fatal("unexpected size or carried key on a later send")
	}
	for _, raw := range []string{"", m.Unsigned, full.Metadata.Raw} {
		sealed.Metadata.Raw = raw
		if _, err := chain.DecodeNodeTransaction(ctx, sealed, nil); errorCode(err) != "SealedTransaction" {
			t.Fatalf("decode: %v", err)
		}
		if err := chain.VerifyNodeTransaction(ctx, sealed, nil); errorCode(err) != "SealedTransaction" {
			t.Fatalf("verify: %v", err)
		}
	}
}
