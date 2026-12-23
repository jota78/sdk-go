# Changelog

## Unreleased

- `IDRelay.Submit` no longer goes to the next relay after a lost connection, a server error or an unreadable answer. It returned only the last relay's verdict, so a transaction that the first relay had taken read as refused (`already_in_pool`, `bad_nonce`, `pool_full`) without an error. A relay that cannot be reached, serves another chain or stays rate limited is still passed over.
- `ReadOfferBytes`, `ReadOffer` and `IDSignedOffer.Verify` refuse offers carrying a public key that does not hash to the maker with `BuildRefused` (`problem: "offer-maker"`).
- `/network/status` decodes `upgrade_required` and future sync stages while preserving the stage name (`IDNetworkStatus`, `IDSyncStage`), so `IDChain.WaitFinal` keeps polling and `IDRelay.TimeLockWindow` succeeds during an activation hold.
- `/account/received` answer types (`IDReceivedAnswer`, `IDReceivedRow`, `IDReceivedKind`) accept `asset_create`, `time_lock_claim`, `htlc_claim`, `htlc_refund`, `swap` and unknown future kinds.
- Missing locks (`/lock`, HTTP 404 code `2006`) report `message: "lock_not_found"` in `Error.Details` (`IDNodeError`, `(*Error).NodeDetails`, `NodeErrorCodeLockNotFound`, `NodeErrorLockNotFound`).
- Typed node answers (`IDValidator`, `IDValidatorAnswer`, `IDValidatorPage`, `IDRoundSeat`, `IDRoundAnswer`, `IDValidatorRound`, `IDValidatorRounds`, `IDSnapshotValidator`, `IDValidatorSnapshotAnswer`, `IDIndexerStatus`) and `IDNodeTransaction.Metadata.AssetTotals` keep `resignation`, `vote_offline`, `release`, `within_cutoff`, `consensus_key_id`, `vote_weight`, `ranking_rank` and `asset_totals`, leaving omitted fields `nil`.
- `/validator/list` accepts unranked newly active validators sorted by name alongside resigned validators, and `/validator/voters` accepts equal-weight ties ordered by decoded address bytes.
- `/transaction/submit` requires one verdict per submitted transaction (`BadResponse` on missing or extra verdicts, including an empty HTTP 422) while allowing repeated `excess` hashes when duplicate transactions hit pool limits.
- Error answers whose listed Mesh error code disagrees with the HTTP status (including non-429 answers carrying code `5000`) fail with `BadResponse` and stop `IDChain.WaitFinal`, and unlisted codes retry only on HTTP `502`, `503` or `504`.
- Finality wait steps keep `retryAfterSeconds` when a `/network/options` refresh during history negotiation is rate limited.
- Paged relay reads refuse non-empty pages past `total_count`, `/account/all-balances` checks `"spendable"` currencies and unique group assets (leaving `locked_as_sender` and `locked_as_recipient` unfiltered), and filtered `/asset/list` reads check returned `creator` and `symbol` against the filter (`BadResponse`).
- `SDK.Vote` answers the operation `voter` (`"validator"` or `"ordinary"`). It failed with `InvalidArgument` for every account.
- `VoteSnapshot` and `VoteValidatorRecord` support optional `VoteOffline` (`voteOffline`); validators marked offline are excluded across all four modes and flagged with `VoteShortfallOffline` (`"offline"`) in `evaluate` and `check`.
- `SDK.Vote` compares validator addresses case-insensitively (`ValidatorCannotVote` and `duplicate-address`), rejects rank `0` and duplicate ranks (`InvalidSnapshot`, `field: "rank"`), and `no-penalty-record` reasons state that no penalty record was provided in the snapshot rather than claiming the network keeps none.
- Paged `IDRelay` reads (`IDPage` or `page` maps, including `IDRelay.AccountLocks`) let the core supply its defaults when `offset` (`0`) or `limit` (`100`) is omitted, while refusing an explicit zero `limit`.
- A memo or an asset name that is not UTF-8 is refused with `InvalidArgument` (`details.field`) before anything is encoded. Go's JSON encoder replaced such bytes, so the text that was signed differed from the text that was passed.
- A read on a released `IDRelay` returns an error. It panicked. Releasing a relay twice does nothing the second time.
- `IDRelay.DraftOptions` and `IDRelay.TimeLockWindow` read the relay's configuration on each call, so they follow a milestone that begins after the connection. This is one more request for each call.
- `LoadIDChain` answers `InvalidNetwork` when the description is not one JSON object with unique fields.
- Block and transaction reads support negotiated history v1. Sealing is not active on any network.
- `IDNodeTransaction.Metadata.Size` is an optional `*int`. Check for nil when the original signed length is unknown. The length of a decoded signed transaction remains available as `IDTransactionSummary.Length`.
- `NodeActivity` reads sealed transaction bodies and operations. `DecodeNodeTransaction` and `VerifyNodeTransaction` return `SealedTransaction` when the witness is no longer stored.
