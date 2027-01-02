package iceroot

import "encoding/json"

// Node error codes and stable messages from the node API error table.
const (
	// NodeErrorCodeLockNotFound is the node error code for a missing lock (/lock HTTP 404).
	NodeErrorCodeLockNotFound uint32 = 2006
	// NodeErrorLockNotFound is the stable table message for NodeErrorCodeLockNotFound.
	NodeErrorLockNotFound = "lock_not_found"
)

// IDNodeError is the structured Details of an *Error whose Code is "Node".
// Message is nil when the node returned a code outside this SDK's error table.
type IDNodeError struct {
	Status       int     `json:"status"`
	Code         uint32  `json:"code"`
	Message      *string `json:"message,omitempty"`
	Retriable    bool    `json:"retriable"`
	Refusal      *string `json:"refusal,omitempty"`
	Field        *string `json:"field,omitempty"`
	CurrentRound *string `json:"currentRound,omitempty"`
	ServedBy     *string `json:"servedBy,omitempty"`
}

// NodeDetails decodes e.Details as an IDNodeError when e has Code "Node".
func (e *Error) NodeDetails() (IDNodeError, bool) {
	if e == nil || e.Code != "Node" || len(e.Details) == 0 {
		return IDNodeError{}, false
	}
	var details IDNodeError
	if json.Unmarshal(e.Details, &details) != nil {
		return IDNodeError{}, false
	}
	return details, true
}

// IDSyncStage is the sync stage reported by /network/status. Any stage a later release adds is
// preserved as written.
type IDSyncStage string

// The known sync stages of a /network/status answer.
const (
	SyncStageIdle            IDSyncStage = "idle"
	SyncStageSyncing         IDSyncStage = "syncing"
	SyncStageUpgradeRequired IDSyncStage = "upgrade_required"
)

// IDSyncStatus is the sync state reported by /network/status. TargetIndex is nil when the node has
// no connected peers.
type IDSyncStatus struct {
	CurrentIndex uint64      `json:"current_index"`
	TargetIndex  *uint64     `json:"target_index,omitempty"`
	Stage        IDSyncStage `json:"stage"`
	Synced       bool        `json:"synced"`
}

// IDPeer is a disclosed peer in a /network/status answer.
type IDPeer struct {
	PeerID   string         `json:"peer_id"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// IDUnknownActivation is an activation that seated validators announce and the relay's software
// does not know. Seats of the network's Of seats announce it or run its version already. With
// UpgradeRequired the relay applies no block from Height on until it runs a release that knows the
// activation. Below Quorum nothing else in the answer changes: look for a release.
type IDUnknownActivation struct {
	Height          uint64 `json:"height"`
	ProtocolVersion uint32 `json:"protocol_version"`
	Seats           uint32 `json:"seats"`
	Of              uint32 `json:"of"`
	Quorum          uint32 `json:"quorum"`
	UpgradeRequired bool   `json:"upgrade_required"`
}

// IDNetworkStatusMetadata is the metadata of a /network/status answer. FinalizedHeight is nil on
// networks that do not enforce finality.
// Release is nil for a build without an exact stamp, IndexedLag for a relay (only an indexer
// answers it), and UnknownActivation while the relay knows every announced activation.
type IDNetworkStatusMetadata struct {
	ChainID           uint64               `json:"chain_id"`
	ProtocolVersion   uint32               `json:"protocol_version"`
	SoftwareVersion   string               `json:"software_version"`
	Release           *string              `json:"release,omitempty"`
	Round             uint64               `json:"round"`
	Seats             uint32               `json:"seats"`
	FinalizedHeight   *uint64              `json:"finalized_height,omitempty"`
	IndexedLag        *uint64              `json:"indexed_lag,omitempty"`
	UnknownActivation *IDUnknownActivation `json:"unknown_activation,omitempty"`
}

// IDNetworkStatus is a /network/status answer. Peers is nil when the node does not disclose its peers,
// and empty when it does and has none.
type IDNetworkStatus struct {
	CurrentBlockIdentifier BlockIdentifier         `json:"current_block_identifier"`
	CurrentBlockTimestamp  uint64                  `json:"current_block_timestamp"`
	GenesisBlockIdentifier BlockIdentifier         `json:"genesis_block_identifier"`
	SyncStatus             IDSyncStatus            `json:"sync_status"`
	Peers                  []IDPeer                `json:"peers,omitzero"`
	Metadata               IDNetworkStatusMetadata `json:"metadata"`
}

// IDReceivedKind is the kind of a credit in an /account/received answer. Any kind a later release
// adds is preserved as written.
type IDReceivedKind string

// The known kinds of /account/received rows.
const (
	ReceivedKindIssue         IDReceivedKind = "issue"
	ReceivedKindTransfer      IDReceivedKind = "transfer"
	ReceivedKindDonation      IDReceivedKind = "donation"
	ReceivedKindReward        IDReceivedKind = "reward"
	ReceivedKindAssetCreate   IDReceivedKind = "asset_create"
	ReceivedKindTimeLockClaim IDReceivedKind = "time_lock_claim"
	ReceivedKindHTLCClaim     IDReceivedKind = "htlc_claim"
	ReceivedKindHTLCRefund    IDReceivedKind = "htlc_refund"
	ReceivedKindSwap          IDReceivedKind = "swap"
)

// IDTransactionIdentifier names a transaction by its hash (64 lowercase hexadecimal digits).
type IDTransactionIdentifier struct {
	Hash string `json:"hash"`
}

// IDAmount is a decimal amount in base units together with its currency.
type IDAmount struct {
	Value    string     `json:"value"`
	Currency IDCurrency `json:"currency"`
}

// IDReceivedRow is one credit in an /account/received answer. Sender is nil for rows that have no
// sending account (such as issue, donation and reward).
type IDReceivedRow struct {
	BlockIdentifier       BlockIdentifier         `json:"block_identifier"`
	Timestamp             uint64                  `json:"timestamp"`
	TransactionIdentifier IDTransactionIdentifier `json:"transaction_identifier"`
	Index                 uint64                  `json:"index"`
	Kind                  IDReceivedKind          `json:"kind"`
	Address               string                  `json:"address"`
	Sender                *string                 `json:"sender,omitempty"`
	Amount                IDAmount                `json:"amount"`
}

// IDReceivedAnswer is an /account/received answer.
type IDReceivedAnswer struct {
	BlockIdentifier BlockIdentifier `json:"block_identifier"`
	Timestamp       uint64          `json:"timestamp"`
	Rows            []IDReceivedRow `json:"rows"`
	TotalCount      uint64          `json:"total_count"`
	NextOffset      *uint64         `json:"next_offset,omitempty"`
}

// Validator statuses in /validator, /validator/list and /validator/snapshot answers.
const (
	ValidatorStatusActive            = "active"
	ValidatorStatusResignedTemporary = "resigned_temporary"
	ValidatorStatusResignedPermanent = "resigned_permanent"
)

// IDValidatorKey is one key of a validator in /validator and /validator/list answers.
type IDValidatorKey struct {
	KeyID           string  `json:"key_id"`
	SinceHeight     uint64  `json:"since_height"`
	PublicKey       *string `json:"public_key,omitempty"`
	ActiveFromRound *uint64 `json:"active_from_round,omitempty"`
}

// IDValidatorKeys holds the consensus and node keys of a validator.
type IDValidatorKeys struct {
	Consensus        IDValidatorKey  `json:"consensus"`
	Node             IDValidatorKey  `json:"node"`
	PendingConsensus *IDValidatorKey `json:"pending_consensus,omitempty"`
}

// IDValidatorTerms holds a validator's current reward-sharing terms.
type IDValidatorTerms struct {
	ShareBasisPoints uint32 `json:"share_basis_points"`
	IntervalDays     uint32 `json:"interval_days"`
	PayoutAddress    string `json:"payout_address"`
	ChangeHeight     uint64 `json:"change_height"`
}

// IDValidatorRanking is a validator's place in the latest round snapshot. Rank is nil when the
// validator was not active at the snapshot. WithinCutoff is nil when an older node omits it.
type IDValidatorRanking struct {
	Round        uint64  `json:"round"`
	Rank         *uint32 `json:"rank,omitempty"`
	WithinCutoff *bool   `json:"within_cutoff,omitempty"`
	Seated       bool    `json:"seated"`
	VoteWeight   string  `json:"vote_weight"`
	Voters       uint64  `json:"voters"`
}

// IDValidatorAttestation is the newest valid attestation the node holds for a validator. Release
// is nil when omitted by an older node or an unstamped build.
type IDValidatorAttestation struct {
	Round           uint64  `json:"round"`
	SoftwareVersion string  `json:"software_version"`
	Release         *string `json:"release,omitempty"`
}

// IDValidatorResignation holds details of an automatic temporary resignation while it stands.
// EarliestRevokeHeight is nil when unavailable or null on the wire.
type IDValidatorResignation struct {
	Reason               string  `json:"reason"`
	Height               uint64  `json:"height"`
	LastInactiveRound    uint64  `json:"last_inactive_round"`
	EarliestRevokeHeight *uint64 `json:"earliest_revoke_height"`
}

// IDValidator is a validator record in /validator and /validator/list answers. Resignation is nil
// unless an automatic temporary resignation stands. VoteOffline is nil when omitted by an older
// relay or a view without a pool record (unknown).
type IDValidator struct {
	Name               string                  `json:"name"`
	Address            string                  `json:"address"`
	Status             string                  `json:"status"`
	Resignation        *IDValidatorResignation `json:"resignation,omitempty"`
	RegistrationHeight uint64                  `json:"registration_height"`
	Keys               IDValidatorKeys         `json:"keys"`
	Terms              *IDValidatorTerms       `json:"terms,omitempty"`
	Ranking            IDValidatorRanking      `json:"ranking"`
	Attestation        *IDValidatorAttestation `json:"attestation,omitempty"`
	VoteOffline        *bool                   `json:"vote_offline,omitempty"`
}

// IDValidatorAnswer is a /validator answer.
type IDValidatorAnswer struct {
	BlockIdentifier BlockIdentifier `json:"block_identifier"`
	Timestamp       uint64          `json:"timestamp"`
	Validator       IDValidator     `json:"validator"`
}

// IDValidatorPage is a /validator/list answer.
type IDValidatorPage struct {
	BlockIdentifier BlockIdentifier `json:"block_identifier"`
	Timestamp       uint64          `json:"timestamp"`
	Validators      []IDValidator   `json:"validators"`
	TotalCount      uint64          `json:"total_count"`
	NextOffset      *uint64         `json:"next_offset,omitempty"`
}

// IDRoundSeat is a seated validator in a /round/validators answer. ConsensusKeyID, VoteWeight and
// RankingRank are present on chains that count rounds by slot and nil on chains that count rounds
// by height or on older nodes.
type IDRoundSeat struct {
	Rank            uint32  `json:"rank"`
	Name            string  `json:"name"`
	Address         string  `json:"address"`
	ForgingPosition uint32  `json:"forging_position"`
	BlocksProduced  uint64  `json:"blocks_produced"`
	ConsensusKeyID  *string `json:"consensus_key_id,omitempty"`
	VoteWeight      *string `json:"vote_weight,omitempty"`
	RankingRank     *uint32 `json:"ranking_rank,omitempty"`
}

// IDRoundAnswer is a /round/validators answer.
type IDRoundAnswer struct {
	BlockIdentifier BlockIdentifier `json:"block_identifier"`
	Timestamp       uint64          `json:"timestamp"`
	Round           uint64          `json:"round"`
	FirstHeight     uint64          `json:"first_height"`
	Seats           uint32          `json:"seats"`
	Validators      []IDRoundSeat   `json:"validators"`
}

// IDValidatorRound is one round entry in a /validator/rounds answer. WithinCutoff is nil when an
// older indexer omits it. RankingRank and ConsensusKeyID are nil on chains that count rounds by
// height, and ConsensusKeyID is nil when the validator did not hold a seat.
type IDValidatorRound struct {
	Round                   uint64          `json:"round"`
	SnapshotBlockIdentifier BlockIdentifier `json:"snapshot_block_identifier"`
	SnapshotTimeMs          uint64          `json:"snapshot_time_ms"`
	SnapshotTimeSeconds     uint64          `json:"snapshot_time_seconds"`
	Rank                    uint32          `json:"rank"`
	WithinCutoff            *bool           `json:"within_cutoff,omitempty"`
	Seated                  bool            `json:"seated"`
	VoteWeight              string          `json:"vote_weight"`
	Voters                  uint64          `json:"voters"`
	RankingRank             *uint32         `json:"ranking_rank,omitempty"`
	ConsensusKeyID          *string         `json:"consensus_key_id,omitempty"`
}

// IDValidatorRounds is a /validator/rounds answer.
type IDValidatorRounds struct {
	BlockIdentifier BlockIdentifier    `json:"block_identifier"`
	Timestamp       uint64             `json:"timestamp"`
	Rounds          []IDValidatorRound `json:"rounds"`
	TotalCount      uint64             `json:"total_count"`
	NextOffset      *uint64            `json:"next_offset,omitempty"`
}

// IDValidatorProduction is what a validator produced in the 30-day window of a snapshot.
type IDValidatorProduction struct {
	Forged   uint64 `json:"forged"`
	Assigned uint64 `json:"assigned"`
}

// IDValidatorDeclarations is the declaration summary in a /validator/snapshot answer.
type IDValidatorDeclarations struct {
	Operator *string `json:"operator,omitempty"`
	Host     *string `json:"host,omitempty"`
	Country  *string `json:"country,omitempty"`
	Complete bool    `json:"complete"`
}

// IDValidatorPayouts is what a validator's voters received in the 30-day window of a snapshot.
type IDValidatorPayouts struct {
	Intervals    uint64  `json:"intervals"`
	Expected     string  `json:"expected"`
	Credited     string  `json:"credited"`
	WeightDays   string  `json:"weight_days"`
	PerWeightPPB *uint64 `json:"per_weight_ppb,omitempty"`
}

// IDSnapshotValidator is one validator entry in a /validator/snapshot answer. Resignation is nil
// unless an automatic temporary resignation stands.
type IDSnapshotValidator struct {
	Name               string                   `json:"name"`
	Address            string                   `json:"address"`
	Status             string                   `json:"status"`
	Resignation        *IDValidatorResignation  `json:"resignation,omitempty"`
	RegistrationHeight uint64                   `json:"registration_height"`
	Rank               *uint32                  `json:"rank,omitempty"`
	Seated             bool                     `json:"seated"`
	SeatedSeconds      uint64                   `json:"seated_seconds"`
	VoteWeight         string                   `json:"vote_weight"`
	Voters             uint64                   `json:"voters"`
	Production         IDValidatorProduction    `json:"production"`
	Declarations       *IDValidatorDeclarations `json:"declarations,omitempty"`
	Payouts            *IDValidatorPayouts      `json:"payouts,omitempty"`
	SelfFundedBP       uint32                   `json:"self_funded_bp"`
}

// IDValidatorSnapshotAnswer is a /validator/snapshot answer.
type IDValidatorSnapshotAnswer struct {
	BlockIdentifier  BlockIdentifier       `json:"block_identifier"`
	Timestamp        uint64                `json:"timestamp"`
	WindowDays       uint32                `json:"window_days"`
	Seats            uint32                `json:"seats"`
	BlockTimeSeconds uint32                `json:"block_time_seconds"`
	Source           string                `json:"source"`
	Validators       []IDSnapshotValidator `json:"validators"`
	TotalCount       uint64                `json:"total_count"`
	NextOffset       *uint64               `json:"next_offset,omitempty"`
}

// IDIndexerRelayView is the relay as an indexer last saw it.
type IDIndexerRelayView struct {
	TipIndex uint64 `json:"tip_index"`
	Synced   bool   `json:"synced"`
}

// IDEventRange is the retained range of an indexer's event stream.
type IDEventRange struct {
	OldestID uint64 `json:"oldest_id"`
	NewestID uint64 `json:"newest_id"`
}

// IDSealing is the history cleanup progress reported by an indexer.
type IDSealing struct {
	PrimaryCursor uint64 `json:"primary_cursor"`
	IndexCursor   uint64 `json:"index_cursor"`
	Lag           uint64 `json:"lag"`
}

// IDIndexerStatus is an /indexer/status answer. Release is nil when omitted by an older indexer or
// an unstamped build.
type IDIndexerStatus struct {
	ChainID                uint64              `json:"chain_id"`
	GenesisHash            string              `json:"genesis_hash"`
	CeremonyID             string              `json:"ceremony_id"`
	IndexedBlockIdentifier BlockIdentifier     `json:"indexed_block_identifier"`
	IndexedTimestamp       uint64              `json:"indexed_timestamp"`
	State                  string              `json:"state"`
	Relay                  *IDIndexerRelayView `json:"relay,omitempty"`
	Events                 *IDEventRange       `json:"events,omitempty"`
	SoftwareVersion        string              `json:"software_version"`
	Release                *string             `json:"release,omitempty"`
	Sealing                *IDSealing          `json:"sealing,omitempty"`
}
