package iceroot

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// IDTimeLockWindow is the earliest unlock slot a time-locked transfer may name, as the node judges
// it, and the clock that gives it.
//
// The node does not compare an entry's unlock slot with the slot of the next block: it compares it
// with the LAST slot of the round of the pool's clock (assets.md, the "slot" row of the context
// table), and never with a slot below the tip's slot plus 1 (the earliest slot the next block can
// have). The round is chosen first, from the wall clock alone; the tip's floor is applied to the
// slot that gives. A round holds RoundSlots slots (the network's activeValidators), BlockTime
// seconds each, so on a network with 53 seats "unlock in 20 slots" is refused as
// unlock_not_in_future for most of every round, and an entry must name a slot after the end of the
// round the pool is in. At the last slot of a round, with the tip there too, the node's slot is the
// tip's plus 1 (the first slot of the next round), so the earliest slot is the tip's plus 2. Slots
// count from the network's epoch (slot 0 starts the first round).
//
// A window is for the moment it was read. Read it again before signing, and when the signature
// comes later (a device that confirms in person, a multisig) choose SafeUnlockSlot, which still
// holds if the pool's clock enters the next round meanwhile. The pool also re-checks its
// time-locked transfers at every new tip and evicts those whose slot the round has reached.
type IDTimeLockWindow struct {
	// TipSlot is the slot of the chain's tip block.
	TipSlot uint64
	// ClockSlot is the slot of the clock the window was read with, never below TipSlot+1. The round
	// the node judges is the wall clock's, before that floor (see IDTimeLockWindow).
	ClockSlot uint64
	// RoundSlots is the number of slots in a round (activeValidators).
	RoundSlots uint32
	// BlockTime is the seconds in a slot.
	BlockTime uint32
	// EpochUnix is the network's epoch, in seconds since 1970.
	EpochUnix int64
	// EarliestUnlockSlot is the first slot after the slot the node judges a transfer at: the last
	// slot of the wall clock's round, or the tip's slot plus 1 if that is later. It is the smallest
	// unlock slot the node takes now.
	EarliestUnlockSlot uint64
	// SafeUnlockSlot is EarliestUnlockSlot plus one round: the smallest slot that is still taken if
	// the clock enters the next round before the transaction reaches the node.
	SafeUnlockSlot uint64
}

// NewTimeLockWindow computes the window from the network's epoch (epochUnix, seconds), the slot
// length blockTime (seconds) and the round length roundSlots, the timestamp of the tip block (tipMs,
// milliseconds since 1970, the networkStatus answer's current_block_timestamp) and the clock's
// time (nowMs, milliseconds).
func NewTimeLockWindow(epochUnix int64, blockTime, roundSlots uint32, tipMs, nowMs int64) (IDTimeLockWindow, error) {
	if blockTime == 0 || roundSlots == 0 {
		return IDTimeLockWindow{}, &Error{Code: "InvalidArgument", Message: "the block time and the round length must be above zero"}
	}
	slotOf := func(ms int64) uint64 {
		seconds := ms / 1000
		if seconds <= epochUnix {
			return 0
		}
		return uint64(seconds-epochUnix) / uint64(blockTime)
	}
	w := IDTimeLockWindow{TipSlot: slotOf(tipMs), RoundSlots: roundSlots, BlockTime: blockTime, EpochUnix: epochUnix}
	wall := slotOf(nowMs)
	w.ClockSlot = max(wall, w.TipSlot+1)
	n := uint64(roundSlots)
	// The node chooses the round of the wall clock's slot, then applies the floor of the tip's slot
	// plus 1 to the last slot of that round.
	lastOfRound := (wall/n+1)*n - 1
	w.EarliestUnlockSlot = max(lastOfRound, w.TipSlot+1) + 1
	w.SafeUnlockSlot = w.EarliestUnlockSlot + n
	return w, nil
}

// TimeLockWindow reads the relay's configuration and the network's status, and holds one to the
// other: the earliest unlock slot a time-locked transfer may name now. Pass the current time
// (time.Now()).
func (r *IDRelay) TimeLockWindow(ctx context.Context, t *Transport, now time.Time) (IDTimeLockWindow, error) {
	var configuration struct {
		EpochUnix int64 `json:"epoch_unix"`
		Milestone struct {
			BlockTime uint32 `json:"blockTime"`
			Active    uint32 `json:"activeValidators"`
		} `json:"milestone"`
	}
	_, stated, err := r.Raw(ctx, t, "networkConfiguration", nil)
	if err != nil {
		return IDTimeLockWindow{}, err
	}
	if err = json.Unmarshal(stated, &configuration); err != nil || configuration.Milestone.BlockTime == 0 || configuration.Milestone.Active == 0 {
		return IDTimeLockWindow{}, &Error{Code: "BadResponse", Message: "the relay's configuration does not state the block time and the validators of a round"}
	}
	_, body, err := r.Raw(ctx, t, "networkStatus", nil)
	if err != nil {
		return IDTimeLockWindow{}, err
	}
	var status struct {
		Timestamp int64 `json:"current_block_timestamp"`
	}
	if err = json.Unmarshal(body, &status); err != nil || status.Timestamp <= 0 {
		return IDTimeLockWindow{}, &Error{Code: "BadResponse", Message: "the network status does not carry the tip's timestamp"}
	}
	return NewTimeLockWindow(configuration.EpochUnix, configuration.Milestone.BlockTime, configuration.Milestone.Active, status.Timestamp, now.UnixMilli())
}

// SlotAt returns the slot that holds the instant at (0 for an instant before the epoch).
func (w IDTimeLockWindow) SlotAt(at time.Time) uint64 {
	seconds := at.Unix()
	if seconds <= w.EpochUnix || w.BlockTime == 0 {
		return 0
	}
	return uint64(seconds-w.EpochUnix) / uint64(w.BlockTime)
}

// SlotTime returns the time at which slot starts: the epoch plus the slot times the block time.
func (w IDTimeLockWindow) SlotTime(slot uint64) time.Time {
	return time.Unix(w.EpochUnix+int64(slot)*int64(w.BlockTime), 0).UTC()
}

// UnlockSlotAt returns the slot to name for an entry that should unlock at the instant at: the
// first slot that starts at or after at, but never earlier than SafeUnlockSlot when safe is true
// (EarliestUnlockSlot otherwise). A wallet that offers "unlock in 1 minute" gets the node's
// earliest slot when a minute is too soon, and says so by comparing the slot's time with at.
func (w IDTimeLockWindow) UnlockSlotAt(at time.Time, safe bool) uint64 {
	slot := w.SlotAt(at)
	if w.SlotTime(slot).Before(at) {
		slot++
	}
	floor := w.EarliestUnlockSlot
	if safe {
		floor = w.SafeUnlockSlot
	}
	return max(slot, floor)
}

// Check refuses, as BuildRefused with the problem "unlock-not-in-future" (the node's
// unlock_not_in_future), the entries whose unlock slot the node would not take now. The refusal
// names the earliest slot and its time.
func (w IDTimeLockWindow) Check(entries []IDTimeLockEntry) error {
	for i, entry := range entries {
		if uint64(entry.UnlockSlot) < w.EarliestUnlockSlot {
			return buildRefused(fmt.Sprintf(
				"entry %d unlocks at slot %d, but the node takes a time lock only after the end of the current round: the earliest slot is %d (%s); nothing was built",
				i, entry.UnlockSlot, w.EarliestUnlockSlot, w.SlotTime(w.EarliestUnlockSlot).Format(time.RFC3339)), "unlock-not-in-future")
		}
	}
	return nil
}
