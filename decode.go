package iceroot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// IDTransactionSummary is a signed transaction read back from its bytes with the chain's own
// decoder: what a history reader shows for any of the chain's operations. Amounts and fees are
// decimal strings in base units, addresses are Bech32m text. The fields of Operation depend on
// Kind; Activity reads them for every kind.
type IDTransactionSummary struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	Sender         string          `json:"sender"`
	Nonce          uint64          `json:"nonce,string"`
	Fee            string          `json:"fee"`
	Memo           string          `json:"memo"`
	Length         int             `json:"length"`
	SignatureCount int             `json:"signatureCount"`
	Members        []uint8         `json:"members"`
	CarriedKey     bool            `json:"carriedKey"`
	Operation      json.RawMessage `json:"operation"`
}

// DecodeTransaction reads the bytes of a signed transaction. configuration is the relay's
// /network/configuration body, which states which operations of the asset release are in force
// (the transaction is read under the milestone's rules); nil reads with every switch of the asset
// release on, which is what a history reader wants for transactions a network accepted. A
// transaction the decoder refuses is DecodeRefused with the decoder's reason.
func (c *IDChain) DecodeTransaction(ctx context.Context, signed []byte, configuration json.RawMessage) (IDTransactionSummary, error) {
	args := map[string]any{"chain": c.handle, "bytes": hex.EncodeToString(signed)}
	if len(configuration) != 0 {
		args["configuration"] = configuration
	}
	var out IDTransactionSummary
	err := c.sdk.call(ctx, "idTransactionDecode", args, &out)
	return out, err
}

// IDAssetTotal is one asset's totals on a transaction when the asset layer is in force.
type IDAssetTotal struct {
	Currency IDCurrency `json:"currency"`
	Issued   string     `json:"issued"`
	Burned   string     `json:"burned"`
	Exited   string     `json:"exited"`
	Outflow  string     `json:"outflow"`
	Inflow   string     `json:"inflow"`
}

// IDNodeTransaction is the part of a node's transaction answer (blockTransaction, mempoolTransaction,
// a block's transactions) a history reader needs: the operations the node lists, one per account
// change, with their types and amounts, and the transaction's own description. Read the answer with
// includeRaw to get signed bytes for full rows. A sealed row has only a body and
// operations for display. Metadata.Size is nil when its original length is unknown.
// Metadata.AssetTotals is nil when omitted by an older node or before the asset layer is in force.
type IDNodeTransaction struct {
	TransactionIdentifier struct {
		Hash string `json:"hash"`
	} `json:"transaction_identifier"`
	Operations []IDNodeOperation `json:"operations"`
	Metadata   struct {
		Kind          string          `json:"kind"`
		Position      *uint64         `json:"position"`
		TypeName      string          `json:"type_name"`
		Nonce         uint64          `json:"nonce,string"`
		Sender        string          `json:"sender"`
		Fee           string          `json:"fee"`
		Memo          string          `json:"memo"`
		Body          json.RawMessage `json:"body,omitempty"`
		Size          *int            `json:"size,omitempty"`
		WitnessStatus string          `json:"witness_status,omitempty"`
		Unsigned      string          `json:"unsigned,omitempty"`
		WitnessDigest string          `json:"witness_digest,omitempty"`
		CarriedKey    string          `json:"carried_key,omitempty"`
		Raw           string          `json:"raw,omitempty"`
		Finalized     *bool           `json:"finalized"`
		AssetTotals   []IDAssetTotal  `json:"asset_totals,omitempty"`
	} `json:"metadata"`
}

// IDNodeOperation is one change of one account in a node's transaction: the type (TRANSFER, BURN,
// ASSET_CREATE, TIME_LOCK_CLAIM, FEE, REWARD, ...), the account and the signed change of its
// balance in a currency; Metadata holds fields per type.
type IDNodeOperation struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Account struct {
		Address string `json:"address"`
	} `json:"account"`
	Amount *struct {
		Value    string     `json:"value"`
		Currency IDCurrency `json:"currency"`
	} `json:"amount"`
	Metadata map[string]any `json:"metadata"`
}

// ParseNodeTransaction reads the transaction of a node answer: the answer of blockTransaction or
// mempoolTransaction (an object with "transaction"), or a transaction object itself.
func ParseNodeTransaction(answer json.RawMessage) (IDNodeTransaction, error) {
	var wrapped struct {
		Transaction *IDNodeTransaction `json:"transaction"`
	}
	if err := json.Unmarshal(answer, &wrapped); err != nil {
		return IDNodeTransaction{}, &Error{Code: "BadResponse", Message: "the transaction could not be read"}
	}
	if wrapped.Transaction != nil {
		if wrapped.Transaction.TransactionIdentifier.Hash == "" {
			return IDNodeTransaction{}, &Error{Code: "BadResponse", Message: "the transaction could not be read"}
		}
		return *wrapped.Transaction, nil
	}
	var direct IDNodeTransaction
	if err := json.Unmarshal(answer, &direct); err != nil {
		return IDNodeTransaction{}, &Error{Code: "BadResponse", Message: "the transaction could not be read"}
	}
	if direct.TransactionIdentifier.Hash == "" {
		return IDNodeTransaction{}, &Error{Code: "BadResponse", Message: "the transaction could not be read"}
	}
	return direct, nil
}

// IsBlockLevel reports whether the transaction is the block's own entry (Metadata.Kind "block"): the
// producer's payout (REWARD operations) and the protocol-level funding (DONATION operations) credited at the end of a
// block. The indexer lists it in an account's history next to the account's transactions. It has no sender,
// no type name, no fee and no transaction bytes, so DecodeNodeTransaction does not read it: read its
// Operations instead, and its identifier is the block's.
func (t IDNodeTransaction) IsBlockLevel() bool { return t.Metadata.Kind == "block" }

// signedBytes is the single boundary between node history and signed-byte APIs.
// A status of sealed takes precedence even over a contradictory raw field.
func (t IDNodeTransaction) signedBytes() ([]byte, error) {
	if t.IsBlockLevel() {
		return nil, &Error{Code: "InvalidArgument", Message: "a block's own entry (its reward and protocol-level funding) is not a transaction: read its operations"}
	}
	switch t.Metadata.WitnessStatus {
	case "sealed":
		return nil, &Error{Code: "SealedTransaction", Message: "the original witness is no longer stored and the transaction cannot be verified"}
	case "", "full":
	default:
		return nil, &Error{Code: "BadResponse", Message: "unknown transaction witness status"}
	}
	if t.Metadata.Raw == "" {
		return nil, &Error{Code: "InvalidArgument", Message: "the transaction has no raw bytes: ask the node with includeRaw"}
	}
	raw, err := hex.DecodeString(t.Metadata.Raw)
	if err != nil {
		return nil, &Error{Code: "BadResponse", Message: "the raw transaction is not hexadecimal"}
	}
	return raw, nil
}

// DecodeNodeTransaction decodes signed bytes requested with includeRaw and checks their ID.
// For a sealed row it returns SealedTransaction. Use NodeActivity to read the row.
func (c *IDChain) DecodeNodeTransaction(ctx context.Context, transaction IDNodeTransaction, configuration json.RawMessage) (IDTransactionSummary, error) {
	summary, _, err := c.decodeNodeTransaction(ctx, transaction, configuration)
	return summary, err
}

func (c *IDChain) decodeNodeTransaction(ctx context.Context, transaction IDNodeTransaction, configuration json.RawMessage) (IDTransactionSummary, []byte, error) {
	raw, err := transaction.signedBytes()
	if err != nil {
		return IDTransactionSummary{}, nil, err
	}
	summary, err := c.DecodeTransaction(ctx, raw, configuration)
	if err != nil {
		return IDTransactionSummary{}, nil, err
	}
	if summary.ID != transaction.TransactionIdentifier.Hash {
		return IDTransactionSummary{}, nil, &Error{Code: "BadResponse", Message: "the transaction hash does not match the signed bytes"}
	}
	return summary, raw, nil
}

// IDActivityLine is one fact of a transaction: who or what it concerns and how much of which asset.
// Role names the line ("recipient", "burned", "holder", "validator", "key", ...). Asset is an
// asset id (64 hexadecimal digits; 64 zeros is ROOT) when the line has an amount.
type IDActivityLine struct {
	Role    string `json:"role"`
	Address string `json:"address,omitempty"`
	Asset   string `json:"asset,omitempty"`
	Amount  string `json:"amount,omitempty"`
	// Note is a short readable fact the other fields cannot carry: a name, a lock id, an unlock
	// slot, a share in basis points.
	Note string `json:"note,omitempty"`
}

// IDActivity is a transaction as a history row: the kind, a one-line label, the sender, the fee
// (ROOT base units) and the memo, and the lines that carry the amounts, the assets and the
// counterparties.
type IDActivity struct {
	ID     string           `json:"id"`
	Kind   string           `json:"kind"`
	Label  string           `json:"label"`
	Sender string           `json:"sender"`
	Nonce  uint64           `json:"nonce"`
	Fee    string           `json:"fee"`
	Memo   string           `json:"memo"`
	Lines  []IDActivityLine `json:"lines"`
}

const rootAsset = "0000000000000000000000000000000000000000000000000000000000000000"

type activitySide struct {
	Asset  string `json:"asset"`
	Amount string `json:"amount"`
}

// Activity writes the transaction as a history row, from the sender's side (see ActivityFor), for every kind of operation: the transfers
// (ROOT or a native asset), burns, votes, names, key operations (second key, rotation, multisig),
// a validator's operations, the asset group (create, metadata, authority, exit), time locks, hash
// locks and swaps. A kind this package does not know has the label "unknown operation" and no
// lines; its Operation is still the raw JSON.
func (s IDTransactionSummary) Activity() (IDActivity, error) {
	return s.ActivityFor("")
}

// ActivityFor is Activity as viewer (an address) reads it. Only a swap reads differently: its
// transaction is the taker's, so the sender's row says "received" what the maker gave and "paid"
// what the maker wanted, with the maker as the counterparty, and the maker's own row says "gave"
// and "got" with the taker (the sender) as the counterparty. Any other viewer, or none, reads the
// sender's side.
//
// A row made from the transaction's bytes alone has no amounts for the claims and the refund of
// locks, because the amount of a lock is in the lock; WithNodeOperations adds them from the
// node's own answer.
func (s IDTransactionSummary) ActivityFor(viewer string) (IDActivity, error) {
	activity := IDActivity{ID: s.ID, Kind: s.Kind, Sender: s.Sender, Nonce: s.Nonce, Fee: s.Fee, Memo: s.Memo}
	return activity.describe(s.Operation, viewer)
}

// describe renders the operation shared by signed transactions and node views.
func (activity IDActivity) describe(operation json.RawMessage, viewer string) (IDActivity, error) {
	add := func(line IDActivityLine) { activity.Lines = append(activity.Lines, line) }
	read := func(target any) error {
		if err := json.Unmarshal(operation, target); err != nil {
			return &Error{Code: "BadResponse", Message: "the operation of a " + activity.Kind + " could not be read"}
		}
		return nil
	}
	assetOf := func(asset string) string {
		if asset == "" {
			return rootAsset
		}
		return asset
	}
	switch activity.Kind {
	case "transfer":
		var op struct {
			Asset   string        `json:"asset"`
			Outputs []IDRecipient `json:"outputs"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "send"
		for _, out := range op.Outputs {
			add(IDActivityLine{Role: "recipient", Address: out.Address, Asset: assetOf(op.Asset), Amount: out.Amount})
		}
	case "burn":
		var op struct {
			Asset  string `json:"asset"`
			Amount string `json:"amount"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "burn"
		add(IDActivityLine{Role: "burned", Asset: assetOf(op.Asset), Amount: op.Amount})
	case "vote":
		var op struct {
			Entries []IDVoteEntry `json:"entries"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "vote"
		if len(op.Entries) == 0 {
			activity.Label = "withdraw vote"
		}
		for _, entry := range op.Entries {
			add(IDActivityLine{Role: "validator", Note: fmt.Sprintf("%s %d bp", entry.Validator, entry.BasisPoints)})
		}
	case "name-register":
		var op struct {
			Name string `json:"name"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "register name"
		add(IDActivityLine{Role: "name", Note: op.Name})
	case "name-claim":
		var op struct {
			Name   string `json:"name"`
			Holder string `json:"holder"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "claim name"
		add(IDActivityLine{Role: "holder", Address: op.Holder, Note: op.Name})
	case "second-key-register":
		var op struct {
			KeyID string `json:"keyId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "register second key"
		add(IDActivityLine{Role: "key", Note: op.KeyID})
	case "key-rotate":
		var op struct {
			Target   string `json:"target"`
			NewKeyID string `json:"newKeyId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "rotate " + op.Target + " key"
		add(IDActivityLine{Role: "key", Note: op.NewKeyID})
	case "multisig-register":
		var op struct {
			Threshold   int      `json:"threshold"`
			MemberCount int      `json:"memberCount"`
			Members     []string `json:"members"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = fmt.Sprintf("multisig %d of %d", op.Threshold, op.MemberCount)
		for _, member := range op.Members {
			add(IDActivityLine{Role: "member", Note: member})
		}
	case "share-declare":
		var op struct {
			ShareBasisPoints int    `json:"shareBasisPoints"`
			IntervalDays     int    `json:"intervalDays"`
			Payout           string `json:"payout"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "declare reward share"
		add(IDActivityLine{Role: "payout", Address: op.Payout, Note: fmt.Sprintf("%d bp every %d days", op.ShareBasisPoints, op.IntervalDays)})
	case "validator-register":
		var op struct {
			Name           string `json:"name"`
			ConsensusKeyID string `json:"consensusKeyId"`
			NodeKeyID      string `json:"nodeKeyId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "register validator"
		add(IDActivityLine{Role: "validator", Note: op.Name})
		add(IDActivityLine{Role: "consensus key", Note: op.ConsensusKeyID})
		add(IDActivityLine{Role: "node key", Note: op.NodeKeyID})
	case "validator-update":
		var op struct {
			Slot  string `json:"slot"`
			KeyID string `json:"keyId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "update validator " + op.Slot + " key"
		add(IDActivityLine{Role: "key", Note: op.KeyID})
	case "validator-resign":
		var op struct {
			Kind string `json:"kind"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "validator resignation (" + op.Kind + ")"
	case "asset-create":
		var op struct {
			Name         string           `json:"name"`
			Symbol       string           `json:"symbol"`
			Decimals     int              `json:"decimals"`
			Supply       string           `json:"supply"`
			Distribution []IDRecipient    `json:"distribution"`
			Remainder    string           `json:"creatorRemainder"`
			Metadata     *IDAssetMetadata `json:"metadata"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "create asset " + op.Symbol
		add(IDActivityLine{Role: "asset", Amount: op.Supply, Note: fmt.Sprintf("%s (%s), %d decimals", op.Name, op.Symbol, op.Decimals)})
		for _, out := range op.Distribution {
			add(IDActivityLine{Role: "recipient", Address: out.Address, Amount: out.Amount})
		}
		add(IDActivityLine{Role: "creator", Address: activity.Sender, Amount: op.Remainder})
		if op.Metadata != nil {
			add(IDActivityLine{Role: "metadata", Note: op.Metadata.URI})
		}
	case "asset-metadata-update":
		var op struct {
			Asset    string           `json:"asset"`
			Metadata *IDAssetMetadata `json:"metadata"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "update asset metadata"
		note := "removed"
		if op.Metadata != nil {
			note = op.Metadata.URI
		}
		add(IDActivityLine{Role: "asset", Asset: op.Asset, Note: note})
	case "authority-propose":
		var op struct {
			Asset  string `json:"asset"`
			Holder string `json:"holder"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "propose asset authority"
		add(IDActivityLine{Role: "holder", Address: op.Holder, Asset: op.Asset})
	case "authority-accept", "authority-cancel", "authority-renounce":
		var op struct {
			Asset string `json:"asset"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = map[string]string{
			"authority-accept": "accept asset authority", "authority-cancel": "cancel authority proposal", "authority-renounce": "renounce asset authority",
		}[activity.Kind]
		add(IDActivityLine{Role: "asset", Asset: op.Asset})
	case "asset-exit":
		var op struct {
			Asset  string `json:"asset"`
			Amount string `json:"amount"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "exit asset to another chain"
		add(IDActivityLine{Role: "exited", Asset: op.Asset, Amount: op.Amount, Note: activity.Memo})
	case "time-lock-transfer":
		var op struct {
			Asset   string `json:"asset"`
			Entries []struct {
				Address    string `json:"address"`
				Amount     string `json:"amount"`
				UnlockSlot uint32 `json:"unlockSlot"`
			} `json:"entries"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "time-locked send"
		for _, entry := range op.Entries {
			add(IDActivityLine{Role: "recipient", Address: entry.Address, Asset: op.Asset, Amount: entry.Amount, Note: fmt.Sprintf("unlocks at slot %d", entry.UnlockSlot)})
		}
	case "time-lock-claim":
		var op struct {
			Asset string   `json:"asset"`
			IDs   []string `json:"ids"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "claim time locks"
		for _, id := range op.IDs {
			add(IDActivityLine{Role: "lock", Asset: op.Asset, Note: id})
		}
	case "htlc-lock":
		var op struct {
			Asset        string `json:"asset"`
			Recipient    string `json:"recipient"`
			Amount       string `json:"amount"`
			HashLock     string `json:"hashLock"`
			ExpiryHeight uint32 `json:"expiryHeight"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "hash lock"
		add(IDActivityLine{Role: "recipient", Address: op.Recipient, Asset: op.Asset, Amount: op.Amount, Note: fmt.Sprintf("hash %s, expires at height %d", op.HashLock, op.ExpiryHeight)})
	case "htlc-claim":
		var op struct {
			Asset  string `json:"asset"`
			LockID string `json:"lockId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "claim hash lock"
		add(IDActivityLine{Role: "lock", Asset: op.Asset, Note: op.LockID})
	case "htlc-refund":
		var op struct {
			Asset  string `json:"asset"`
			LockID string `json:"lockId"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "refund hash lock"
		add(IDActivityLine{Role: "lock", Asset: op.Asset, Note: op.LockID})
	case "swap":
		var op struct {
			Offer struct {
				ID           string       `json:"id"`
				Maker        string       `json:"maker"`
				Give         activitySide `json:"give"`
				Want         activitySide `json:"want"`
				ExpiryHeight uint32       `json:"expiryHeight"`
			} `json:"offer"`
		}
		if err := read(&op); err != nil {
			return activity, err
		}
		activity.Label = "swap"
		if viewer != "" && strings.EqualFold(viewer, op.Offer.Maker) && !strings.EqualFold(viewer, activity.Sender) {
			// The maker gave what the offer gives and got what it wants, from the taker (the sender).
			activity.Label = "swap (offer taken)"
			add(IDActivityLine{Role: "gave", Address: activity.Sender, Asset: op.Offer.Give.Asset, Amount: op.Offer.Give.Amount, Note: "offer " + op.Offer.ID})
			add(IDActivityLine{Role: "got", Address: activity.Sender, Asset: op.Offer.Want.Asset, Amount: op.Offer.Want.Amount})
			break
		}
		// The taker (the sender) receives what the maker gives and pays what the maker wants.
		add(IDActivityLine{Role: "received", Address: op.Offer.Maker, Asset: op.Offer.Give.Asset, Amount: op.Offer.Give.Amount, Note: "offer " + op.Offer.ID})
		add(IDActivityLine{Role: "paid", Address: op.Offer.Maker, Asset: op.Offer.Want.Asset, Amount: op.Offer.Want.Amount})
	default:
		activity.Label = "unknown operation"
	}
	return activity, nil
}

// WithNodeOperations adds to the row the amounts that only the node knows: what each claim of a time
// lock, each claim of a hash lock and each refund of a hash lock paid out, to whom, and in which
// asset. The node lists one credit per lock, named by its lock id (operations of the type
// TIME_LOCK_CLAIM, HTLC_CLAIM and HTLC_REFUND); each fills the "lock" line of that lock with the
// credited account (Address), the Asset and the Amount. A credit whose lock the row does not name
// is added as a line of its own. Rows of every other kind are returned as they are, and so is a
// row when the node lists no credit. The receiver is not changed.
func (a IDActivity) WithNodeOperations(operations []IDNodeOperation) IDActivity {
	wanted := strings.ToUpper(strings.ReplaceAll(a.Kind, "-", "_"))
	switch wanted {
	case "TIME_LOCK_CLAIM", "HTLC_CLAIM", "HTLC_REFUND":
	default:
		return a
	}
	out := a
	out.Lines = append([]IDActivityLine(nil), a.Lines...)
	for _, operation := range operations {
		if operation.Type != wanted || operation.Amount == nil {
			continue
		}
		amount := strings.TrimPrefix(operation.Amount.Value, "+")
		if amount == "" || strings.HasPrefix(amount, "-") {
			continue
		}
		asset := operation.Amount.Currency.Metadata.AssetID
		if asset == "" {
			asset = rootAsset
		}
		lockID, _ := operation.Metadata["lock_id"].(string)
		placed := false
		for i := range out.Lines {
			line := &out.Lines[i]
			if line.Role == "lock" && line.Amount == "" && (lockID == "" || line.Note == lockID) {
				line.Address, line.Asset, line.Amount = operation.Account.Address, asset, amount
				placed = true
				break
			}
		}
		if !placed {
			out.Lines = append(out.Lines, IDActivityLine{Role: "lock", Address: operation.Account.Address, Asset: asset, Amount: amount, Note: lockID})
		}
	}
	return out
}

// NodeActivity reads a node's transaction as viewer (an address, or "" for the
// sender's side). It decodes full signed bytes when available. Sealed rows and
// negotiated rows without raw bytes use the node's body and operations for
// display only. This does not verify the node's description.
func (c *IDChain) NodeActivity(ctx context.Context, transaction IDNodeTransaction, configuration json.RawMessage, viewer string) (IDActivity, error) {
	m := transaction.Metadata
	if !transaction.IsBlockLevel() && (m.WitnessStatus == "sealed" || (m.WitnessStatus == "full" && m.Raw == "")) {
		if err := ctx.Err(); err != nil {
			return IDActivity{}, err
		}
		return transaction.viewActivity(viewer)
	}
	summary, err := c.DecodeNodeTransaction(ctx, transaction, configuration)
	if err != nil {
		return IDActivity{}, err
	}
	activity, err := summary.ActivityFor(viewer)
	if err != nil {
		return IDActivity{}, err
	}
	// The amounts of claimed and refunded locks are the node's word only.
	if !transaction.amountsReadable() {
		return IDActivity{}, &Error{Code: "BadResponse", Message: "the node's transaction view could not be read"}
	}
	return activity.WithNodeOperations(transaction.Operations), nil
}
