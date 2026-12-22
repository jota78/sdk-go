package iceroot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"
)

// requireExpected refuses an expected set with a field left empty: an empty field would be left
// out of the call and not compared at all, so a server that forgot one would accept any value.
func requireExpected(expected SignInExpected) error {
	for _, field := range []struct{ name, value string }{
		{"origin", expected.Origin}, {"publicKey", expected.PublicKey}, {"address", expected.Address},
	} {
		if field.value == "" {
			details, _ := json.Marshal(map[string]string{"field": field.name})
			return &Error{Code: "InvalidArgument", Message: "the expected " + field.name + " is required", Details: details}
		}
	}
	return nil
}

// IDDevnet returns the profile of the IceRoot chain's own formats: ML-DSA-65 keys, Bech32m
// addresses and the sign-in message of version 2. No node is contacted. Load the chain's network
// description with LoadIDChain to use it. NewIDDevnet takes the indexer and the chain identity too.
func IDDevnet(relays ...string) Profile {
	return NewIDDevnet(IDDevnetOptions{Relays: relays})
}

// IDDevnetOptions are the options of NewIDDevnet.
type IDDevnetOptions struct {
	// Relays are the relay URLs including the API base path, such as http://127.0.0.1:4003/api.
	Relays []string
	// Indexer is the indexer URL; empty when there is none.
	Indexer string
	// ChainID is the chain id to pin, a decimal string; empty leaves it unpinned.
	ChainID string
	// GenesisHash is the genesis hash to pin, 64 lowercase hex digits; empty leaves it unpinned.
	GenesisHash string
}

// NewIDDevnet returns the profile of a local or private devnet in the IceRoot chain's own
// formats, with the chain identity and the indexer of o. The core checks the profile when it reads
// it, so a relay URL, a chain id or a genesis hash of the wrong form is InvalidProfile on first
// use, not here.
func NewIDDevnet(o IDDevnetOptions) Profile {
	relays := o.Relays
	if relays == nil {
		relays = []string{}
	}
	return Profile{
		ID: "id-devnet", Backend: "iceroot", KeyScheme: "slip10-mldsa65", CoinType: 1,
		API:   Endpoints{Relays: relays, Indexer: o.Indexer},
		Chain: ChainIdentity{ChainID: o.ChainID, GenesisHash: o.GenesisHash},
	}
}

// IDChain is a network description read strictly and checked against its profile. Release it
// when done.
type IDChain struct {
	// Name is the network's name, which a sign-in message of version 2 states.
	Name string `json:"name"`
	// ChainID is the chain id as a decimal string.
	ChainID string `json:"chainId"`
	// GenesisHash is the genesis hash as hex, when the description states it.
	GenesisHash string `json:"genesisHash"`
	// Hrp is the address prefix, "tice" on a test network and "ice" on the main network.
	Hrp     string `json:"hrp"`
	profile Profile
	handle  uint32
	sdk     *SDK
}

// LoadIDChain reads the network description network (the network.json text) for p, an IceRoot
// profile such as IDDevnet. A malformed description is InvalidNetwork; a chain that is not the
// one p pins is ChainMismatch. A chain id or genesis hash that p leaves unpinned is pinned to the
// description's, for the relays and the finality sessions opened on the chain.
func (s *SDK) LoadIDChain(ctx context.Context, p Profile, network json.RawMessage) (*IDChain, error) {
	if err := checkNetworkObject(network); err != nil {
		return nil, err
	}
	var out struct {
		Handle  uint32  `json:"handle"`
		Summary IDChain `json:"summary"`
	}
	if err := s.call(ctx, "idChainLoad", map[string]any{"profile": p, "network": network}, &out); err != nil {
		return nil, err
	}
	chain := out.Summary
	// The chain the description names is the chain the profile is held to from here on: a profile
	// that pinned only the chain id (or nothing) takes the identity of the network file it was just
	// checked against, so that the relays opened on this chain are held to the genesis too, and not
	// to whatever the first relay says.
	if p.Chain.ChainID == "" {
		p.Chain.ChainID = chain.ChainID
	}
	if p.Chain.GenesisHash == "" {
		p.Chain.GenesisHash = chain.GenesisHash
	}
	chain.profile, chain.handle, chain.sdk = p, out.Handle, s
	return &chain, nil
}

// Release forgets the chain. Accounts made on it stay usable on another chain.
func (c *IDChain) Release(ctx context.Context) error {
	return c.sdk.call(ctx, "idChainRelease", map[string]any{"chain": c.handle}, nil)
}

// IDAccount holds an ML-DSA-65 key in one SDK instance. Public metadata remains usable after
// Release. Secret key bytes are never returned. Do not copy an IDAccount; share its pointer.
type IDAccount struct {
	// Address is the account's Bech32m address with the chain's prefix.
	Address string `json:"address"`
	// PublicKey is the ML-DSA-65 public key (1,952 bytes) as hex.
	PublicKey string `json:"publicKey"`
	// Path is the derivation path of a key from a recovery phrase; empty for a key from a seed.
	Path   string `json:"path"`
	handle uint32
	sdk    *SDK
}

func (s *SDK) idAccount(ctx context.Context, op string, args map[string]any) (*IDAccount, error) {
	var out struct {
		IDAccount
		Handle uint32 `json:"handle"`
	}
	if err := s.call(ctx, op, args, &out); err != nil {
		return nil, err
	}
	account := out.IDAccount
	account.handle, account.sdk = out.Handle, s
	return &account, nil
}

// IDAccountFromPhrase derives the account at o of an 18, 21 or 24 word phrase on chain.
//
// A Go string cannot be overwritten, so the phrase and the passphrase passed here stay in memory
// until the garbage collector reuses them. A wallet should hold the phrase elsewhere, as bytes,
// and use IDAccountFromPhraseBytes, which wipes the bytes it is given. The phrase is sent as JSON
// text, which the module's parser may copy into a buffer it frees without wiping when the text has
// an escape (a line break, a tab); the passphrase is sent as bytes in either case.
func (s *SDK) IDAccountFromPhrase(ctx context.Context, chain *IDChain, phrase string, o AccountOptions) (*IDAccount, error) {
	passphrase := []byte(o.Passphrase)
	defer clear(passphrase)
	return s.idAccount(ctx, "idKeyPhrase", map[string]any{"profile": chain.profile, "hrp": chain.Hrp, "phrase": phrase, "account": o.Account, "index": o.Index, "passphraseHex": secret(passphrase)})
}

// IDAccountFromPhraseBytes is IDAccountFromPhrase for a phrase held as UTF-8 bytes. The slice is
// overwritten with zeros on return, whatever the outcome, and no Go string is made of it.
func (s *SDK) IDAccountFromPhraseBytes(ctx context.Context, chain *IDChain, phrase []byte, o AccountOptions) (*IDAccount, error) {
	defer clear(phrase)
	passphrase := []byte(o.Passphrase)
	defer clear(passphrase)
	return s.idAccount(ctx, "idKeyPhrase", map[string]any{"profile": chain.profile, "hrp": chain.Hrp, "phraseHex": secret(phrase), "account": o.Account, "index": o.Index, "passphraseHex": secret(passphrase)})
}

// IDAddressPool derives the addresses at indexes o.Index to o.Index+count-1 of a recovery phrase
// on chain, one key at a time: each key is released at once, and only its address is kept. It
// contacts no node. As for IDAccountFromPhrase, the phrase is a Go string and cannot be wiped.
func (s *SDK) IDAddressPool(ctx context.Context, chain *IDChain, phrase string, o AccountOptions, count uint32) ([]string, error) {
	if count > 10000 || uint64(o.Index)+uint64(count) > 1<<31 {
		return nil, &Error{Code: "InvalidPath", Message: "address pool exceeds index or batch limit"}
	}
	out := make([]string, 0, count)
	for i := uint32(0); i < count; i++ {
		opts := o
		opts.Index += i
		a, err := s.IDAccountFromPhrase(ctx, chain, phrase, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, a.Address)
		if err = a.Release(context.Background()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// IDAccountFromSeed makes the key of a 32-byte seed (a validator's or a second key). The slice is
// overwritten with zeros on return, whatever the outcome.
func (s *SDK) IDAccountFromSeed(ctx context.Context, chain *IDChain, seed []byte) (*IDAccount, error) {
	defer clear(seed)
	return s.idAccount(ctx, "idKeySeed", map[string]any{"hrp": chain.Hrp, "seed": secret(seed)})
}

// Release wipes the secret key. Signing afterwards fails with KeyReleased.
func (a *IDAccount) Release(ctx context.Context) error {
	return a.sdk.call(ctx, "idKeyRelease", map[string]any{"key": a.handle}, nil)
}

// SignMessage signs UTF-8 text on chain with ML-DSA-65 over the off-chain message tag, the chain
// id, the genesis hash and the SHA-256 of the text. It refuses with InvalidArgument other bytes,
// an ownership proof's or an account link's text, and any text that parses as a sign-in message,
// of version 1 or version 2, whatever its origin, account, network or time. Sign a website's
// sign-in message with SignSignIn.
func (a *IDAccount) SignMessage(ctx context.Context, chain *IDChain, message []byte) (MessageSignature, error) {
	var out MessageSignature
	err := a.sdk.call(ctx, "idSignMessage", map[string]any{"key": a.handle, "chain": chain.handle, "message": hex.EncodeToString(message)}, &out)
	return out, err
}

// SignSignIn signs a website's sign-in message of version 2 for the page of origin, as the browser
// reports it, at now. The message is first checked against that origin, this account's public key
// and address, the chain's network name and the times it names, and signed only when every check
// passes; a refusal is InvalidSignIn with its reason in the details.
func (a *IDAccount) SignSignIn(ctx context.Context, chain *IDChain, message, origin string, now time.Time) (MessageSignature, error) {
	var out MessageSignature
	err := a.sdk.call(ctx, "idSignInSign", map[string]any{"key": a.handle, "chain": chain.handle, "message": message, "origin": origin, "now": now.UnixMilli()}, &out)
	return out, err
}

// BuildSignIn is the thirteen-line sign-in message of request on chain, for a website's server.
func (c *IDChain) BuildSignIn(ctx context.Context, request SignInRequest) (string, error) {
	var out string
	err := c.sdk.call(ctx, "idSignInBuild", map[string]any{"chain": c.handle, "request": request}, &out)
	return out, err
}

// ParseSignIn returns the fields of the sign-in message after every check, at now: the fixed
// lines, a secure origin with URI its /login, the chain's network name, the forms of the key,
// address and nonce, that the address is the key's on this chain, the fields of expected and the
// times. Every field of expected must be set: an empty one is InvalidArgument, with its name in
// the details, and no call is made. A refusal of the message is InvalidSignIn with its reason.
func (c *IDChain) ParseSignIn(ctx context.Context, message string, expected SignInExpected, now time.Time) (json.RawMessage, error) {
	if err := requireExpected(expected); err != nil {
		return nil, err
	}
	var out json.RawMessage
	err := c.sdk.call(ctx, "idSignInParse", map[string]any{"chain": c.handle, "message": message, "expected": expected, "now": now.UnixMilli()}, &out)
	return out, err
}

// VerifySignIn is what a website's server runs on a signed message: the checks of ParseSignIn,
// then the signature (hex) by the key the message names. The caller compares the returned
// nonce with the one it issued. As in ParseSignIn, an empty field of expected is InvalidArgument.
func (c *IDChain) VerifySignIn(ctx context.Context, message string, expected SignInExpected, now time.Time, signature string) (json.RawMessage, error) {
	if err := requireExpected(expected); err != nil {
		return nil, err
	}
	var out json.RawMessage
	err := c.sdk.call(ctx, "idSignInVerify", map[string]any{"chain": c.handle, "message": message, "expected": expected, "now": now.UnixMilli(), "signature": signature}, &out)
	return out, err
}

// VerifyMessage reports whether signature is the message signature of message by its public key
// on this chain. A key or signature of the wrong form, and another chain's signature, are false.
func (c *IDChain) VerifyMessage(ctx context.Context, message []byte, signature MessageSignature) (bool, error) {
	var out bool
	err := c.sdk.call(ctx, "idVerifyMessage", map[string]any{"chain": c.handle, "message": hex.EncodeToString(message), "publicKey": signature.PublicKey, "signature": signature.Signature}, &out)
	return out, err
}
