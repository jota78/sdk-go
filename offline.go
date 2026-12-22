package iceroot

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
)

// IDOfflineChain rehearses ROOT transfers on a local synthetic chain with ice
// addresses. It has no endpoints, relay, submission or finality operations.
type IDOfflineChain struct {
	chain *IDChain
}

// Check the network object before crossing the JSON boundary. A map decoder
// would silently replace an earlier chain pin with a later one.
func checkNetworkObject(network json.RawMessage) error {
	invalid := &Error{Code: "InvalidNetwork", Message: "expected a single network object with unique fields"}
	if len(network) > maxJSON || !json.Valid(network) {
		return invalid
	}
	d := json.NewDecoder(bytes.NewReader(network))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return invalid
	}
	seen := make(map[string]bool)
	var value json.RawMessage
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || seen[key] || d.Decode(&value) != nil {
			return invalid
		}
		seen[key] = true
	}
	return nil
}

// LoadIDOfflineChain checks a local network.json against independently supplied
// pins. ChainID, GenesisHash and Hrp ("ice") are all required. Use a synthetic
// identity and disposable keys. This does not enable a live mainnet profile.
func (s *SDK) LoadIDOfflineChain(ctx context.Context, pin ChainIdentity, network json.RawMessage) (*IDOfflineChain, error) {
	if err := checkNetworkObject(network); err != nil {
		return nil, err
	}
	var out struct {
		Handle  uint32  `json:"handle"`
		Summary IDChain `json:"summary"`
	}
	if err := s.call(ctx, "idChainLoadOffline", map[string]any{
		"chainId": pin.ChainID, "genesisHash": pin.GenesisHash, "hrp": pin.Hrp, "network": network,
	}, &out); err != nil {
		return nil, err
	}
	out.Summary.sdk, out.Summary.handle = s, out.Handle
	return &IDOfflineChain{chain: &out.Summary}, nil
}

// Release forgets the local chain.
func (c *IDOfflineChain) Release(ctx context.Context) error {
	return c.chain.Release(ctx)
}

// IDOfflineTransfer is one reviewed ROOT transfer. Keep the original recipient
// order, base units and memo. Supply the account nonce and fee separately.
// A nil fee uses the first milestone's floor.
type IDOfflineTransfer struct {
	Sender  string
	Nonce   uint64
	Outputs []IDRecipient
	Memo    string
	Fee     *IDFee
}

func (t IDOfflineTransfer) matches(kind, sender string, nonce uint64, memo string, operation json.RawMessage) bool {
	var op struct {
		Asset   string        `json:"asset"`
		Outputs []IDRecipient `json:"outputs"`
	}
	return kind == "transfer" && sender == t.Sender && nonce == t.Nonce && memo == t.Memo &&
		json.Unmarshal(operation, &op) == nil && (op.Asset == "" || op.Asset == rootAsset) &&
		slices.Equal(op.Outputs, t.Outputs)
}

// RehearseTransfer checks the disposable sender, drafts and signs locally, then
// verifies the signature and decodes the bytes under the pinned identity.
// Only the decoded summary leaves the rehearsal. The 32-byte seed is cleared
// on every return. The caller checks the source statement and pool allocation.
func (c *IDOfflineChain) RehearseTransfer(ctx context.Context, t IDOfflineTransfer, seed []byte) (IDTransactionSummary, error) {
	defer clear(seed)
	var empty IDTransactionSummary
	if t.Fee != nil && t.Fee.Kind == "unchecked" {
		return empty, &Error{Code: "InvalidArgument", Message: "a rehearsal requires a checked fee"}
	}
	chain := c.chain
	key, err := chain.sdk.IDAccountFromSeed(ctx, chain, seed)
	if err != nil {
		return empty, err
	}
	defer key.Release(context.Background())
	if key.Address != t.Sender {
		return empty, &Error{Code: "InvalidArgument", Message: "the rehearsal key does not match the sender"}
	}
	draft, err := chain.DraftTransfer(ctx, t.Sender, t.Nonce, t.Outputs, IDDraftOptions{Memo: t.Memo, Fee: t.Fee})
	if err != nil {
		return empty, err
	}
	defer draft.Release(context.Background())
	p := draft.Preview
	if !t.matches(p.Kind, p.Sender, p.Nonce, p.Memo, p.Operation) {
		return empty, &Error{Code: "BadResponse", Message: "the draft differs from the requested transfer"}
	}
	signer := IDSigner{Account: key}
	signed, err := draft.Sign(ctx, signer)
	if err != nil {
		return empty, err
	}
	defer clear(signed.Bytes)
	if err := chain.VerifyTransaction(ctx, signed.Bytes, nil, signer); err != nil {
		return empty, err
	}
	got, err := chain.DecodeTransaction(ctx, signed.Bytes, nil)
	if err != nil {
		return empty, err
	}
	if got.ID != draft.ID || signed.ID != draft.ID || got.Fee != p.Fee ||
		!t.matches(got.Kind, got.Sender, got.Nonce, got.Memo, got.Operation) {
		return empty, &Error{Code: "BadResponse", Message: "the decoded transfer differs from the draft"}
	}
	return got, nil
}
