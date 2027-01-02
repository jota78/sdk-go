# Transport

The Go SDK has two levels. The high level is the node API client: `IDChain.ConnectRelay` gives an
`IDRelay` whose reads (`AccountDetails`, `AccountLocks`, `Lock`, `Read`, `Raw`, `TimeLockWindow`),
`Submit` and `DraftOptions` have the module build each request and decode and check each answer,
and `IDChain.WaitFinal` waits for finality the same way (see below). Use them; they are held to the
chain of the profile. The low level is `Transport`, which sends a request someone else prepared and
reads the answer as the relay sent it: an application that prepares its own requests, such as the
finality figures that have no typed read, sends them through it and reads the answer itself.

`SDK.NewTransport(ctx, profile, options)` makes the transport of the profile's relays, in the order
the profile lists them. The core checks each relay URL and writes it without a trailing slash.
`Transport.Send(ctx, request)` sends a `NodeRequest` (the method, the path and encoded query that
follow the relay's URL, the body and the headers) and returns the `NodeResponse` (status, headers
and body as UTF-8 text). HTTP uses context deadlines, a 30-second default timeout and conservative
pacing of 610 milliseconds between requests (`TransportOptions.MinInterval` changes it; a negative
value turns it off); a request that is canceled while it waits gives its turn back. `TransportOptions`
also accepts an HTTP client and request headers. A supplied `*http.Client` is used as a copy that
follows no redirect, whatever its `CheckRedirect` says, and an answer that came from another URL
than the one asked (a doer of another type that followed a redirect itself) is refused as a
redirect. `Transport.Send` does not check which chain a relay serves: that is for the caller, from
the answers, as is checking or retrying uncertain submissions. For `/transaction/submit`,
`Transport.Send` moves to the next relay only when the current relay certainly did not take the
transaction (see the table under [The relay's reads and the submission](#the-relays-reads-and-the-submission)
below), returning any other failure or server error answer immediately so an uncertain submission is
not sent to another relay. Look the transaction up or re-send the same signed bytes before making a
new one; a refusal of a repeated send does not settle an earlier uncertain one.

The transport keeps the core's bounds (`transportLimits`), as its Rust and TypeScript clients do.
A relay is unavailable for a request when it cannot be reached, when it answers with a redirect,
which is never followed, or with a server error (HTTP 5xx), when it declares or sends an answer
longer than 8 MiB, or when it stays rate limited. Reads then ask the next relay; `IDRelay.Submit`
(and direct `IDRelay.Read` or `IDRelay.Raw` calls with `"submit"`, as well as `/transaction/submit`
through `Transport.Send`) follow the stricter rule below.
`IDRelay` and
`IDChain.WaitFinal` hold every relay they fail over to to the chain first, by that relay's own
`/network/configuration`, once: a relay that serves another chain, even one of the same network name,
is skipped and its answers are never used. When no other relay
answers, the error is the last relay's, and a server error is returned as the answer, for the
caller to read. A read's error is `RateLimited` when any of the relays stayed rate limited, because
that relay can answer after a pause:

- Answers are read as the relay sends them and never decompressed: every request names
  `Accept-Encoding: identity`, which also stops Go's transport, or an application's, from
  decompressing. At most 8 MiB is read; the rest of a longer answer is not.
- A successful answer must be UTF-8 text; otherwise it is `BadResponse`, and no other relay is
  asked, because the relay did answer. An error status keeps its meaning without the body's text.
- After HTTP 429 the wait is the core's `backoffDelay`: 2 seconds, doubling, for three retries, or
  the node's `Retry-After` in whole seconds when that is longer. A relay that asks for more than
  a minute, or whose retries are spent, is not waited for. When no other relay answers, the error
  is `RateLimited`, with the node's `retryAfterSeconds` in its details.
- A relay's own text stays out of error messages. A request the transport cannot complete is
  `NodeUnavailable` with a message of the SDK's own; the transport's reason, which can quote what
  the relay sent, is only in the details (`reason`), escaped and cut to 200 characters, as the
  core keeps a node's text.
- Wide integers in an answer are decimal strings or numbers: `DecodeJSON` reads them without
  rounding. It reads one JSON document: a second value or other text after it is an error.

## Waiting for finality

A network can enforce finality: a block at or below the finalized height is never reverted. On such
a network the status carries `metadata.finalized_height` and every transaction in a block carries
`metadata.finalized`; a network that does not enforce finality has neither, and the SDK never
supplies one (a missing `finalized` is not false, and never true).

`IDChain.WaitFinal(ctx, transport, transaction, options)` waits until a transaction is final on the
chain's network. The module holds the state of the wait and never waits itself: Go sends each request
through the `Transport` (so the relay list, the pacing and the 429 backoff above apply), sleeps
between two requests (`FinalityWaitOptions.Interval`, two seconds by default) and ends the wait
with the context. The relay's configuration is read first and held to the chain, and a relay of
another chain is `WrongChain`. Then the module names what to ask: the transaction in the pool, in its
block (`/block/transaction`), and the finalized height (`/network/status`). Only the transaction's own
view, read in its block, makes it final. The finalized height only says when to read it again.
If a block lookup needs history v1, the wait asks the responding relay for its options and
retries there once if supported. A sealed row must itself say `finalized: true`.
A decode error or an unresolved refusal ends the wait with an error.

It returns a `FinalityResult`: `Final` with the `Block`, or the `Reason` the wait ended without that:
`FinalityNotEnforced` (the network does not enforce finality) or `FinalityBlockUnknown`. The relay has
no route from a transaction's id to its block, and the Go package has no client of the indexer, so a
transaction the pool let go of before its block was known ends the wait with `FinalityBlockUnknown`:
look the block up in an indexer and start again with `FinalityWaitOptions.Block`. An error that
repeating the request does not mend is returned with its code (`Node`, with the node's own code in the
details, or `BadResponse` when an error code disagrees with the HTTP status); a node that is syncing,
unavailable, or holding with `upgrade_required` is asked again, and so is a relay whose web server
answers HTTP 502, 503 or 504 with a page of its own. A rate limit that outlasts the transport's
backoff does not end the wait either: once no relay answers, it pauses for as long as the relay
asked, a minute at most, and sends the same request again. The flag is the relay's word, not a
proof.

With 53 validators and blocks of 8 seconds, a block is final 71 to about 108 blocks after it, 9.5 to
14.4 minutes, and later when validators miss their slots. Give the context of the wait a deadline
beyond that.

The Go package types no more of the finality routes than this wait needs. The figures of
`/finality/status`, `/finality/stall`, `/finality/validator`, `/finality/election` and
`/finality/configuration` are read from the route's own JSON: send the specification's request
(`POST`, a body with `network_identifier` and, for the validator, `validator_identifier`) through
`Transport.Send`. `SDK.FinalityCapabilities(ctx, profile, configuration)` gives the profile's
capabilities once the relay's `/finality/configuration` answer is read: `finality` is among them
exactly when the answer says the rules are enforced. For now it is read from the relay's own answer.

## The relay's reads and the submission

`IDChain.ConnectRelay(ctx, transport)` reads the relay's `/network/configuration`, holds the answer
to the chain the profile pins (a relay of another chain is `WrongChain`) and returns an `IDRelay`.
A profile that pins only the chain id, or nothing, takes the identity of the network file given to
`LoadIDChain`, genesis hash included, so the first relay is held to it too.
`IDRelay.Configuration` is the raw answer from `ConnectRelay`. `IDRelay.DraftOptions(ctx, transport, options)`
reads the relay's current `/network/configuration` and `/network/fees` on each call and adds them
to the options of a draft, so that the draft follows the milestone in force (the asset release's
switches, fee floors and limits) as the node does; `IDRelay.TimeLockWindow` likewise reads the
current `/network/configuration` and `/network/status`.

`IDRelay.Read(ctx, transport, operation, args)` prepares one of the node's operations in the module,
sends it through the transport (so the relay list, pacing and backoff above apply), and returns the
answer decoded and checked: the stamp of its block, the chain, the shape of its fields, page bounds,
spendable balance currencies, asset list filters, and error code status parity. `Raw` also
returns the body as it was sent. Once `IDRelay.Release` has been called, further reads fail with
`InvalidArgument` without sending a request. Paged reads accept `IDPage` (or a `page` map whose
omitted `offset` defaults to `0` and omitted `limit` defaults to `100` in the core; explicit
`limit: 0` is refused). The typed reads are `AccountDetails` (nonce, pool nonce, name, the
account's authentication record, which `PlanSigners` reads), `AccountLocks` (the open locks of an
account, by role and kind, a page at a time) and `Lock` (missing locks report `lock_not_found` via
`(*Error).NodeDetails`); typed answer structs (`IDNetworkStatus`, `IDReceivedAnswer`,
`IDValidatorAnswer`, `IDValidatorPage`, `IDRoundAnswer`, `IDValidatorRounds`,
`IDValidatorSnapshotAnswer`, `IDIndexerStatus`) decode extended fields and leave omitted fields
`nil`. `Submit` sends 1 to 40 signed transactions and returns one verdict for each: accepted,
broadcast, excess (allowing repeated hashes under pool limits) and invalid (with a refusal
reason). An entry in `invalid` with the refusal `already_in_pool` or `already_confirmed` means
that transaction was already accepted into the mempool or confirmed on chain: do not treat it as
not sent or build a replacement transaction at the next nonce. `Submit` (and direct `Read` or
`Raw` calls with `"submit"`, as well as `/transaction/submit` through `Transport.Send`) asks the
next relay only when the current relay certainly did not take the transactions. Whenever there is
any doubt that the first relay may have taken them, the call stops there and returns the error or
answer because the outcome is unknown: look the transactions up (`mempoolTransaction`,
`blockTransaction`) or re-send the same signed transactions before creating a new one. After an
uncertain failure, a refusal of a repeated send does not settle the first one. If no later relay
takes the transactions, the last relay's answer or error is returned. Reads keep their failover
across relays.

| Outcome on current relay | Meaning | Next relay tried? | Reason |
| --- | --- | --- | --- |
| Chain check fails before submit (`WrongChain`, unreachable `/network/configuration`, etc.; `IDRelay` only) | Certain not taken | Yes | The submission request is never sent to a relay that fails the chain check. |
| DNS lookup fails before a connection is obtained | Certain not taken | Yes | `httptrace.GetConn` ran without `GotConn` or any header write; no request bytes were sent. |
| Connection refused / closed port before a connection is obtained | Certain not taken | Yes | `httptrace.GetConn` ran without `GotConn` or any header write; no request bytes were sent. |
| Host switched off / packets dropped (dial times out on `http.Client.Timeout` while caller context is live) | Certain not taken | Yes | Timed out before `GotConn`; no request bytes were sent. |
| Untrusted, expired, or mismatched TLS certificate | Certain not taken | Yes | TLS handshake failed before `GotConn`; no HTTP request bytes were sent. |
| Non-TLS response on an `https://` relay (for example plain HTTP) | Certain not taken | Yes | TLS handshake failed before `GotConn`; no HTTP request bytes were sent. |
| TLS handshake never finishes (`TLSHandshakeTimeout` or `http.Client.Timeout` during handshake) | Certain not taken | Yes | Timed out before `GotConn`; no HTTP request bytes were sent. |
| Persistent HTTP `429` (`RateLimited`, retries spent or `Retry-After` over 60 seconds) | Certain not taken | Yes | The relay refused the request for rate limiting without taking it (unless preceded by an internal client retry after a written attempt). |
| Node answers `node_syncing` (code `4000`, HTTP `503`) | Certain not taken | Yes | The node answers `node_syncing` before reading the transaction (unless preceded by an internal client retry after a written attempt). |
| Node answers `not_supported` (code `5003`, HTTP `501`) | Certain not taken | Yes | The relay refuses submission before reading the transaction (unless preceded by an internal client retry after a written attempt). |
| Caller context canceled or deadline exceeded | Unknown / stopped | No | The caller ended the wait; the context error is returned at once. |
| Connection dropped after connecting or writing headers (HTTP or HTTPS, before or mid-response) | Unknown | No | The relay may have read and queued the transaction before the connection broke. |
| Client timeout waiting for a response after connecting | Unknown | No | A connection was obtained (`GotConn`); the relay may have received the transaction. |
| Internal client retry after a written attempt (for example a caller-set `Idempotency-Key` or `X-Idempotency-Key` repeated by `net/http`), even if the retry cannot connect or receives `429`, `4000`, or `5003` | Unknown | No | The first attempt already wrote to the relay without a verdict; a failed or refused retry does not settle it. |
| Node answers `unavailable` (code `6001`, HTTP `503`) | Unknown | No | The relay may have queued or forwarded the transaction before timing out. |
| Any other HTTP `5xx` (empty `503`/`501`, proxy `502`/`503`/`504` HTML, `500`, mismatched status/code such as `500` with `4000` or `503` with `5003`, malformed `503`/`501` JSON) | Unknown | No | The relay or a server in front of it may have taken the transaction before answering. |
| HTTP `3xx` redirect (refused, or followed by a custom `HTTPDoer`) | Unknown | No | The relay received the request and answered; redirects are never followed. |
| Oversized response body (over 8 MiB) | Unknown | No | The relay received the request and answered past the read limit. |
| Unreadable or invalid response body (truncated `200` JSON, non-UTF-8 `200`, empty `422` missing verdicts) | Unknown | No | The relay received the request; its verdict could not be verified (`BadResponse`). |
| Error from a custom `HTTPDoer` that does not invoke `httptrace.GetConn` | Unknown | No | The transport cannot verify that no connection was obtained or no earlier attempt was written. |
| Valid verdict (`200` / `422`, including `already_in_pool` / `already_confirmed`) or other `4xx` node refusal (`400`, etc.) | Settled | No | The relay returned a final answer for the submission. |

## Transaction history v1

Sealing is not active on any network. A relay advertises history formats through
`/network/options`. The configuration used for chain identity and fee rules does
not select a history format.

```go
if _, err := relay.Read(ctx, transport, "networkOptions", nil); err != nil {
    return err
}
answer, err := relay.Read(ctx, transport, "blockTransaction", map[string]any{
    "block": block, "transaction": hash, "includeRaw": true,
})
if err != nil {
    return err
}
tx, err := iceroot.ParseNodeTransaction(answer)
if err != nil {
    return err
}
activity, err := chain.NodeActivity(ctx, tx, relay.Configuration, viewer)
```

Each checked relay keeps its own options in memory. `block` and `blockTransaction`
send `history_version: 1` only when that relay lists 1 in `history_versions`. The
optional argument `historyVersion` (also accepted as `history_version`) must be
the number 1 and follows the same rule. Pool reads always omit the field.

If a lookup or an entire block needs negotiation, the relay returns HTTP 400,
code 1000, with `history_version_required` for `history_version`. The SDK refreshes
options on that URL and retries once if advertised. Each request is paced. A
read that already retried after HTTP 429 does not start a history refresh.
Neither the refresh nor its retry starts another backoff sequence. An
`unknown_field` refusal clears that relay's history version and returns immediately.
Inspect the `refusal` and `field` members of `Error.Details` on a `Node` error.

Read each row's `Metadata.WitnessStatus`. It is empty for the original response
format, `"full"` for a negotiated transaction with its witness, or `"sealed"`
when the original witness is gone. A sealed transaction has no signed bytes
even with `includeRaw`. Its `Size` is nil if the original length is unknown.
`Unsigned`, `WitnessDigest` and an optional `CarriedKey` describe the history
record. Never submit or verify `Unsigned` as a signed transaction.

`DecodeNodeTransaction`, `NodeActivity` and `VerifyNodeTransaction` return `BadResponse` when the ID of the signed bytes differs from the node's transaction hash.

`DecodeNodeTransaction` and `VerifyNodeTransaction` return `SealedTransaction`
for a sealed row. `NodeActivity` can still display its body, including the
amounts credited by lock operations. For block-level rewards and
protocol-level funding (`DONATION` operations), check `tx.IsBlockLevel()` and
read `tx.Operations` directly.
