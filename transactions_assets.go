package iceroot

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"unicode"
)

// IDAssetMetadata is the pointer to the hosted document of a native asset: the document's URI
// and the SHA-256 of its bytes (64 hexadecimal digits).
type IDAssetMetadata struct {
	URI         string `json:"uri"`
	ContentHash string `json:"contentHash"`
}

// IDAssetSpec describes a new native asset. Name must be UTF-8 text; non-UTF-8 bytes are refused
// with InvalidArgument before encoding. Supply is the whole supply in base units, a decimal
// string; the creator holds what Distribution does not give to others.
type IDAssetSpec struct {
	Name         string           `json:"name"`
	Symbol       string           `json:"symbol"`
	Decimals     uint8            `json:"decimals"`
	Supply       string           `json:"supply"`
	Metadata     *IDAssetMetadata `json:"metadata,omitempty"`
	Distribution []IDRecipient    `json:"distribution,omitempty"`
}

// IDTimeLockEntry is one entry of a time-locked transfer: Amount base units for Address, claimable
// from the slot UnlockSlot on (a slot counts from the network's epoch, one block time each).
type IDTimeLockEntry struct {
	Address    string `json:"address"`
	Amount     string `json:"amount"`
	UnlockSlot uint32 `json:"unlockSlot"`
}

// The kinds of a validator's resignation.
const (
	// ResignTemporary resigns for a time; the validator may return.
	ResignTemporary = "temporary"
	// ResignPermanent resigns for good.
	ResignPermanent = "permanent"
	// ResignRevoke revokes a temporary resignation.
	ResignRevoke = "revoke"
)

// DraftBurnAsset prepares a burn of amount base units of asset (a 32-byte asset ID as lowercase
// hex, or "ROOT", which is the 64-zero id): the units leave the supply for good. To take them to another chain use
// DraftAssetExit. The fee is in ROOT. Read the network's fee floor for a burn from the draft's
// Preview.FeeFloor: the relay's /network/fees answer can be 0 for a native burn.
func (c *IDChain) DraftBurnAsset(ctx context.Context, sender string, nonce uint64, asset, amount string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftBurnAsset", sender, nonce, o, map[string]any{"asset": asset, "amount": amount})
}

// DraftAssetCreate prepares a new native asset whose authority is the sender. The whole supply is
// credited at the creation. The id of the new asset is the draft's CreatedAsset. A Name that is
// not UTF-8 text is refused with InvalidArgument before encoding.
func (c *IDChain) DraftAssetCreate(ctx context.Context, sender string, nonce uint64, spec IDAssetSpec, o IDDraftOptions) (*IDDraft, error) {
	if err := textField("asset name", spec.Name); err != nil {
		return nil, err
	}
	return c.draft(ctx, "idDraftAssetCreate", sender, nonce, o, map[string]any{"spec": spec})
}

// DraftAssetMetadataUpdate prepares the change of the pointer to the hosted document of asset,
// which only its authority may make. A nil metadata removes the pointer.
func (c *IDChain) DraftAssetMetadataUpdate(ctx context.Context, sender string, nonce uint64, asset string, metadata *IDAssetMetadata, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAssetMetadataUpdate", sender, nonce, o, map[string]any{"asset": asset, "metadata": metadata})
}

// DraftAuthorityPropose prepares the offer of asset's authority to holder (an address). The
// holder takes it with DraftAuthorityAccept; the authority withdraws the offer with
// DraftAuthorityCancel.
func (c *IDChain) DraftAuthorityPropose(ctx context.Context, sender string, nonce uint64, asset, holder string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAuthorityPropose", sender, nonce, o, map[string]any{"asset": asset, "holder": holder})
}

// DraftAuthorityAccept prepares the acceptance of asset's authority by the holder a proposal names.
func (c *IDChain) DraftAuthorityAccept(ctx context.Context, sender string, nonce uint64, asset string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAuthorityAccept", sender, nonce, o, map[string]any{"asset": asset})
}

// DraftAuthorityCancel prepares the authority's withdrawal of its pending proposal.
func (c *IDChain) DraftAuthorityCancel(ctx context.Context, sender string, nonce uint64, asset string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAuthorityCancel", sender, nonce, o, map[string]any{"asset": asset})
}

// DraftAuthorityRenounce prepares the authority giving up asset's authority for good.
func (c *IDChain) DraftAuthorityRenounce(ctx context.Context, sender string, nonce uint64, asset string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftAuthorityRenounce", sender, nonce, o, map[string]any{"asset": asset})
}

// DraftAssetExit prepares the exit of amount base units of asset from this chain. The memo of
// IDDraftOptions names the destination; a memo that is not UTF-8 text is refused with
// InvalidArgument before encoding, and an exit without one (or with a memo that shows nothing:
// blanks, no-break spaces, zero-width or other invisible characters only) is refused as BuildRefused, problem "exit-needs-memo", before anything is built: the units
// would be lost. ROOT never exits.
func (c *IDChain) DraftAssetExit(ctx context.Context, sender string, nonce uint64, asset, amount string, o IDDraftOptions) (*IDDraft, error) {
	if err := textField("memo", o.Memo); err != nil {
		return nil, err
	}
	if !hasVisibleCharacter(o.Memo) {
		return nil, buildRefused("an asset exit needs a memo naming its destination; nothing was built", "exit-needs-memo")
	}
	return c.draft(ctx, "idDraftAssetExit", sender, nonce, o, map[string]any{"asset": asset, "amount": amount})
}

// DraftTimeLockTransfer prepares a transfer of asset into time locks: 1 to 256 entries (the
// milestone's limit), each held in escrow for its address until its slot. The ids of the locks
// are the draft's EscrowIDs. Call CheckTimeLockMinimum first.
func (c *IDChain) DraftTimeLockTransfer(ctx context.Context, sender string, nonce uint64, asset string, entries []IDTimeLockEntry, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftTimeLockTransfer", sender, nonce, o, map[string]any{"asset": asset, "entries": entries})
}

// DraftTimeLockClaim prepares the claim of 1 to 256 distinct unlocked time locks of asset, named
// by their ids. The locks an account can claim are listed by the relay's accountLocks read.
func (c *IDChain) DraftTimeLockClaim(ctx context.Context, sender string, nonce uint64, asset string, ids []string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftTimeLockClaim", sender, nonce, o, map[string]any{"asset": asset, "ids": ids})
}

// DraftHTLCLock prepares a hash lock: amount base units of asset for recipient, claimable with
// the secret whose SHA-256 is hashLock until the block height expiryHeight, refundable to the
// sender once that expiry is final (the finalized height has reached it; see DraftHTLCRefund). The id of the lock is the draft's ID (also in EscrowIDs). Call CheckHTLCExpiry
// first.
func (c *IDChain) DraftHTLCLock(ctx context.Context, sender string, nonce uint64, asset, recipient, amount, hashLock string, expiryHeight uint32, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftHtlcLock", sender, nonce, o, map[string]any{
		"asset": asset, "recipient": recipient, "amount": amount, "hashLock": hashLock, "expiryHeight": expiryHeight,
	})
}

// DraftHTLCClaim prepares the recipient's claim of the lock lockID of asset with secret (64
// hexadecimal digits), which the claim makes public.
func (c *IDChain) DraftHTLCClaim(ctx context.Context, sender string, nonce uint64, asset, lockID, secret string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftHtlcClaim", sender, nonce, o, map[string]any{"asset": asset, "lockId": lockID, "secret": secret})
}

// DraftHTLCRefund prepares the sender's refund of the lock lockID of asset. The node takes a refund
// only once the lock's expiry is final: the finalized height (not the tip) has reached the
// expiry height, which is minutes after the tip passes it. Until the relay's lock read says
// IDLock.ExpiryFinal is true the node refuses the refund as htlc_not_expired, so read the lock
// first and call IDLock.CheckRefund (or IDLock.RefundOpen), which refuse an early refund with
// the problem "htlc-not-expired" before anything is signed. The draft itself cannot know the
// finalized height and is built whatever the lock says.
func (c *IDChain) DraftHTLCRefund(ctx context.Context, sender string, nonce uint64, asset, lockID string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftHtlcRefund", sender, nonce, o, map[string]any{"asset": asset, "lockId": lockID})
}

// DraftSwap prepares the taker's side of a swap: the sender carries the maker's signed offer. The
// maker cannot be the taker. Check the offer's expiry with CheckOfferExpiry and verify its
// signatures with IDSignedOffer.Verify first. The fee counts the offer's signatures too.
func (c *IDChain) DraftSwap(ctx context.Context, sender string, nonce uint64, offer *IDSignedOffer, o IDDraftOptions) (*IDDraft, error) {
	if offer == nil || offer.sdk != c.sdk {
		return nil, &Error{Code: "InvalidArgument", Message: "the offer must belong to this runtime"}
	}
	return c.draft(ctx, "idDraftSwap", sender, nonce, o, map[string]any{"offer": offer.handle})
}

// checkArgs are the arguments of the checks that read the network's rules: they need a valid
// sender and nonce and the same rule options as a draft.
func (c *IDChain) checkArgs(sender string, o IDDraftOptions) map[string]any {
	args := map[string]any{"chain": c.handle, "sender": sender, "nonce": "2", "options": map[string]any{"assets": o.Assets}}
	if len(o.Configuration) != 0 {
		args["configuration"] = o.Configuration
	}
	if len(o.NetworkFees) != 0 {
		args["networkFees"] = o.NetworkFees
	}
	if o.Offline != nil {
		args["offline"] = o.Offline
	}
	return args
}

// CheckTimeLockMinimum reports whether every entry is at least the network's minimum
// (timeLocks.minEntryWholeUnits whole units) for an asset of decimals decimals; the node judges
// this against the asset's record, so read the asset's decimals and call this before building a
// time-locked transfer. A refusal is BuildRefused with the problem "time-lock-entry-below-minimum"
// (details: amount and minimum, in base units). Nothing is checked where the milestone states no
// minimum.
func (c *IDChain) CheckTimeLockMinimum(ctx context.Context, sender string, decimals uint8, entries []IDTimeLockEntry, o IDDraftOptions) error {
	args := c.checkArgs(sender, o)
	args["decimals"], args["entries"] = decimals, entries
	return c.sdk.call(ctx, "idCheckTimeLockMinimum", args, nil)
}

// CheckHTLCExpiry reports whether a hash lock may expire at expiryHeight when the next block is at
// nextHeight: the node refuses an expiry fewer than htlc.minLockBlocks blocks away. A refusal is
// BuildRefused with the problem "htlc-expiry-too-soon" (details: expiry and earliest). Nothing is
// checked where the milestone states no minimum.
func (c *IDChain) CheckHTLCExpiry(ctx context.Context, sender string, nextHeight uint64, expiryHeight uint32, o IDDraftOptions) error {
	args := c.checkArgs(sender, o)
	args["nextHeight"], args["expiryHeight"] = strconv.FormatUint(nextHeight, 10), expiryHeight
	return c.sdk.call(ctx, "idCheckHtlcExpiry", args, nil)
}

// CheckOfferExpiry reports whether a swap offer has not expired when the next block is at
// nextHeight: the node takes a swap only below the offer's expiry height. A refusal is
// BuildRefused with the problem "offer-expired" (details: expiry and height). It does not see
// whether the offer was taken or cancelled: that is so once the maker's confirmed nonce is no
// longer the nonce in the offer (the node then refuses the swap with offer_nonce_mismatch).
func (c *IDChain) CheckOfferExpiry(ctx context.Context, nextHeight uint64, expiryHeight uint32) error {
	return c.sdk.call(ctx, "idCheckOfferExpiry", map[string]any{"nextHeight": strconv.FormatUint(nextHeight, 10), "expiryHeight": expiryHeight}, nil)
}

// NewHTLCSecret makes a random secret for a hash lock, as 64 hexadecimal digits. Keep it private
// until the claim; anyone who learns it can claim the lock.
func (s *SDK) NewHTLCSecret(ctx context.Context) (string, error) {
	var out string
	err := s.call(ctx, "idHtlcSecretNew", nil, &out)
	return out, err
}

// HTLCHashLock returns the hash lock of secret (64 hexadecimal digits): its SHA-256, as 64
// hexadecimal digits, which a lock names and a claim's secret must hash to.
func (s *SDK) HTLCHashLock(ctx context.Context, secret string) (string, error) {
	var out string
	err := s.call(ctx, "idHtlcHashLock", map[string]any{"secret": secret}, &out)
	return out, err
}

// refusedCodePoints are the code points the node's field rules (heartwood-core,
// packages/crypto/src/assets/fields.rs, REFUSED_CODE_POINTS) never allow in an asset name, as
// inclusive ranges: the C0 and C1 controls and DEL, every code point of Unicode 15.1's
// Default_Ignorable_Code_Point (the Hangul fillers U+115F, U+1160, U+3164 and U+FFA0, the
// zero-width characters, the joiners, the byte-order mark, the variation selectors, the tag
// characters), the line and paragraph separators, the interlinear annotation characters and the
// braille blank U+2800. They show nothing a person could read.
var refusedCodePoints = [...][2]rune{
	{0x0000, 0x001F}, {0x007F, 0x009F}, {0x00AD, 0x00AD}, {0x034F, 0x034F}, {0x061C, 0x061C},
	{0x115F, 0x1160}, {0x17B4, 0x17B5}, {0x180B, 0x180F}, {0x200B, 0x200F}, {0x2028, 0x2029},
	{0x202A, 0x202E}, {0x2060, 0x206F}, {0x2800, 0x2800}, {0x3164, 0x3164}, {0xFE00, 0xFE0F},
	{0xFEFF, 0xFEFF}, {0xFFA0, 0xFFA0}, {0xFFF0, 0xFFF8}, {0xFFF9, 0xFFFB}, {0x1BCA0, 0x1BCA3},
	{0x1D173, 0x1D17A}, {0xE0000, 0xE0FFF},
}

// spaceSeparators are the node's space separators (Unicode category Zs) other than U+0020
// (SPACE_SEPARATORS of the same file): no-break and wide spaces that show nothing either.
var spaceSeparators = [...]rune{
	0x00A0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009,
	0x200A, 0x202F, 0x205F, 0x3000,
}

// hasVisibleCharacter reports whether text holds a character that is not white space and not an
// invisible code point: something a person reads as a destination. The invisible code points are
// the node's own tables (refusedCodePoints and spaceSeparators, which hold U+200B, U+2800 and
// U+3164 among others), so the guard refuses what the node's field rules treat as blank and the
// same memos as sdk-rust's memo_names_a_destination. The chain itself reads no memo: this is the
// SDK's rule, not a consensus one.
func hasVisibleCharacter(text string) bool {
	for _, r := range text {
		if !isBlankCodePoint(r) {
			return true
		}
	}
	return false
}

// isBlankCodePoint reports whether r is white space or one of the node's invisible code points.
func isBlankCodePoint(r rune) bool {
	if unicode.IsSpace(r) || slices.Contains(spaceSeparators[:], r) {
		return true
	}
	for _, span := range refusedCodePoints {
		if r >= span[0] && r <= span[1] {
			return true
		}
	}
	return false
}

// buildRefused is the refusal of a builder, in the shape the module reports: BuildRefused with
// the named problem in the details.
func buildRefused(message, problem string) error {
	return buildRefusedWith(message, problem, nil)
}

// buildRefusedWith is buildRefused with more fields in the details (the problem comes first and
// wins over a field of the same name).
func buildRefusedWith(message, problem string, fields map[string]any) error {
	details := map[string]any{}
	for name, value := range fields {
		details[name] = value
	}
	details["problem"] = problem
	raw, err := json.Marshal(details)
	if err != nil {
		raw = []byte(`{"problem":"other"}`)
	}
	return &Error{Code: "BuildRefused", Message: message, Details: raw}
}
