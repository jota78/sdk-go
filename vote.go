package iceroot

import (
	"context"
	"encoding/json"
)

// VoteShortfallOffline is the shortfall kind emitted by SDK.Vote("evaluate", ...) and
// SDK.Vote("check", ...) when a validator record is marked VoteOffline.
const VoteShortfallOffline = "offline"

// VoteProduction is a validator's block production in the vote snapshot window.
type VoteProduction struct {
	Forged   uint64 `json:"forged"`
	Assigned uint64 `json:"assigned"`
}

// VotePenalties is a validator's penalty record in a VoteSnapshot.
type VotePenalties struct {
	JailedInWindow       bool `json:"jailedInWindow"`
	EquivocationInWindow bool `json:"equivocationInWindow"`
	Ever                 bool `json:"ever"`
}

// VoteDeclarations is a validator's operator, hosting and country declarations in a VoteSnapshot.
type VoteDeclarations struct {
	Operator *string `json:"operator"`
	Hosting  *string `json:"hosting"`
	Country  *string `json:"country"`
	Complete bool    `json:"complete"`
}

// VotePayouts is a validator's measured voter payouts in a VoteSnapshot.
type VotePayouts struct {
	PerUnitWeight string `json:"perUnitWeight"`
	Intervals     uint32 `json:"intervals"`
}

// VoteValidatorRecord is one validator in a VoteSnapshot (canonical camelCase JSON schema of the
// vote library). VoteOffline is optional: true marks a validator that the relay reports would be
// refused under its offline rule (vote_offline on /validator or /validator/list); nil omits
// "voteOffline" from JSON, leaves the state unknown, and leaves draws unchanged.
type VoteValidatorRecord struct {
	Name               string            `json:"name"`
	Address            string            `json:"address"`
	Rank               *uint32           `json:"rank"`
	Seated             bool              `json:"seated"`
	Status             string            `json:"status"`
	RegisteredHeight   *string           `json:"registeredHeight"`
	SeatedDaysInWindow *uint32           `json:"seatedDaysInWindow"`
	VoteWeight         string            `json:"voteWeight"`
	Voters             uint32            `json:"voters"`
	Production         *VoteProduction   `json:"production"`
	Penalties          *VotePenalties    `json:"penalties"`
	Declarations       *VoteDeclarations `json:"declarations"`
	Payouts            *VotePayouts      `json:"payouts"`
	SelfFundedWeightBP *uint16           `json:"selfFundedWeightBp"`
	VoteOffline        *bool             `json:"voteOffline,omitempty"`
}

// VoteSnapshot is the validator snapshot passed to SDK.Vote operations.
type VoteSnapshot struct {
	Height           string                `json:"height"`
	WindowDays       uint32                `json:"windowDays"`
	Seats            uint32                `json:"seats"`
	BlockTimeSeconds uint32                `json:"blockTimeSeconds"`
	Source           string                `json:"source"`
	Records          []VoteValidatorRecord `json:"records"`
}

// VoteRules are the network's vote rules for SDK.Vote("select", ...) and SDK.Vote("validate", ...).
type VoteRules struct {
	MinEntries          uint8  `json:"minEntries"`
	MaxEntries          uint8  `json:"maxEntries"`
	MaxEntryBasisPoints uint16 `json:"maxEntryBasisPoints"`
	MaxBytes            uint32 `json:"maxBytes"`
	Names               string `json:"names"`
	ValidatorsMayVote   bool   `json:"validatorsMayVote"`
}

// VoteSelectRequest is the request argument to SDK.Vote("select", ...).
type VoteSelectRequest struct {
	Mode    string    `json:"mode"`
	Account string    `json:"account"`
	Count   uint8     `json:"count"`
	Draw    uint32    `json:"draw"`
	Rules   VoteRules `json:"rules"`
}

// VoteReason is one reason line returned by SDK.Vote.
type VoteReason struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Fields holds the other values of this kind by their JSON names, such as "rank" or "weight".
	// They are read and written beside Kind and Text.
	Fields map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON reads a reason with the values of its kind.
func (r *VoteReason) UnmarshalJSON(data []byte) error {
	return readVoteLine(data, &r.Kind, &r.Text, &r.Fields)
}

// MarshalJSON writes a reason with the values of its kind.
func (r VoteReason) MarshalJSON() ([]byte, error) {
	return writeVoteLine(r.Kind, r.Text, r.Fields)
}

// VoteShortfall is one shortfall returned by SDK.Vote("evaluate", ...) or SDK.Vote("check", ...).
// Kind identifies the shortfall (such as VoteShortfallOffline, "resigned", or "not-in-snapshot");
// Text is the review sentence from the vote library.
type VoteShortfall struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Fields holds the other values of this kind by their JSON names, such as "days" or "minimum".
	// They are read and written beside Kind and Text.
	Fields map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON reads a shortfall with the values of its kind.
func (v *VoteShortfall) UnmarshalJSON(data []byte) error {
	return readVoteLine(data, &v.Kind, &v.Text, &v.Fields)
}

// MarshalJSON writes a shortfall with the values of its kind.
func (v VoteShortfall) MarshalJSON() ([]byte, error) {
	return writeVoteLine(v.Kind, v.Text, v.Fields)
}

// readVoteLine reads one reason or shortfall: its kind, its text, and every other member as it is.
func readVoteLine(data []byte, kind, text *string, fields *map[string]json.RawMessage) error {
	var line struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &line); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	delete(members, "kind")
	delete(members, "text")
	if len(members) == 0 {
		members = nil
	}
	*kind, *text, *fields = line.Kind, line.Text, members
	return nil
}

// writeVoteLine is the reverse of readVoteLine.
func writeVoteLine(kind, text string, fields map[string]json.RawMessage) ([]byte, error) {
	line := make(map[string]any, len(fields)+2)
	for name, value := range fields {
		line[name] = value
	}
	line["kind"], line["text"] = kind, text
	return json.Marshal(line)
}

// VotePick is one picked validator in a VoteSelection.
type VotePick struct {
	Validator   string       `json:"validator"`
	BasisPoints uint16       `json:"basisPoints"`
	Source      string       `json:"source"`
	Step        uint32       `json:"step"`
	Reasons     []VoteReason `json:"reasons"`
}

// VoteSelection is the result of SDK.Vote("select", ...).
type VoteSelection struct {
	LibraryVersion string     `json:"libraryVersion"`
	Mode           string     `json:"mode"`
	Account        string     `json:"account"`
	SnapshotHeight string     `json:"snapshotHeight"`
	SnapshotSource string     `json:"snapshotSource"`
	Draw           uint32     `json:"draw"`
	Requested      uint8      `json:"requested"`
	Rules          VoteRules  `json:"rules"`
	Seed           string     `json:"seed"`
	Pool           uint32     `json:"pool"`
	ToppedUp       uint32     `json:"toppedUp"`
	Entries        []VotePick `json:"entries"`
	SizeNotice     *string    `json:"sizeNotice,omitempty"`
	TopUpNotice    *string    `json:"topUpNotice,omitempty"`
}

// VoteCandidate is one validator evaluation returned by SDK.Vote("evaluate", ...).
type VoteCandidate struct {
	Validator  string          `json:"validator"`
	Eligible   bool            `json:"eligible"`
	Weight     string          `json:"weight"`
	Reasons    []VoteReason    `json:"reasons"`
	Shortfalls []VoteShortfall `json:"shortfalls"`
}

// VoteFinding is one pick check returned by SDK.Vote("check", ...).
type VoteFinding struct {
	Validator  string          `json:"validator"`
	StillMeets bool            `json:"stillMeets"`
	Reasons    []VoteReason    `json:"reasons"`
	Shortfalls []VoteShortfall `json:"shortfalls"`
	Why        string          `json:"why"`
}

// Vote calls the Rust vote library. Structured arguments use its canonical JSON schema (see
// VoteSnapshot, VoteValidatorRecord, VoteSelectRequest, VoteSelection, VoteCandidate and
// VoteFinding). first, second and third follow the shared binding: select(snapshot, request),
// evaluate(snapshot, mode), check(selection, snapshot), validate(entries, rules, voter),
// split(validators), voter(snapshot, address), or validateSnapshot(snapshot).
func (s *SDK) Vote(ctx context.Context, operation, first, second, third string) (json.RawMessage, error) {
	var out json.RawMessage
	err := s.call(ctx, "vote", map[string]any{"operation": operation, "first": first, "second": second, "third": third}, &out)
	return out, err
}
