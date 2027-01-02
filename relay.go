package iceroot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// IDRelay is the client of the node API of a transport's relays, held to the chain of an IDChain:
// the module builds each request and decodes each answer, and a Transport sends the request. The
// configuration of the relay that answers first is read and held to the chain (WrongChain for a
// relay of another chain id, genesis hash or network). Every other relay a request fails over to is
// held to the chain in the same way, once, before its answer is used: a relay that serves another
// chain is skipped, and the request's error is WrongChain when no other relay answers. Release it
// when done.
//
// Answers are JSON in the node's own field names (snake_case), with 64-bit and wider integers as
// the node writes them (decimal strings). The reads a wallet needs for every transaction type:
//
//   - accountDetails {address}: the confirmed nonce, the authentication record (for PlanSigners),
//     the balances and the account's open locks;
//   - accountBalance, accountAllBalances {address};
//   - accountLocks {address, role?, kind?, page?} and lock {lockId}: the open locks (see
//     IDRelay.AccountLocks), and a lock's state, secret and expiry;
//   - asset {assetId}, assetList {creator?, symbol?, page?}, assetExits {assetId, page?};
//   - networkStatus, networkFees, networkOptions, block, blockTransaction (includeRaw, historyVersion), mempoolTransaction.
//
// Paged reads accept page as an IDPage (or map with optional offset and limit); an omitted offset
// defaults to 0 and an omitted limit defaults to 100 in the core.
type IDRelay struct {
	// Configuration is the relay's /network/configuration answer as read when ConnectRelay opened
	// the relay. DraftOptions and TimeLockWindow read /network/configuration fresh on each call
	// so that drafts and time locks follow any milestone that begins after the connection.
	Configuration json.RawMessage
	chain         *IDChain
	sdk           *SDK
	handle        uint32
	mu            sync.Mutex
	checked       map[string]uint32 // the relays held to the chain, with the module session of each
}

// ConnectRelay reads the configuration of the relays of t and holds the answer to the chain c pins.
func (c *IDChain) ConnectRelay(ctx context.Context, t *Transport) (*IDRelay, error) {
	var started struct {
		Handle  uint32      `json:"handle"`
		Request NodeRequest `json:"request"`
	}
	if err := c.sdk.call(ctx, "idRelayNew", map[string]any{"profile": c.profile, "network": c.Name}, &started); err != nil {
		return nil, err
	}
	relay := &IDRelay{chain: c, sdk: c.sdk, handle: started.Handle, checked: map[string]uint32{}}
	response, from, err := t.sendFrom(ctx, started.Request, nil)
	if err == nil {
		relay.Configuration = json.RawMessage(response.Body)
		args := answerArgs(0, response)
		delete(args, "wait")
		args["relay"] = started.Handle
		err = c.sdk.call(ctx, "idRelayAccept", args, nil)
	}
	if err != nil {
		_ = relay.Release(context.Background())
		return nil, err
	}
	relay.checked[from] = started.Handle
	return relay, nil
}

// checkRelay opens a module session for the relay url, reads its configuration from that relay
// alone and holds it to the chain. It returns the session, which the caller releases, and the
// configuration as the relay sent it. A relay that cannot be reached, answers with an error status
// or serves another chain gives the error, with the chain's own codes (WrongChain).
func (c *IDChain) checkRelay(ctx context.Context, t *Transport, url string) (uint32, json.RawMessage, error) {
	var started struct {
		Handle  uint32      `json:"handle"`
		Request NodeRequest `json:"request"`
	}
	if err := c.sdk.call(ctx, "idRelayNew", map[string]any{"profile": c.profile, "network": c.Name}, &started); err != nil {
		return 0, nil, err
	}
	release := func() {
		_ = c.sdk.call(context.Background(), "idRelayRelease", map[string]any{"relay": started.Handle}, nil)
	}
	response, err := t.attempt(ctx, url, started.Request)
	if err == nil && serverError(response) {
		err = &Error{Code: "NodeUnavailable", Message: url + " answered the configuration with a server error"}
	}
	if err == nil {
		args := answerArgs(0, response)
		delete(args, "wait")
		args["relay"] = started.Handle
		err = c.sdk.call(ctx, "idRelayAccept", args, nil)
	}
	if err != nil {
		release()
		return 0, nil, err
	}
	return started.Handle, json.RawMessage(response.Body), nil
}

func relayReleased() error {
	return &Error{Code: "InvalidArgument", Message: "relay is released"}
}

// gate holds a relay a request fails over to to the chain, once: it is the gate of Transport.sendFrom.
func (r *IDRelay) gate(t *Transport) func(context.Context, string) error {
	return func(ctx context.Context, url string) error {
		r.mu.Lock()
		if r.checked == nil {
			r.mu.Unlock()
			return relayReleased()
		}
		_, known := r.checked[url]
		r.mu.Unlock()
		if known {
			return nil
		}
		handle, _, err := r.chain.checkRelay(ctx, t, url)
		if err != nil {
			return err
		}
		r.mu.Lock()
		if r.checked == nil {
			r.mu.Unlock()
			_ = r.sdk.call(context.Background(), "idRelayRelease", map[string]any{"relay": handle}, nil)
			return relayReleased()
		}
		if _, again := r.checked[url]; again {
			r.mu.Unlock()
			_ = r.sdk.call(context.Background(), "idRelayRelease", map[string]any{"relay": handle}, nil)
			return nil
		}
		r.checked[url] = handle
		r.mu.Unlock()
		return nil
	}
}

// Release forgets the relay, also when ctx has ended. Later reads on a released relay fail with
// InvalidArgument without contacting any relay.
func (r *IDRelay) Release(ctx context.Context) error {
	r.mu.Lock()
	if r.checked == nil {
		r.mu.Unlock()
		return nil
	}
	handles := []uint32{r.handle}
	for _, handle := range r.checked {
		if handle != r.handle {
			handles = append(handles, handle)
		}
	}
	r.checked = nil
	r.mu.Unlock()
	var first error
	for _, handle := range handles {
		if err := r.sdk.release(ctx, "idRelayRelease", map[string]any{"relay": handle}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Raw prepares operation (see IDRelay), sends it through t and returns the answer's body as the
// relay sent it, with the decoded answer. A node's refusal is an *Error with the code Node and
// its code, refusal and field in Details. Reads fail over across relays on transport and server
// errors; the "submit" operation follows the single-relay rule described on Submit.
//
// Reading networkOptions enables history v1 on that relay if advertised. block and
// blockTransaction accept historyVersion (or history_version) as the number 1, but
// never send it without that advertisement. A history_version_required refusal
// refreshes options on the same relay and allows one retry if it advertises v1.
func (r *IDRelay) Raw(ctx context.Context, t *Transport, operation string, args any) (decoded, body json.RawMessage, err error) {
	var retried *bool
	if operation == "block" || operation == "blockTransaction" {
		retried = new(bool)
	}
	response, url, err := t.tryRelays(ctx, r.gate(t), operation == "submit", func(url string) (NodeResponse, bool, error) {
		var answer NodeResponse
		var unsent bool
		var callErr error
		decoded, answer, unsent, callErr = r.exchange(ctx, t, url, operation, args, retried)
		return answer, unsent, callErr
	})
	if response.Status == 0 {
		return nil, nil, err
	}
	body = json.RawMessage(response.Body)
	if retried == nil || *retried || !historyRequired(err) {
		return decoded, body, err
	}
	*retried = true
	options, refresh, _, refreshErr := r.exchange(ctx, t, url, "networkOptions", nil, retried)
	if refreshErr != nil {
		return nil, json.RawMessage(refresh.Body), refreshErr
	}
	var advertised struct {
		Versions []int `json:"history_versions"`
	}
	if json.Unmarshal(options, &advertised) != nil || !slices.Contains(advertised.Versions, 1) {
		return nil, body, err
	}
	decoded, response, _, err = r.exchange(ctx, t, url, operation, args, retried)
	return decoded, json.RawMessage(response.Body), err
}

func historyRequired(err error) bool {
	node, ok := err.(*Error)
	if !ok || node.Code != "Node" {
		return false
	}
	var details struct {
		Status, Code   int
		Refusal, Field string
	}
	return json.Unmarshal(node.Details, &details) == nil && details.Status == 400 && details.Code == 1000 &&
		details.Refusal == "history_version_required" && details.Field == "history_version"
}

// exchange uses the checked session for this URL. Decoding networkOptions and
// unknown_field updates only that session's in-memory history version.
func (r *IDRelay) exchange(ctx context.Context, t *Transport, url, operation string, args any, retried *bool) (json.RawMessage, NodeResponse, bool, error) {
	r.mu.Lock()
	session, ok := r.checked[url]
	r.mu.Unlock()
	if !ok {
		return nil, NodeResponse{}, false, relayReleased()
	}
	if args == nil {
		args = map[string]any{}
	}
	var call struct {
		Handle  uint32      `json:"handle"`
		Request NodeRequest `json:"request"`
	}
	if err := r.sdk.call(ctx, "idRelayPrepare", map[string]any{"relay": session, "operation": operation, "args": args}, &call); err != nil {
		return nil, NodeResponse{}, false, err
	}
	defer func() {
		_ = r.sdk.call(context.Background(), "idCallRelease", map[string]any{"call": call.Handle}, nil)
	}()
	response, unsent, repeated, err := t.attemptOnce(ctx, url, call.Request, retried)
	if err != nil {
		return nil, NodeResponse{}, unsent, err
	}
	headers := response.Headers
	if headers == nil {
		headers = [][2]string{}
	}
	var decoded json.RawMessage
	err = r.sdk.call(ctx, "idCallDecode", map[string]any{"call": call.Handle, "status": response.Status, "headers": headers, "body": response.Body}, &decoded)
	return decoded, response, !repeated && submitNodeRefusalUnsent(err), err
}

// submitNodeRefusalUnsent reports whether err is a decoded node error proving the relay refused a
// submission before reading the transaction: node_syncing (4000, HTTP 503) or not_supported
// (5003, HTTP 501).
func submitNodeRefusalUnsent(err error) bool {
	var sdkErr *Error
	if !errors.As(err, &sdkErr) {
		return false
	}
	details, ok := sdkErr.NodeDetails()
	if !ok {
		return false
	}
	return (details.Status == http.StatusServiceUnavailable && details.Code == nodeErrorCodeSyncing) ||
		(details.Status == http.StatusNotImplemented && details.Code == nodeErrorCodeNotSupported)
}

// Read prepares operation (see IDRelay), sends it through t and returns the decoded answer.
func (r *IDRelay) Read(ctx context.Context, t *Transport, operation string, args any) (json.RawMessage, error) {
	decoded, _, err := r.Raw(ctx, t, operation, args)
	return decoded, err
}

// DraftOptions returns o with the relay's current configuration and the fees that judge the next
// block, so that drafts follow the milestone in force: operations whose switch is off are
// refused as the node refuses them, and the fee is held to the floor.
func (r *IDRelay) DraftOptions(ctx context.Context, t *Transport, o IDDraftOptions) (IDDraftOptions, error) {
	_, configuration, err := r.Raw(ctx, t, "networkConfiguration", nil)
	if err != nil {
		return o, err
	}
	_, fees, err := r.Raw(ctx, t, "networkFees", nil)
	if err != nil {
		return o, err
	}
	o.Configuration, o.NetworkFees = configuration, fees
	return o, nil
}

// Submit sends 1 to 40 signed transactions and returns the node's answer (accepted, broadcast,
// excess and invalid, with a refusal reason for each invalid one). An entry in invalid with the
// refusal already_in_pool or already_confirmed means the transaction is already in the mempool or
// already confirmed on chain: do not treat it as refused or create a new transaction at the next
// nonce.
//
// Unlike reads, Submit asks the next relay only when the current one certainly did not take the
// transactions:
//
//   - the relay fails the chain check (for example WrongChain) before the submission is sent;
//   - the HTTP client asked for a connection and never obtained one or wrote any request bytes
//     (DNS failure, connection refused, dial timeout on the client's timeout, untrusted TLS
//     certificate, non-TLS reply on HTTPS, or unfinished TLS handshake);
//   - the relay stays rate limited (HTTP 429);
//   - the relay answers node_syncing (code 4000, HTTP 503) or not_supported (code 5003, HTTP 501).
//
// When no later relay takes the transactions, the last relay's answer or error is returned. Any
// other failure (a lost connection, a client timeout after connecting, an internal client retry
// such as with Idempotency-Key after an earlier written attempt, a server error such as the node's
// unavailable (6001) or an empty or HTML 503, a redirect, an unreadable or oversized answer, or an
// error from a custom HTTPDoer without httptrace hooks) is returned at once because the outcome is
// unknown. Look the transactions up (mempoolTransaction, blockTransaction) or re-send the same
// signed transactions before creating a new one; a refusal of a repeated send does not settle an
// earlier uncertain one.
func (r *IDRelay) Submit(ctx context.Context, t *Transport, transactions ...IDSignedTransaction) (json.RawMessage, error) {
	encoded := make([]string, len(transactions))
	for i, transaction := range transactions {
		encoded[i] = hex.EncodeToString(transaction.Bytes)
	}
	return r.Read(ctx, t, "submit", map[string]any{"transactions": encoded})
}

// IDAccountDetails is the part of the relay's accountDetails answer a wallet reads: the confirmed
// nonce (the next transaction's nonce is Nonce+1, or MempoolNonce+1 when the pool holds
// transactions of the account) and the open locks. The whole answer, including the authentication
// record PlanSigners reads, is the raw JSON.
type IDAccountDetails struct {
	Address      string `json:"address"`
	Exists       bool   `json:"exists"`
	Nonce        uint64 `json:"nonce,string"`
	MempoolNonce uint64 `json:"mempool_nonce,string"`
	Name         string `json:"name"`
	Locks        *struct {
		AsRecipient    []IDRecipientLock `json:"as_recipient"`
		AsSender       []IDSenderLock    `json:"as_sender"`
		RecipientCount uint64            `json:"recipient_count"`
		SenderCount    uint64            `json:"sender_count"`
	} `json:"locks"`
}

// IDCurrency is an asset as the node names it: its symbol, decimals and asset id.
type IDCurrency struct {
	Symbol   string `json:"symbol"`
	Decimals uint32 `json:"decimals"`
	Metadata struct {
		AssetID string `json:"asset_id"`
	} `json:"metadata"`
}

// IDRecipientLock is a lock payable to an account, in its details.
type IDRecipientLock struct {
	LockID       string     `json:"lock_id"`
	Currency     IDCurrency `json:"currency"`
	Amount       string     `json:"amount"`
	ClaimableNow bool       `json:"claimable_now"`
}

// IDSenderLock is a lock an account opened, in its details.
type IDSenderLock struct {
	LockID   string     `json:"lock_id"`
	Currency IDCurrency `json:"currency"`
	Amount   string     `json:"amount"`
}

// The kinds and roles that filter and describe locks.
const (
	LockKindTimeLock  = "time-lock"
	LockKindHTLC      = "htlc"
	LockRoleSender    = "sender"
	LockRoleRecipient = "recipient"
)

// IDAccountLock is one open lock of an account, in the order the locks were opened. ClaimableNow
// says whether the account may claim it in the block after the tip (a hash lock's claim also needs
// the secret).
type IDAccountLock struct {
	LockID       string     `json:"lock_id"`
	Kind         string     `json:"kind"`
	Role         string     `json:"role"`
	Currency     IDCurrency `json:"currency"`
	Amount       string     `json:"amount"`
	Sender       string     `json:"sender"`
	Recipient    string     `json:"recipient"`
	ClaimableNow bool       `json:"claimable_now"`
}

// IDAccountLocks is a page of an account's open locks.
type IDAccountLocks struct {
	Locks      []IDAccountLock `json:"locks"`
	TotalCount uint64          `json:"total_count"`
	NextOffset *uint64         `json:"next_offset"`
}

// IDPage selects one page of a paged IDRelay read (mempool, validatorList, validatorVoters,
// assetList, assetExits, accountLocks and finalityElection). A zero Offset or Limit is omitted
// from JSON so the core supplies its defaults (offset 0, limit 100).
type IDPage struct {
	Offset uint64 `json:"offset,omitempty"`
	Limit  uint64 `json:"limit,omitempty"`
}

// IDLockQuery selects the locks of AccountLocks: an empty Role or Kind selects all. Zero Offset
// or Limit lets the core apply its defaults (offset 0, limit 100 entries).
type IDLockQuery struct {
	Role   string
	Kind   string
	Offset uint64
	Limit  uint64
}

// AccountDetails reads the details of address, which must be the account's own address: the one it
// was opened with, even after its account key was rotated. The address of a rotated-in key is no
// account (Exists is false) and its record is empty. See IDChain.PlanSigners.
func (r *IDRelay) AccountDetails(ctx context.Context, t *Transport, address string) (IDAccountDetails, json.RawMessage, error) {
	raw, err := r.Read(ctx, t, "accountDetails", map[string]any{"address": address})
	if err != nil {
		return IDAccountDetails{}, nil, err
	}
	var details IDAccountDetails
	if err = json.Unmarshal(raw, &details); err != nil {
		return IDAccountDetails{}, nil, &Error{Code: "BadResponse", Message: "the account details could not be read"}
	}
	return details, raw, nil
}

// AccountLocks lists the open locks of address, for the incoming time locks and hash locks to
// claim (Role LockRoleRecipient, ClaimableNow) and the locks the account opened and may refund
// (LockRoleSender).
func (r *IDRelay) AccountLocks(ctx context.Context, t *Transport, address string, q IDLockQuery) (IDAccountLocks, error) {
	args := map[string]any{"address": address}
	if q.Role != "" {
		args["role"] = q.Role
	}
	if q.Kind != "" {
		args["kind"] = q.Kind
	}
	if q.Limit != 0 || q.Offset != 0 {
		args["page"] = IDPage{Offset: q.Offset, Limit: q.Limit}
	}
	raw, err := r.Read(ctx, t, "accountLocks", args)
	if err != nil {
		return IDAccountLocks{}, err
	}
	var locks IDAccountLocks
	if err = json.Unmarshal(raw, &locks); err != nil {
		return IDAccountLocks{}, &Error{Code: "BadResponse", Message: "the locks could not be read"}
	}
	return locks, nil
}

// IDLockEvent is the transaction that opened or closed a lock, and the height of its block.
type IDLockEvent struct {
	TransactionIdentifier IDTransactionIdentifier `json:"transaction_identifier"`
	Height                uint64                  `json:"height"`
}

// IDLock is a lock as the relay's lock read shows it: whichever kind, with its state ("open",
// "claimed" or "refunded"), the unlock slot of a time lock, and the hash lock, expiry height and
// revealed secret of a hash lock.
//
// A hash lock's sender may refund it only once ExpiryFinal is true: the finalized height has
// reached ExpiryHeight. The tip passing ExpiryHeight is not enough, and the node refuses an
// earlier refund as htlc_not_expired (the finalized height trails the tip by minutes). ExpiryFinal
// is nil for a time lock. CheckRefund and RefundOpen apply this rule.
//
// Closed is nil while the lock is open. SafeClaimUntilHeight is the recipient's safe deadline to
// claim a hash lock, and nil for a time lock.
type IDLock struct {
	LockID               string       `json:"lock_id"`
	Kind                 string       `json:"kind"`
	Currency             IDCurrency   `json:"currency"`
	Amount               string       `json:"amount"`
	Sender               string       `json:"sender"`
	Recipient            string       `json:"recipient"`
	State                string       `json:"state"`
	Created              *IDLockEvent `json:"created"`
	Closed               *IDLockEvent `json:"closed"`
	UnlockSlot           *uint64      `json:"unlock_slot"`
	UnlockTime           *uint64      `json:"unlock_time"`
	HashLock             string       `json:"hash_lock"`
	ExpiryHeight         *uint64      `json:"expiry_height"`
	ExpiryFinal          *bool        `json:"expiry_final"`
	SafeClaimUntilHeight *uint64      `json:"safe_claim_until_height"`
	Secret               string       `json:"secret"`
}

// RefundOpen reports whether the node takes a refund of the lock now: it is a hash lock, still
// open, whose expiry is final (ExpiryFinal true). A relay that does not say counts as not final.
func (l IDLock) RefundOpen() bool {
	return l.Kind == LockKindHTLC && l.State == "open" && l.ExpiryFinal != nil && *l.ExpiryFinal
}

// CheckRefund refuses, as BuildRefused, a refund of the lock the node would refuse, before a
// draft is built and signed. A hash lock that is not final yet is the problem "htlc-not-expired"
// (the node's htlc_not_expired; the details hold the lock's expiry_height and whether the relay
// said anything about finality): wait until ExpiryFinal is true, then refund. A lock that is not
// a hash lock is "escrow-kind-mismatch" and one that is closed is "escrow-entry-not-found", the
// node's own codes. It returns nil when RefundOpen is true. Only the lock's sender may refund;
// the node checks that.
func (l IDLock) CheckRefund() error {
	if l.Kind != LockKindHTLC {
		return buildRefusedWith("only a hash lock can be refunded; nothing was built", "escrow-kind-mismatch", map[string]any{"kind": l.Kind})
	}
	if l.State != "open" {
		return buildRefusedWith("the lock is "+l.State+", not open: it can no longer be refunded; nothing was built", "escrow-entry-not-found", map[string]any{"state": l.State})
	}
	if l.ExpiryFinal != nil && *l.ExpiryFinal {
		return nil
	}
	fields := map[string]any{"expiry_final": false}
	message := "a hash lock is refunded only once its expiry is final (the finalized height has reached the expiry height"
	if l.ExpiryHeight != nil {
		fields["expiry_height"] = strconv.FormatUint(*l.ExpiryHeight, 10)
		message += " " + strconv.FormatUint(*l.ExpiryHeight, 10)
	}
	if l.ExpiryFinal == nil {
		fields["expiry_final"] = nil
		message += "; the relay does not say whether it is"
	}
	return buildRefusedWith(message+"): wait until the lock reads expiry_final true; nothing was built", "htlc-not-expired", fields)
}

// Lock reads one lock by its id (a time-lock entry's escrow id, or the id of the transaction that
// opened a hash lock).
func (r *IDRelay) Lock(ctx context.Context, t *Transport, lockID string) (IDLock, error) {
	raw, err := r.Read(ctx, t, "lock", map[string]any{"lockId": lockID})
	if err != nil {
		return IDLock{}, err
	}
	var out struct {
		Lock IDLock `json:"lock"`
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		return IDLock{}, &Error{Code: "BadResponse", Message: "the lock could not be read"}
	}
	return out.Lock, nil
}
