package iceroot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// IDRecipient is one transfer output. Amount is a decimal string in the asset's base units.
type IDRecipient struct {
	Address string `json:"address"`
	Amount  string `json:"amount"`
}

// IDVoteEntry gives a validator a share of the sender's vote in basis points.
type IDVoteEntry struct {
	Validator   string `json:"validator"`
	BasisPoints uint16 `json:"basisPoints"`
}

// IDFee selects the fee in ROOT base units. Kind "exact" checks the amount against the floor,
// "floor" calculates the amount and "unchecked" preserves the amount for offline replay.
type IDFee struct {
	Kind   string `json:"kind"`
	Amount string `json:"amount,omitempty"`
}

// IDDraftOptions selects the memo (UTF-8 text), fee, signing members and transaction rules. A nil
// fee uses the floor. The default signing member is 0. Configuration and NetworkFees are the
// same relay's /network/configuration and /network/fees answer bodies. NetworkFees requires a
// Configuration held to the draft's chain. Without either answer, the builder uses the first milestone's fees and rules.
// Assets, Offline and NameListVersion can select the corresponding rules for offline builds.
//
// A key operation or an account with a second key, a rotated key or a multisig record is not
// signed by the key its address came from: take Signers and the sender from PlanSigners.
type IDDraftOptions struct {
	Memo            string
	Fee             *IDFee
	Signers         []int
	Configuration   json.RawMessage
	NetworkFees     json.RawMessage
	Assets          bool
	NameListVersion uint32
	// Offline selects the asset release's rules for a build with no Configuration: which of
	// its operations are in force and the fee surcharges. A Configuration, when given, decides
	// instead.
	Offline *IDOfflineRules
}

// IDOfflineRules are the rules of the asset release for a build that has no relay answer. The
// switches are the milestone's seedbed.assets, seedbed.timeLocks, seedbed.htlc and seedbed.swaps:
// an operation whose switch is off is refused as BuildRefused, problem "not-in-force". A live
// network states its own values in /network/configuration: pass that as Configuration instead.
type IDOfflineRules struct {
	// AssetFees uses the first milestone's fee schedule with the asset release's surcharges at
	// the specification's base rate (assets.md section 8) instead of the plain first milestone.
	AssetFees bool `json:"assetFees"`
	// Assets, TimeLocks, HTLC and Swaps are the four switches.
	Assets    bool `json:"assets"`
	TimeLocks bool `json:"timeLocks"`
	HTLC      bool `json:"htlc"`
	Swaps     bool `json:"swaps"`
	// TimeLockMaxEntries is timeLocks.maxEntries; zero means 256.
	TimeLockMaxEntries uint16 `json:"timeLockMaxEntries,omitempty"`
	// TimeLockMinWholeUnits is timeLocks.minEntryWholeUnits, for CheckTimeLockMinimum.
	TimeLockMinWholeUnits *uint64 `json:"timeLockMinWholeUnits,omitempty"`
	// HTLCMinLockBlocks is htlc.minLockBlocks, for CheckHTLCExpiry.
	HTLCMinLockBlocks *uint32 `json:"htlcMinLockBlocks,omitempty"`
}

// IDTransactionPreview describes what a draft will commit to when signed. An operation's
// fields depend on Kind. Amounts and fees are decimal strings in base units.
type IDTransactionPreview struct {
	Kind      string          `json:"kind"`
	Sender    string          `json:"sender"`
	Nonce     uint64          `json:"nonce,string"`
	Fee       string          `json:"fee"`
	FeeFloor  string          `json:"feeFloor"`
	Memo      string          `json:"memo"`
	Operation json.RawMessage `json:"operation"`
}

// IDDraft is a transaction held by the runtime. Review Preview before signing. Editing the
// returned preview or byte slices does not change the held draft. Release the draft when done.
type IDDraft struct {
	ID             string
	Preview        IDTransactionPreview
	UnsignedBytes  []byte
	SigningPayload []byte
	// CreatedAsset is the id (64 hexadecimal digits) an ASSET_CREATE gives the new asset, known
	// before anyone signs; empty for every other operation.
	CreatedAsset string
	// EscrowIDs are the ids of the locks the transaction opens: one per entry of a
	// TIME_LOCK_TRANSFER, the transaction's own id for an HTLC_LOCK; empty for every other
	// operation. A claim or a refund names these.
	EscrowIDs []string
	sdk       *SDK
	handle    uint32
}

// IDSigner pairs a member index with a key held in the same runtime as the draft.
type IDSigner struct {
	Member  uint8
	Account *IDAccount
}

// IDWitness is a collected signature. PublicKey is included when the transaction carries it.
type IDWitness struct {
	Member    uint8  `json:"member"`
	PublicKey string `json:"publicKey,omitempty"`
	Signature string `json:"signature"`
}

// IDSignedTransaction is the transaction ID and canonical bytes to submit.
type IDSignedTransaction struct {
	ID    string
	Bytes []byte
}

// AddressText renders a 32-byte address in hexadecimal text as Bech32m on the chain.
func (c *IDChain) AddressText(ctx context.Context, address string) (string, error) {
	var result string
	err := c.sdk.call(ctx, "idAddressText", map[string]any{"chain": c.handle, "address": address}, &result)
	return result, err
}

// ROOT is the name a caller may give for the asset ROOT where an asset is asked for. The module
// knows ROOT only by its id, 64 zeros (RootAssetID): every draft and offer of this package maps
// "ROOT" to that id before the module sees it.
const ROOT = "ROOT"

// RootAssetID is the id of ROOT as an asset, 64 zeros.
const RootAssetID = rootAsset

// AssetID returns the asset id the module expects for asset: "ROOT" is RootAssetID, any other text
// is returned as it is (the module checks it is 64 lowercase hexadecimal digits).
func AssetID(asset string) string {
	if asset == ROOT {
		return RootAssetID
	}
	return asset
}

type hexBytes []byte

func (b *hexBytes) UnmarshalJSON(value []byte) error {
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return err
	}
	decoded, err := hex.DecodeString(text)
	if err != nil {
		return err
	}
	*b = decoded
	return nil
}

// textField refuses a text of the transaction that is not UTF-8. JSON would carry its bytes to the
// module as U+FFFD, and the draft would commit to a text that the caller did not write.
func textField(name, text string) error {
	if utf8.ValidString(text) {
		return nil
	}
	details, _ := json.Marshal(map[string]string{"field": name})
	return &Error{Code: "InvalidArgument", Message: "the " + name + " is not UTF-8 text", Details: details}
}

func (c *IDChain) draft(ctx context.Context, operation, sender string, nonce uint64, o IDDraftOptions, args map[string]any) (*IDDraft, error) {
	if err := textField("memo", o.Memo); err != nil {
		return nil, err
	}
	options := map[string]any{"memo": o.Memo, "assets": o.Assets}
	if o.Fee != nil {
		options["fee"] = o.Fee
	}
	if o.Signers != nil {
		options["signers"] = o.Signers
	}
	if o.NameListVersion != 0 {
		options["nameListVersion"] = o.NameListVersion
	}
	if asset, ok := args["asset"].(string); ok {
		args["asset"] = AssetID(asset)
	}
	args["chain"], args["sender"], args["nonce"], args["options"] = c.handle, sender, strconv.FormatUint(nonce, 10), options
	if len(o.Configuration) != 0 {
		args["configuration"] = o.Configuration
	}
	if len(o.NetworkFees) != 0 {
		args["networkFees"] = o.NetworkFees
	}
	if o.Offline != nil {
		args["offline"] = o.Offline
	}
	var result struct {
		ID             string               `json:"id"`
		Preview        IDTransactionPreview `json:"preview"`
		UnsignedBytes  hexBytes             `json:"unsignedBytes"`
		SigningPayload hexBytes             `json:"signingPayload"`
		CreatedAsset   string               `json:"createdAsset"`
		EscrowIDs      []string             `json:"escrowIds"`
		Handle         uint32               `json:"handle"`
	}
	if err := c.sdk.call(ctx, operation, args, &result); err != nil {
		return nil, err
	}
	return &IDDraft{
		ID: result.ID, Preview: result.Preview, UnsignedBytes: result.UnsignedBytes,
		SigningPayload: result.SigningPayload, CreatedAsset: result.CreatedAsset,
		EscrowIDs: result.EscrowIDs, sdk: c.sdk, handle: result.Handle,
	}, nil
}

// DraftTransfer prepares a ROOT transfer to 1 to 256 recipients in the given order.
func (c *IDChain) DraftTransfer(ctx context.Context, sender string, nonce uint64, outputs []IDRecipient, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftTransfer", sender, nonce, o, map[string]any{"outputs": outputs})
}

// DraftAssetTransfer prepares a transfer of asset (a 32-byte asset ID as lowercase hex, or "ROOT").
// Amounts are in the asset's base units. The fee is in ROOT.
func (c *IDChain) DraftAssetTransfer(ctx context.Context, sender string, nonce uint64, asset string, outputs []IDRecipient, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAssetTransfer", sender, nonce, o, map[string]any{"asset": asset, "outputs": outputs})
}

// DraftBurn prepares a ROOT burn in base units. To burn a native asset use DraftBurnAsset.
func (c *IDChain) DraftBurn(ctx context.Context, sender string, nonce uint64, amount string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftBurn", sender, nonce, o, map[string]any{"amount": amount})
}

// DraftVote prepares a vote. The SDK sorts the entries by validator name. Empty entries withdraw
// the current vote.
func (c *IDChain) DraftVote(ctx context.Context, sender string, nonce uint64, entries []IDVoteEntry, o IDDraftOptions) (*IDDraft, error) {
	if entries == nil {
		entries = []IDVoteEntry{}
	}
	return c.draft(ctx, "idDraftVote", sender, nonce, o, map[string]any{"entries": entries})
}

// DraftNameRegister prepares the registration of a name.
func (c *IDChain) DraftNameRegister(ctx context.Context, sender string, nonce uint64, name string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftNameRegister", sender, nonce, o, map[string]any{"name": name})
}

// DraftNameClaim prepares a claim using the holder's signed authorization. The claimant must be
// a fresh account. Read the holder's current nonce and the next block's height before drafting.
func (c *IDChain) DraftNameClaim(ctx context.Context, claimant string, authorization IDNameAuthorization, holderNonceNow, nextHeight uint64, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftNameClaim", claimant, 1, o, map[string]any{
		"authorization":  authorization,
		"holderNonceNow": strconv.FormatUint(holderNonceNow, 10),
		"nextHeight":     strconv.FormatUint(nextHeight, 10),
	})
}

type signingKey struct {
	Member uint8  `json:"member"`
	Key    uint32 `json:"key"`
}

func signingKeys(sdk *SDK, signers []IDSigner) ([]signingKey, error) {
	keys := make([]signingKey, 0, len(signers))
	for _, signer := range signers {
		if signer.Account == nil || signer.Account.sdk != sdk {
			return nil, &Error{Code: "KeyReleased", Message: "the signing key must belong to this runtime"}
		}
		keys = append(keys, signingKey{Member: signer.Member, Key: signer.Account.handle})
	}
	return keys, nil
}

func (d *IDDraft) signed(ctx context.Context, op string, args map[string]any) (IDSignedTransaction, error) {
	var result struct {
		ID    string   `json:"id"`
		Bytes hexBytes `json:"bytes"`
	}
	args["draft"] = d.handle
	if err := d.sdk.call(ctx, op, args, &result); err != nil {
		return IDSignedTransaction{}, err
	}
	return IDSignedTransaction{ID: result.ID, Bytes: result.Bytes}, nil
}

// Sign signs the held draft with exactly the members selected when it was made.
func (d *IDDraft) Sign(ctx context.Context, signers ...IDSigner) (IDSignedTransaction, error) {
	keys, err := signingKeys(d.sdk, signers)
	if err != nil {
		return IDSignedTransaction{}, err
	}
	return d.signed(ctx, "idDraftSign", map[string]any{"signers": keys})
}

// Attach assembles a transaction from the collected witnesses for this draft.
func (d *IDDraft) Attach(ctx context.Context, witnesses []IDWitness) (IDSignedTransaction, error) {
	return d.signed(ctx, "idDraftAttach", map[string]any{"witnesses": witnesses})
}

// Witness makes the witness entry of member with account's key, for a transaction several keys
// sign (a second key or a multisig account), to be put together with Attach. The entry carries the
// account's public key exactly when the transaction does (member 0 of a transaction with nonce 1).
func (d *IDDraft) Witness(ctx context.Context, member uint8, account *IDAccount) (IDWitness, error) {
	if account == nil || account.sdk != d.sdk {
		return IDWitness{}, &Error{Code: "KeyReleased", Message: "the signing key must belong to this runtime"}
	}
	var out IDWitness
	err := d.sdk.call(ctx, "idDraftWitness", map[string]any{"draft": d.handle, "member": member, "key": account.handle}, &out)
	return out, err
}

// Release discards the held transaction draft.
func (d *IDDraft) Release(ctx context.Context) error {
	return d.sdk.call(ctx, "idDraftRelease", map[string]any{"draft": d.handle}, nil)
}

// IDNameAuthorizationRequest is a holder's permission for a specific claimant. The holder's
// nonce must still match and the claim's block height must be below Expiry.
type IDNameAuthorizationRequest struct {
	Name        string `json:"name"`
	Holder      string `json:"holder"`
	Claimant    string `json:"claimant"`
	HolderNonce uint64 `json:"holderNonce,string"`
	Expiry      uint32 `json:"expiry"`
}

// IDAuthorizationEntry is a member's signature over the authorization.
type IDAuthorizationEntry struct {
	Member    uint8  `json:"member"`
	Signature string `json:"signature"`
}

// IDNameAuthorization contains the fields and signatures the holder sends to the claimant.
type IDNameAuthorization struct {
	IDNameAuthorizationRequest
	Entries []IDAuthorizationEntry `json:"entries"`
}

// IDNameAuthorizationDraft is a permission held by the runtime. Review Preview before signing.
type IDNameAuthorizationDraft struct {
	Preview        IDNameAuthorizationRequest
	SigningPayload []byte
	sdk            *SDK
	handle         uint32
}

// DraftNameAuthorization prepares an off-chain permission using the holder's current nonce.
// Keep the chain loaded while signing the draft.
func (c *IDChain) DraftNameAuthorization(ctx context.Context, request IDNameAuthorizationRequest) (*IDNameAuthorizationDraft, error) {
	var result struct {
		Preview        IDNameAuthorizationRequest `json:"preview"`
		SigningPayload hexBytes                   `json:"signingPayload"`
		Handle         uint32                     `json:"handle"`
	}
	if err := c.sdk.call(ctx, "idDraftNameAuthorization", map[string]any{"chain": c.handle, "request": request}, &result); err != nil {
		return nil, err
	}
	return &IDNameAuthorizationDraft{
		Preview: result.Preview, SigningPayload: result.SigningPayload, sdk: c.sdk, handle: result.Handle,
	}, nil
}

// SignNameAuthorization signs the held permission with the supplied members' SDK keys.
func (d *IDNameAuthorizationDraft) SignNameAuthorization(ctx context.Context, signers ...IDSigner) (IDNameAuthorization, error) {
	keys, err := signingKeys(d.sdk, signers)
	if err != nil {
		return IDNameAuthorization{}, err
	}
	var result IDNameAuthorization
	err = d.sdk.call(ctx, "idNameAuthorizationSign", map[string]any{"draft": d.handle, "signers": keys}, &result)
	return result, err
}

// Release discards the held authorization draft.
func (d *IDNameAuthorizationDraft) Release(ctx context.Context) error {
	return d.sdk.call(ctx, "idNameAuthorizationRelease", map[string]any{"draft": d.handle}, nil)
}
