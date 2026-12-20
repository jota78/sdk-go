package iceroot

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// IDLockQuery says "Limit zero asks for the node's default page". The first page is read that way,
// and so is the next page of the same query (Offset from NextOffset, Limit still zero).
func TestAccountLocksNextPageWithTheDefaultLimit(t *testing.T) {
	e := newTNEnv(t)
	ctx := t.Context()
	alice, bob := e.account("alice"), e.account("bob")
	currency := map[string]any{"symbol": "GOLD", "decimals": 6, "metadata": map[string]any{"asset_id": strings.Repeat("a1", 32)}}
	page := func(from, count int) []any {
		locks := make([]any, 0, count)
		for i := from; i < from+count; i++ {
			locks = append(locks, map[string]any{
				"lock_id": fmt.Sprintf("%064x", i+1), "kind": "time-lock", "role": "recipient", "currency": currency, "amount": "5000000",
				"sender": alice.Address, "recipient": bob.Address, "claimable_now": true,
			})
		}
		return locks
	}

	e.relay.set("/account/locks", tnAnswer(map[string]any{"locks": page(0, 100), "total_count": 150, "next_offset": 100}))
	first, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Role: LockRoleRecipient})
	if err != nil {
		t.Fatalf("the first page: %v", err)
	}
	if len(first.Locks) != 100 || first.TotalCount != 150 || first.NextOffset == nil || *first.NextOffset != 100 {
		t.Fatalf("the first page: %d locks, total %d, next %v", len(first.Locks), first.TotalCount, first.NextOffset)
	}

	e.relay.set("/account/locks", tnAnswer(map[string]any{"locks": page(100, 50), "total_count": 150}))
	second, err := e.idRelay.AccountLocks(ctx, e.transport, bob.Address, IDLockQuery{Role: LockRoleRecipient, Offset: *first.NextOffset})
	if err != nil {
		t.Fatalf("the next page with the default limit: %v", err)
	}
	var asked map[string]any
	if err = json.Unmarshal([]byte(e.relay.last("/account/locks").Body), &asked); err != nil {
		t.Fatal(err)
	}
	if asked["offset"] != float64(100) || asked["limit"] != float64(100) {
		t.Fatalf("the next page asked for offset %v limit %v, not 100 and 100", asked["offset"], asked["limit"])
	}
	if len(second.Locks) != 50 {
		t.Fatalf("the second page has %d locks, not 50", len(second.Locks))
	}
}
