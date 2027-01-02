package iceroot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

func (c *IDChain) holdKey(account *IDAccount) (uint32, error) {
	if account == nil || account.sdk != c.sdk {
		return 0, &Error{Code: "KeyReleased", Message: "the key must belong to this runtime"}
	}
	return account.handle, nil
}

// IDProvenKey is a public key (1,952 bytes, hexadecimal) with its proof of possession (3,309
// bytes, hexadecimal) for one slot, made with ProveKey, possibly on another device. The proof is
// bound to the sender, the nonce and the chain of the transaction it goes into.
type IDProvenKey struct {
	PublicKey string `json:"publicKey"`
	Proof     string `json:"proof"`
}

// IDNewKey is a key a key operation introduces: an *IDAccount held in the same runtime as the draft
// (the module makes the proof of possession inside) or an IDProvenKey made elsewhere.
type IDNewKey interface {
	keyArgument(c *IDChain) (any, error)
}

func (a *IDAccount) keyArgument(c *IDChain) (any, error) { return c.holdKey(a) }

func (p IDProvenKey) keyArgument(*IDChain) (any, error) { return p, nil }

func (c *IDChain) newKey(k IDNewKey) (any, error) {
	if k == nil {
		return nil, &Error{Code: "KeyReleased", Message: "the key must belong to this runtime"}
	}
	return k.keyArgument(c)
}

// ProveKey makes the proof of possession of account's key for the slot role ("account", "second",
// "consensus" or "node"), bound to sender, nonce and the chain, as a transaction that introduces
// the key needs it. Pass the result to the draft of the key operation on another device, with the
// same sender and nonce.
func (c *IDChain) ProveKey(ctx context.Context, sender string, nonce uint64, role string, account *IDAccount) (IDProvenKey, error) {
	key, err := c.holdKey(account)
	if err != nil {
		return IDProvenKey{}, err
	}
	args := c.checkArgs(sender, IDDraftOptions{})
	args["nonce"], args["role"], args["key"] = strconv.FormatUint(nonce, 10), role, key
	var out IDProvenKey
	err = c.sdk.call(ctx, "idKeyProve", args, &out)
	return out, err
}

// DraftSecondKeyRegister prepares the registration of second as the account's second key, with
// its proof of possession made inside the module. From the next transaction on, every transaction
// of the account needs both keys' signatures (members 0 and 1). Make the second key with
// IDAccountFromSeed.
func (c *IDChain) DraftSecondKeyRegister(ctx context.Context, sender string, nonce uint64, second IDNewKey, o IDDraftOptions) (*IDDraft, error) {
	key, err := c.newKey(second)
	if err != nil {
		return nil, err
	}
	return c.draft(ctx, "idDraftSecondKeyRegister", sender, nonce, o, map[string]any{"secondKey": key})
}

// DraftKeyRotate prepares the replacement of the account's "account" key or its "second" key by
// newKey, with its proof of possession made inside the module. The old key and the second key (if
// any) sign. Afterwards the account's address is unchanged and the new key signs for it: build the
// next transaction with PlanSigners.
func (c *IDChain) DraftKeyRotate(ctx context.Context, sender string, nonce uint64, target string, newKey IDNewKey, o IDDraftOptions) (*IDDraft, error) {
	key, err := c.newKey(newKey)
	if err != nil {
		return nil, err
	}
	return c.draft(ctx, "idDraftKeyRotate", sender, nonce, o, map[string]any{"target": target, "newKey": key})
}

// DraftMultisigRegister prepares the conversion of the account to threshold of the members, a
// list of 2 to 5 public keys in hexadecimal text whose order is the member numbering.
func (c *IDChain) DraftMultisigRegister(ctx context.Context, sender string, nonce uint64, threshold uint8, members []string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftMultisigRegister", sender, nonce, o, map[string]any{"threshold": threshold, "members": members})
}

// DraftShareDeclare prepares a validator's reward-sharing terms: shareBasisPoints (0 to 10,000),
// intervalDays (1 or 7), paid from the address payout. A validator's own operation.
func (c *IDChain) DraftShareDeclare(ctx context.Context, sender string, nonce uint64, shareBasisPoints uint16, intervalDays uint8, payout string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftShareDeclare", sender, nonce, o, map[string]any{
		"shareBasisPoints": shareBasisPoints, "intervalDays": intervalDays, "payout": payout,
	})
}

// DraftValidatorRegister prepares a validator's registration with its consensus and node keys
// (made with IDAccountFromSeed), each with its proof of possession made inside the module. name
// is the name to register with the validator, or empty for an account that holds one already.
func (c *IDChain) DraftValidatorRegister(ctx context.Context, sender string, nonce uint64, name string, consensus, node IDNewKey, o IDDraftOptions) (*IDDraft, error) {
	consensusKey, err := c.newKey(consensus)
	if err != nil {
		return nil, err
	}
	nodeKey, err := c.newKey(node)
	if err != nil {
		return nil, err
	}
	args := map[string]any{"consensusKey": consensusKey, "nodeKey": nodeKey}
	if name != "" {
		args["name"] = name
	}
	return c.draft(ctx, "idDraftValidatorRegister", sender, nonce, o, args)
}

// DraftValidatorUpdate prepares the replacement of a validator's "consensus" or "node" key by
// newKey, with its proof of possession made inside the module.
func (c *IDChain) DraftValidatorUpdate(ctx context.Context, sender string, nonce uint64, slot string, newKey IDNewKey, o IDDraftOptions) (*IDDraft, error) {
	key, err := c.newKey(newKey)
	if err != nil {
		return nil, err
	}
	return c.draft(ctx, "idDraftValidatorUpdate", sender, nonce, o, map[string]any{"slot": slot, "newKey": key})
}

// DraftValidatorResign prepares a validator's resignation: ResignTemporary, ResignPermanent or
// ResignRevoke. Its fee floor is 0.
func (c *IDChain) DraftValidatorResign(ctx context.Context, sender string, nonce uint64, kind string, o IDDraftOptions) (*IDDraft, error) {
	return c.draft(ctx, "idDraftValidatorResign", sender, nonce, o, map[string]any{"kind": kind})
}

// IDSignerPlan says which held keys sign for an account and who the sender is, from the account's
// record on chain. An account is not always signed by the key its address came from: after a key
// rotation the account key is another key, with a second key every transaction needs both keys,
// and a multisig account needs a threshold of its members.
type IDSignerPlan struct {
	// Address is the account's address, the sender of its transactions: the address the record was
	// read under, which is not the address of the key that signs once the account key was rotated.
	Address string
	// State is the state of the account's record: "none", "key", "key_and_second" or "multisig".
	State string
	// Members are the member numbers that sign, in increasing order.
	Members []int
	// Signers are the members with the held keys that sign them.
	Signers []IDSigner
}

// Options returns o with the plan's members as the signers of the draft (the account key alone,
// member 0, is the default).
func (p IDSignerPlan) Options(o IDDraftOptions) IDDraftOptions {
	if len(p.Members) == 1 && p.Members[0] == 0 {
		o.Signers = nil
		return o
	}
	o.Signers = append([]int(nil), p.Members...)
	return o
}

// PlanSigners matches the keys held with the record of an account: details is the relay's
// accountDetails answer (the decoded answer of IDRelay.Read, or the node's own body). It refuses
// as BuildRefused, problem "missing-signers", when the keys held are not the ones the record names,
// so that no transaction the node would refuse as witness_members is built. The record is the
// confirmed one: after a key operation read it again once the operation is confirmed.
//
// Read the record under the account's own address: the address it was opened with, which never
// changes. After KEY_ROTATE of the account key the new key has an address of its own, and that is
// NOT an account: AccountDetails for it answers "does not exist", the SDK takes the transaction
// for the first of a new account, carries the key with it and the node refuses it as key_in_use.
// A wallet keeps the account's address beside its keys and passes that address to AccountDetails,
// to the drafts (plan.Address) and to every later read; it never derives the address again from
// the key that signs.
//
//	_, raw, _ := relay.AccountDetails(ctx, transport, accountAddress) // the original address
//	plan, _ := chain.PlanSigners(ctx, raw, accountKey, secondKey)
//	draft, _ := chain.DraftTransfer(ctx, plan.Address, nonce, outputs, plan.Options(opts))
//	tx, _ := draft.Sign(ctx, plan.Signers...)
func (c *IDChain) PlanSigners(ctx context.Context, details json.RawMessage, keys ...*IDAccount) (IDSignerPlan, error) {
	handles := make([]uint32, 0, len(keys))
	byHandle := make(map[uint32]*IDAccount, len(keys))
	for _, key := range keys {
		handle, err := c.holdKey(key)
		if err != nil {
			return IDSignerPlan{}, err
		}
		handles = append(handles, handle)
		byHandle[handle] = key
	}
	var out struct {
		Address string `json:"address"`
		State   string `json:"state"`
		Members []struct {
			Member int    `json:"member"`
			Key    uint32 `json:"key"`
		} `json:"members"`
	}
	if err := c.sdk.call(ctx, "idAccountSigner", map[string]any{"chain": c.handle, "details": details, "keys": handles}, &out); err != nil {
		return IDSignerPlan{}, err
	}
	plan := IDSignerPlan{Address: out.Address, State: out.State}
	for _, member := range out.Members {
		plan.Members = append(plan.Members, member.Member)
		plan.Signers = append(plan.Signers, IDSigner{Member: uint8(member.Member), Account: byHandle[member.Key]})
	}
	return plan, nil
}

// VerifyTransaction decodes the signed transaction bytes and verifies every witness entry with the
// keys given as signers (member and key), and the proof of possession of every key the operation
// introduces. The members present must be exactly the ones given. A failure is InvalidSignature.
// configuration is the relay's /network/configuration body, or nil to read the transaction with
// every switch of the asset release on. It is the check that a transaction made on another device
// is the one its keys signed, before it is submitted. Never pass a history row's Unsigned
// bytes here. Use VerifyNodeTransaction when the source is a node answer.
func (c *IDChain) VerifyTransaction(ctx context.Context, signed []byte, configuration json.RawMessage, signers ...IDSigner) error {
	keys, err := signingKeys(c.sdk, signers)
	if err != nil {
		return err
	}
	args := map[string]any{"chain": c.handle, "bytes": hex.EncodeToString(signed), "signers": keys}
	if len(configuration) != 0 {
		args["configuration"] = configuration
	}
	return c.sdk.call(ctx, "idTransactionVerify", args, nil)
}

// VerifyNodeTransaction checks the transaction ID before verifying the signed bytes with VerifyTransaction.
// A sealed transaction has no witness to check and returns SealedTransaction.
func (c *IDChain) VerifyNodeTransaction(ctx context.Context, transaction IDNodeTransaction, configuration json.RawMessage, signers ...IDSigner) error {
	_, raw, err := c.decodeNodeTransaction(ctx, transaction, configuration)
	if err != nil {
		return err
	}
	return c.VerifyTransaction(ctx, raw, configuration, signers...)
}
