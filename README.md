![IceRoot SDK for Go](banner.png)

# IceRoot SDK for Go

Pure-Go SDK for **IceRoot**, a post-quantum Layer 1 blockchain for digital asset continuity using **ML-DSA-65 (FIPS 204)** signatures, **Bech32m** (`ice` / `tice`) addresses, **QDPoS** validator voting, and **Seedbed** fixed-supply native assets.

Derive keys, build and sign wallet transactions, sign messages and v2 sign-in payloads, encrypt recovery phrases in keystores, evaluate votes, and wait on BFT finality from Go using an embedded WebAssembly core (`wazero`), with **no cgo, Rust toolchain, or native libraries** required at runtime.

[Website](https://iceroot.com) · [Docs](https://docs.iceroot.com) · [Explorer](https://scan.iceroot.com) · [Downloads](https://iceroot.com/downloads) · [Whitepaper](https://docs.iceroot.com/reference/whitepaper/) · [Telegram](https://t.me/monolabs_org) · [Support](https://iceroot.com/support)

**Guides:** [SDK docs](https://docs.iceroot.com/developers/sdk/) · [Transport & finality](docs/transport.md) · [Memory & secret handling](docs/memory.md) · [Development](docs/development.md) · [Measurements](docs/measurements.md)

> **Status:** Active pre-1.0 Go SDK (install from `prod` or pin a commit). Speaks the IceRoot chain's native formats: ML-DSA-65 keys derived from a recovery phrase or 32-byte seed, Bech32m addresses (`tice` on test networks, `ice` on mainnet), v2 sign-in messages, wallet transactions, relay transport, and finality polling.
>
> The public testnet is live. See the [current block height](https://scan.iceroot.com/?net=testnet) and the latest [Heartwood Core release, v0.2.1-testnet.1](https://github.com/iceroot-network/heartwood-core/releases/tag/v0.2.1-testnet.1). Use `NewIDDevnet` to connect to `https://api-testnet.iceroot.com/api` (`chain_id: 17668`, `tice`, `genesis_hash: 355df584875be7a1f2d5c581afc3e6cb161e70fc9ea114922336139c16a9f454`). Mainnet remains inactive until launch. Use `Capabilities` to inspect what a profile supports.

---

## Install

Requires **Go 1.26 or later**. No cgo, Rust installation, or native shared library is needed. Install from `prod` (or pin a commit with `@<commit>`):

```sh
go get github.com/iceroot-network/sdk-go@prod
```

---

## Quickstart

Derive ten offline addresses from an existing recovery phrase using a chain description (`network.json`). Supply `ICEROOT_PHRASE` from a secure input source and `ICEROOT_NETWORK` as the path to `network.json`:

```go
package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/iceroot-network/sdk-go"
)

func run() (err error) {
	ctx := context.Background()
	phrase := os.Getenv("ICEROOT_PHRASE")
	if phrase == "" {
		return fmt.Errorf("set ICEROOT_PHRASE to an existing recovery phrase")
	}
	network, err := os.ReadFile(os.Getenv("ICEROOT_NETWORK"))
	if err != nil {
		return err
	}
	core, err := sdk.New(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := core.Close(ctx); err == nil {
			err = closeErr
		}
	}()
	chain, err := core.LoadIDChain(ctx, sdk.IDDevnet(), network)
	if err != nil {
		return err
	}
	defer chain.Release(ctx)
	addresses, err := core.IDAddressPool(ctx, chain, phrase, sdk.AccountOptions{}, 10)
	if err != nil {
		return err
	}
	_, err = fmt.Println(addresses)
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
```

---

## API Tour

### Runtime & Concurrency

`New`, `Close`: isolated WebAssembly runtime instance. Calls on one instance are serialized and goroutine-safe; create separate instances for parallel signing. A cancelled or trapped call closes its instance.

### Profiles & Chains

- `NetworkPresets()["devnet"].Profile()`: DNS profile for chain `27668` (`tice` prefix), targeting `https://api-devnet.iceroot.com/api` and indexer `https://api-devnet.iceroot.com/indexer/api`.
- For the [public testnet](https://scan.iceroot.com/?net=testnet) (`chain_id: 17668`, `tice`, `genesis_hash: 355df584875be7a1f2d5c581afc3e6cb161e70fc9ea114922336139c16a9f454`), use `NetworkPresets()["testnet"].Profile()`, which pins that identity and targets relay `https://api-testnet.iceroot.com/api` and indexer `https://api-testnet.iceroot.com/indexer/api`. The built-in mainnet preset (`7668`, `ice`) returns `InvalidProfile` until launch.
- `IDDevnet`, `NewIDDevnet`: local or private devnet profile with relays, optional indexer, and pinned chain ID and genesis hash.
- `SDK.LoadIDChain`: strictly parses `network.json` and validates against the profile (`ChainMismatch` or `InvalidNetwork` on error). Release `IDChain` when finished. Use `Capabilities` to check supported network features.

### Recovery Phrases & Accounts

`GeneratePhrase`, `CheckPhrase`, `IDAccountFromPhrase`, `IDAccountFromPhraseBytes`, `IDAccountFromSeed`, `IDAddressPool`:

- New accounts use 24-word recovery phrases; imports accept 18, 21, or 24 words at derivation path `m/44'/1'/account'/0'/index'`. Validator, second, and multisig member keys derive from a 32-byte seed.
- Secret keys stay inside the WebAssembly module: Go receives only the address, public key, and path, and signs via `IDAccount`. Call `Release` when done to wipe key memory. It works with a context that has ended too, so a deferred `Release` in a request that ran into its time limit still wipes the key. Byte-slice helpers wipe caller buffers after use, so give each call a slice of its own: a seed or a new password that an earlier call has wiped is refused (`InvalidSeed`, `InvalidPassword`, both with the reason `wiped`).

### Keystores

`EncryptKeystore`, `IDAccountFromKeystore`, `ChangeKeystorePassword`, `ReencryptKeystore`, `InspectKeystore`, `ArmorKeystore`, `DearmorKeystore`:

- Shared Argon2id + XChaCha20-Poly1305 encrypted recovery format. Opening a keystore derives `IDAccount` directly inside the module so phrases never cross into Go memory, and password byte slices are wiped after use.
- `IDAccountFromKeystore`, `ChangeKeystorePassword`, and `ReencryptKeystore` enforce a `maxMemoryKib uint32` ceiling (`ParamsOutOfRange` rejected before key derivation; clamped to `[19_456, 524_288]` KiB, so `0` enforces the tightest bound rather than unlimited).

### Messages & Sign-In

`IDAccount.SignMessage`, `IDChain.VerifyMessage`, `IDChain.BuildSignIn`, `IDChain.ParseSignIn`, `IDChain.VerifySignIn`, `IDAccount.SignSignIn`:

- ML-DSA-65 over the off-chain message tag, chain ID, genesis hash, and SHA-256 of UTF-8 text, preventing cross-chain or transaction replay.
- `SignMessage` refuses ownership proofs, account links, and v1/v2 sign-in payloads (`InvalidArgument`).
- `SignSignIn` validates origin, public key, address, network, and timestamps (`InvalidSignIn` with `details.reason`: `format`, `field`, `origin`, `network`, `identity`, `mismatch`, or `expired`). `ParseSignIn` and `VerifySignIn` require non-empty expected `Origin`, `PublicKey`, and `Address`.

### Wallet Transactions

Every transaction type a user signs has a draft method on `IDChain`. The Go SDK carries all of them, including the validator operations, which are the desktop wallets' (the mobile and browser SDKs leave the validator operations out; an application on those platforms simply does not call them).

| Method on `IDChain` | Operation |
| --- | --- |
| `DraftTransfer` | Send ROOT to 1 to 256 recipients |
| `DraftAssetTransfer` | Send a native asset to 1 to 256 recipients (fee paid in ROOT) |
| `DraftBurn`, `DraftBurnAsset` | Burn ROOT, or an amount of a native asset |
| `DraftVote` | Set validator vote weights in basis points, or withdraw a vote with an empty list |
| `DraftNameRegister`, `DraftNameAuthorization`, `DraftNameClaim` | Register an account name; grant a claimant permission to claim it; claim it with the holder's signed authorization |
| `DraftSecondKeyRegister` | Add a second key (afterwards every transaction needs both keys) |
| `DraftKeyRotate` | Replace the account key or the second key |
| `DraftMultisigRegister` | Make the account a multisig account (2 to 5 member keys, a threshold) |
| `DraftShareDeclare` | Declare the share of rewards paid out and its interval |
| `DraftValidatorRegister`, `DraftValidatorUpdate`, `DraftValidatorResign` | Register a validator (consensus and node keys), replace one of its keys, resign (`ResignTemporary`, `ResignPermanent`) or revoke a temporary resignation (`ResignRevoke`) |
| `DraftAssetCreate`, `DraftAssetMetadataUpdate` | Create a native asset (its id is in `IDDraft.CreatedAsset` before anyone signs); set or remove its metadata pointer |
| `DraftAuthorityPropose`, `DraftAuthorityAccept`, `DraftAuthorityCancel`, `DraftAuthorityRenounce` | Move or give up an asset's authority |
| `DraftAssetExit` | Take an asset out of the chain; the memo names the destination and may not be empty or show nothing (white space or invisible characters such as U+200B, U+2800 and U+3164, by the node's own tables: refused as `exit-needs-memo`) |
| `DraftTimeLockTransfer`, `DraftTimeLockClaim` | Pay entries that unlock at a slot (the ids of the locks are in `IDDraft.EscrowIDs`; the earliest slot is `IDRelay.TimeLockWindow`); claim unlocked ones |
| `DraftHTLCLock`, `DraftHTLCClaim`, `DraftHTLCRefund` | Open a hash lock with an expiry height, claim it with the secret, refund it once its expiry is final: the finalized height, not the tip, must have reached the expiry height, so read the lock and call `IDLock.CheckRefund` first (`SDK.NewHTLCSecret`, `SDK.HTLCHashLock`) |
| `DraftOffer`, `DraftSwap` | Sign an offer (an asset for an asset), and carry another's offer in a swap |

Amounts are decimal strings in base units. Memos (`IDDraftOptions.Memo`) and asset names (`IDAssetSpec.Name`) must be valid UTF-8 text; non-UTF-8 bytes are refused with `InvalidArgument` before anything is encoded or signed. Wherever a draft or an offer asks for an asset, the id is 64 lowercase hexadecimal digits, and the string `"ROOT"` (`iceroot.ROOT`, `iceroot.AssetID`) names ROOT, whose id is 64 zeros; `DraftAssetExit` never takes ROOT. Inspect `IDDraft.Preview` before calling `Sign` (or `Witness` on each device and `Attach` for separately collected witnesses), submit through `IDRelay.Submit`, and release every draft after use. For name claims, sign the authorization with `SignNameAuthorization` and pass the returned fields with holder nonce and next block height to `DraftNameClaim`.

- **Rules and fees.** Pass the relay's configuration and network fees in `IDDraftOptions` (`IDRelay.DraftOptions` reads both fresh from the relay) so that drafts follow the milestone in force: an operation whose switch is off is refused as the node refuses it (`BuildRefused`), and the fee is held to the floor. Without a relay answer, set `IDDraftOptions.Offline` (`IDOfflineRules`: asset fees, assets, time locks, hash locks, swaps, and the limits) for the rules of the asset release; nothing set means the first milestone, where none of its operations is in force. `CheckTimeLockMinimum`, `CheckHTLCExpiry` and `CheckOfferExpiry` apply the network's limits before anything is built. On the public testnet all four switches are on from height 1.
- **Keys a transaction introduces.** `DraftSecondKeyRegister`, `DraftKeyRotate`, `DraftValidatorRegister` and `DraftValidatorUpdate` take an `IDNewKey`: an `*IDAccount` held in the same runtime (the module makes the proof of possession), or an `IDProvenKey` that `IDChain.ProveKey` made on the key's own device for the same sender and nonce.
- **Who signs.** `IDChain.PlanSigners(details, keys...)` reads the account's record (the relay's `accountDetails` answer) and says which held keys sign: the account key, after a rotation the new key under the old address (read the record under the account's own address, never under the address of a rotated-in key, which is no account), both keys with a second key, a threshold of members for a multisig account. It refuses as `BuildRefused` (`missing-signers`) when the keys held are not enough, before a transaction the node would refuse is built. `IDSignerPlan.Options` sets the draft's signers. `IDChain.VerifyTransaction` checks every witness of signed bytes, and every proof of possession, against the keys that should have made them.
- **Time locks.** The node judges a time-locked transfer at the last slot of the round the pool is in, not at the next block's slot: an entry must unlock after the end of the current round (53 slots, 424 seconds, on the public networks), or the node refuses it as `unlock_not_in_future`. `IDRelay.TimeLockWindow(ctx, transport, time.Now())` reads the current configuration and status and gives an `IDTimeLockWindow`: `EarliestUnlockSlot`, `SafeUnlockSlot` (one round later, for a signature that comes later), `UnlockSlotAt(time, safe)` to turn "unlock in an hour" into a slot, `SlotTime` and `Check(entries)` (`BuildRefused`, problem `unlock-not-in-future`). `NewTimeLockWindow` computes the same from numbers you hold. `CheckTimeLockMinimum` checks the per-entry minimum separately. `IDRelay.AccountLocks` lists the incoming locks to claim.
- **Hash locks.** A lock's sender refunds it only once its expiry is final, which is when the relay's lock read (`IDRelay.Lock`) says `expiry_final` is true (`IDLock.ExpiryFinal`): the finalized height, not the tip, must have reached the expiry height, so a refund tried the moment the tip passes it is refused by the node as `htlc_not_expired`. `IDLock.CheckRefund` refuses an early refund before anything is signed, as `BuildRefused` with the problem `htlc-not-expired` (and `escrow-kind-mismatch` for a lock that is not a hash lock, `escrow-entry-not-found` for one already closed); `IDLock.RefundOpen` answers the same as a boolean for a button.
- **Refusals by name.** A builder's refusal is `BuildRefused` with a `problem` in its details (read it with `json.Unmarshal` of `Error.Details`), spelled as in sdk-rust: `exit-needs-memo`, `root-cannot-exit`, `htlc-expiry-too-soon`, `offer-expired`, `offer-maker`, `time-lock-entry-below-minimum`, `burn-below-minimum`, `not-in-force`, `missing-signers`, `witness-members`, `swap-self-trade`, `offer-file:<code>` and the others of sdk-rust's table, plus the two the Go layer adds in the node's own spelling: `unlock-not-in-future` and `htlc-not-expired`. A refusal of a later module is `other`.
- **Swaps.** An offer binds to the maker's confirmed nonce `N` (`IDOfferTerms.MakerNonce`), not `N+1`. The maker signs it (`IDOffer.Sign`, or `Witness` and `Attach` for several devices), shares the file (`IDSignedOffer.File`), and the taker reads it (`ReadOffer`, `ReadOfferBytes`), reviews its preview and carries it in `DraftSwap`. Reading or verifying an offer whose carried public key does not hash to the maker is refused with `BuildRefused` (`problem: "offer-maker"`). `IDChain.SwapOffer` reads the offer back out of a swap's bytes.
- **Relay reads.** `IDChain.ConnectRelay(transport)` holds the relay's configuration and gives `IDRelay`: `AccountDetails` (the confirmed and the pool nonce, the account's record), `AccountLocks`, `Lock`, `Submit`, and `Read` and `Raw` for any other operation of the node's API. Paged reads accept `IDPage` (or a `page` map with optional `offset` and `limit`, defaulting omitted fields to `0` and `100` in the core). Typed answer structs (`IDNetworkStatus`, `IDReceivedAnswer`, `IDValidatorAnswer`, `IDValidatorPage`, `IDRoundAnswer`, `IDValidatorRounds`, `IDValidatorSnapshotAnswer`, `IDIndexerStatus`) preserve extended node fields and leave omitted fields `nil`; `(*Error).NodeDetails` decodes `"Node"` errors including `NodeErrorLockNotFound` (`2006`). A transaction is submitted with `Submit`, which moves to the next relay only when the first certainly did not take it (failed chain check, no connection or TLS handshake established before failing, persistent HTTP 429, `node_syncing` 4000/503, or `not_supported` 5003/501) and returns any uncertain failure at once; `already_in_pool` and `already_confirmed` mean the transaction is already in the pool or on chain. Look up uncertain transactions or re-send the same signed bytes before creating a new one (a refusal of a repeated send does not settle an earlier uncertain one).
- **History.** `DecodeTransaction` reads signed bytes. For a node answer, use `ParseNodeTransaction` and then `NodeActivity` to read either a full or a sealed row. Request `includeRaw` to decode full transactions with the chain's decoder. Check `Metadata.Size` for nil before using the original length, and `Metadata.AssetTotals` for nil when omitted by an older node or before activation. [Transaction history v1](docs/transport.md#transaction-history-v1) is negotiated per relay. Sealing is not active on any network.
  - `IDTransactionSummary.Activity()` gives a label and lines for each operation. `NodeActivity` fills in the amounts, assets and accounts paid by lock claims and refunds from the node's operations. For a swap, `ActivityFor(viewer)` reports what the taker received and paid or what the maker gave and got.
  - `IsBlockLevel()` identifies a block's own entry: the producer's payout and the payments to the Development and Ecosystem Funds. The node and the API call these payments `donations`. Read these credits from `Operations`. They have no signed transaction bytes.
- **Vectors.** The asset group's operations, the key operations and the validator operations are replayed byte for byte against the vectors of Heartwood Core and of the Rust SDK, with synthetic and with real keys (see [testdata/vectors](testdata/vectors/README.md)).

### Offline payout rehearsal

Run `go run ./examples/payout` to check the [synthetic Programs export](https://github.com/iceroot-network/programs/tree/6a0b4fd17a7766298dc0b8791c4f4d8ab21fd1b8/tests/fixtures). The example uses the original files in `examples/payout/testdata`, public test keys and a synthetic network. Never fund these accounts or use real keys here.

To replay the output of Programs' `scripts/prepare.py` for this example, run `go run ./examples/payout /path/to/payments.json`. It compares every byte with the bundled export before opening the offline chain. Even a change to whitespace requires a new review.

Call `SDK.LoadIDOfflineChain` with a local network description and independent `ChainIdentity` pins for the chain ID, genesis hash and `ice` prefix. For each approved instruction, pass the original sender, ordered recipients, base units and memo to `RehearseTransfer`. Supply the account nonce and fee separately. The method checks the sender, signs, verifies the signature and returns the decoded summary. Release the chain when finished.

The offline handle has no relay, submission or polling methods. The live mainnet preset remains disabled. This example checks transaction construction only. Operators still need to confirm approval, signing authority, balances, current fees and finality before recording a payment.

### Votes, Transport & Finality

- **Votes (`Vote`):** `select`, `evaluate`, `check`, `validate`, `split`, `voter`, `validateSnapshot` using the shared JSON schemas in [`iceroot-sdk-bindings`](https://github.com/iceroot-network/sdk-rust/tree/prod/crates/iceroot-sdk-bindings) (`VoteSnapshot`, `VoteValidatorRecord` with optional `VoteOffline`, `VoteSelectRequest`, `VoteSelection`, `VoteCandidate`, `VoteFinding`, and `VoteShortfallOffline`; validator addresses match case-insensitively, ranks must be positive and unique, and reason strings escape control/direction characters and consecutive ASCII spaces for safe review display).
- **Transport (`SDK.NewTransport`, `Transport.Send`, `DecodeJSON`):** Sends prepared `NodeRequest` calls with the same bounds as the Rust and TypeScript clients. See [docs/transport.md](docs/transport.md) and [docs/memory.md](docs/memory.md).
- **Finality (`IDChain.WaitFinal`, `SDK.FinalityCapabilities`):** Polls `/finality/configuration` and waits for BFT finality on networks that enforce it; returns `FinalityNotEnforced` (never final) on networks that do not. See [waiting for finality](docs/transport.md#waiting-for-finality).

---

## Custodian Example & Testing

`examples/custodian` derives an offline address pool from `network.json`, signs a message in an isolated runtime, and verifies the signature in a second key-free runtime without printing secrets:

```sh
# Set ICEROOT_PHRASE from a secure input source, then:
go run ./examples/custodian -network network.json -count 10
go run ./examples/custodian -network network.json -index 2 -sign "withdrawal approval 7"
```

The default timeout is three minutes. For up to 10,000 addresses, set a longer `-timeout` or split the pool into ranges with `-first` and `-count`. See the [full pool measurement and commands](examples/custodian/README.md).

Run the test suite locally:

```sh
gofmt -l .
go test -count=1 ./...
python3 scripts/notice.py --check
```

---

## IceRoot Ecosystem

| Repository | Description |
| --- | --- |
| [heartwood-core](https://github.com/iceroot-network/heartwood-core) | Rust node implementation for IceRoot |
| [desktop-wallet](https://github.com/iceroot-network/desktop-wallet) | Non-custodial post-quantum desktop wallet with native Rust ML-DSA-65 signing |
| [sdk-rust](https://github.com/iceroot-network/sdk-rust) | Rust SDK core (source of the embedded WebAssembly core) |
| [sdk-typescript](https://github.com/iceroot-network/sdk-typescript) | TypeScript / JavaScript WebAssembly SDK |
| [sdk-go](https://github.com/iceroot-network/sdk-go) | Pure-Go SDK with embedded WebAssembly core (this repository) |
| [programs](https://github.com/iceroot-network/programs) | Public community programs, security bounty record, monthly statements, and payout bindings |

---

## Documentation, Security & License

- **Documentation:** [IceRoot docs](https://docs.iceroot.com) · [Transport & finality](docs/transport.md) · [Memory & secrets](docs/memory.md) · [Development](docs/development.md) · [Measurements](docs/measurements.md) · [Telegram](https://t.me/monolabs_org)
- **Security:** Report vulnerabilities privately via [SECURITY.md](https://github.com/iceroot-network/.github/blob/prod/SECURITY.md). Do not open public issues for vulnerabilities.
- **Contributing:** See [CONTRIBUTING.md](https://github.com/iceroot-network/.github/blob/prod/CONTRIBUTING.md).
- **License:** [Apache-2.0](LICENSE). See the License section below.

## Contributing

Sign the IceRoot [Contributor License Agreement](https://github.com/iceroot-network/.github/blob/prod/CLA.md) once, on your first pull request, by commenting with the sentence the CLA check asks for. You keep your copyright. If you contribute for an employer, read section 8 of the agreement first.

Issues are welcome. Please open one for a bug, a question or an idea. Private security reports are welcome too. Send them as the [security policy](https://github.com/iceroot-network/.github/blob/prod/SECURITY.md) describes. Do not put exploit details in a public issue.

## License

The code is licensed under the [Apache License, Version 2.0](LICENSE)
(Apache-2.0). [REUSE.toml](REUSE.toml) lists every path.

The embedded WebAssembly module contains a build of the standalone Heartwood Core cryptographic crates. They are Apache-2.0 too. [NOTICE](NOTICE) lists them and the
third-party credits.

The IceRoot name, the logos and the other brand assets are all rights reserved
and are not covered by this licence. See [TRADEMARK.md](TRADEMARK.md). Copyright
notices are in [COPYRIGHT.md](COPYRIGHT.md).
