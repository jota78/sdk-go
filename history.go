package iceroot

import (
	"encoding/json"
	"math/big"
	"strings"
)

// The API writes amounts as unsigned 128-bit decimal strings. Bound their
// length before doing arithmetic on a node's distribution.
func viewUnits(value any) (*big.Int, bool) {
	text, ok := value.(string)
	if !ok || len(text) == 0 || len(text) > 39 || (len(text) > 1 && text[0] == '0') ||
		strings.Trim(text, "0123456789") != "" {
		return nil, false
	}
	n, ok := new(big.Int).SetString(text, 10)
	return n, ok && n.BitLen() <= 128
}

// amountsReadable reports whether every amount the node lists for an account is a signed amount
// of the chain: at most 128 bits, with a sign or without one.
func (t IDNodeTransaction) amountsReadable() bool {
	for _, operation := range t.Operations {
		if operation.Amount == nil {
			continue
		}
		value := operation.Amount.Value
		if strings.HasPrefix(value, "-") || strings.HasPrefix(value, "+") {
			value = value[1:]
		}
		if _, ok := viewUnits(value); !ok {
			return false
		}
	}
	return true
}

func historyHex(text string) bool {
	return len(text) > 0 && len(text)%2 == 0 && strings.Trim(text, "0123456789abcdef") == ""
}

// viewActivity translates the API's view form into the operation fields used
// by describe. Keep amounts as decimal strings and never construct a signed
// summary (signature count, members or original length) from this view.
func (t IDNodeTransaction) viewActivity(viewer string) (IDActivity, error) {
	m := t.Metadata
	a := IDActivity{
		ID: t.TransactionIdentifier.Hash, Kind: strings.ReplaceAll(strings.ToLower(m.TypeName), "_", "-"),
		Sender: m.Sender, Nonce: m.Nonce, Fee: m.Fee, Memo: m.Memo,
	}
	bad := &Error{Code: "BadResponse", Message: "the node's transaction view could not be read"}
	var body map[string]any
	if m.Kind != "transaction" || a.ID == "" || a.Kind == "" || m.Sender == "" || m.Fee == "" ||
		m.Raw != "" || !historyHex(m.Unsigned) || len(m.WitnessDigest) != 64 || !historyHex(m.WitnessDigest) ||
		(m.CarriedKey != "" && !historyHex(m.CarriedKey)) || (m.WitnessStatus == "full" && m.Size == nil) ||
		DecodeJSON(m.Body, &body) != nil || body == nil {
		return IDActivity{}, bad
	}
	if _, ok := viewUnits(m.Fee); !ok || !t.amountsReadable() {
		return IDActivity{}, bad
	}
	// The API names assets and keys explicitly. The signed decoder uses
	// camelCase and groups a swap's two amounts under its offer.
	switch a.Kind {
	case "transfer", "burn", "asset-metadata-update", "asset-exit", "time-lock-transfer", "time-lock-claim",
		"authority-propose", "authority-accept", "authority-cancel", "authority-renounce", "htlc-lock", "htlc-claim", "htlc-refund":
		id, _ := body["asset_id"].(string)
		if len(id) != 64 || !historyHex(id) {
			return IDActivity{}, bad
		}
		body["asset"] = id
	}
	for _, field := range map[string][]string{
		"burn": {"amount"}, "asset-exit": {"amount"}, "htlc-lock": {"amount"}, "swap": {"give_amount", "want_amount"},
	}[a.Kind] {
		if _, ok := viewUnits(body[field]); !ok {
			return IDActivity{}, bad
		}
	}
	switch a.Kind {
	case "transfer", "time-lock-transfer", "asset-create":
		field := map[string]string{"transfer": "outputs", "time-lock-transfer": "entries", "asset-create": "distribution"}[a.Kind]
		lines, ok := body[field].([]any)
		if !ok || (a.Kind != "asset-create" && len(lines) == 0) {
			return IDActivity{}, bad
		}
		var total big.Int
		for _, line := range lines {
			entry, _ := line.(map[string]any)
			recipient, _ := entry["recipient"].(string)
			n, ok := viewUnits(entry["amount"])
			if !ok || recipient == "" {
				return IDActivity{}, bad
			}
			total.Add(&total, n)
			entry["address"], entry["unlockSlot"] = recipient, entry["unlock_slot"]
		}
		if a.Kind == "asset-create" {
			n, ok := viewUnits(body["supply"])
			if !ok || n.Cmp(&total) < 0 {
				return IDActivity{}, bad
			}
			body["creatorRemainder"] = n.Sub(n, &total).String()
		}
	case "vote":
		votes, ok := body["votes"].([]any)
		if !ok {
			return IDActivity{}, bad
		}
		for _, vote := range votes {
			entry, ok := vote.(map[string]any)
			if !ok {
				return IDActivity{}, bad
			}
			entry["basisPoints"] = entry["basis_points"]
		}
		body["entries"] = votes
	case "share-declare":
		body["shareBasisPoints"], body["intervalDays"] = body["share_basis_points"], body["interval_days"]
	case "time-lock-claim":
		body["ids"] = body["lock_ids"]
	case "htlc-claim", "htlc-refund":
		body["lockId"] = body["lock_id"]
	case "htlc-lock":
		body["hashLock"], body["expiryHeight"] = body["hash_lock"], body["expiry_height"]
	case "swap":
		body["offer"] = map[string]any{
			"id": body["offer_id"], "maker": body["maker"],
			"give": map[string]any{"asset": body["give_asset"], "amount": body["give_amount"]},
			"want": map[string]any{"asset": body["want_asset"], "amount": body["want_amount"]},
		}
	// Key operations stay full, including on search pages that omit raw bytes.
	case "second-key-register", "key-rotate", "validator-update":
		body["keyId"], body["newKeyId"] = body["key_id"], body["key_id"]
		if a.Kind == "key-rotate" && body["target"] != "account" && body["target"] != "second" {
			return IDActivity{}, bad
		}
		if a.Kind == "validator-update" {
			switch body["role"] {
			case json.Number("2"):
				body["slot"] = "consensus"
			case json.Number("3"):
				body["slot"] = "node"
			default:
				return IDActivity{}, bad
			}
		}
	case "validator-resign":
		if body["kind"] != "temporary" && body["kind"] != "permanent" && body["kind"] != "revoke" {
			return IDActivity{}, bad
		}
	case "validator-register":
		keys, _ := body["keys"].([]any)
		for _, key := range keys {
			entry, _ := key.(map[string]any)
			switch entry["role"] {
			case json.Number("2"):
				body["consensusKeyId"] = entry["key_id"]
			case json.Number("3"):
				body["nodeKeyId"] = entry["key_id"]
			}
		}
	case "multisig-register":
		members, ok := body["members"].([]any)
		if !ok {
			return IDActivity{}, bad
		}
		for i, member := range members {
			entry, _ := member.(map[string]any)
			members[i] = entry["key_id"]
		}
		body["memberCount"] = len(members)
	}
	operation, err := json.Marshal(body)
	if err != nil {
		return IDActivity{}, bad
	}
	row, err := a.describe(operation, viewer)
	if err != nil {
		return IDActivity{}, err
	}
	return row.WithNodeOperations(t.Operations), nil
}
