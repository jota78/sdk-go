package iceroot

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// What the vote library answers is the same after a trip through the types of this package.
func TestVoteAnswersKeepEveryValueWhenStored(t *testing.T) {
	ctx := t.Context()
	s := testSDK(t)
	text := func(v any) string {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// stored reads answer into typed, writes it, and compares both as JSON values.
	stored := func(what string, answer json.RawMessage, typed any) string {
		t.Helper()
		if err := json.Unmarshal(answer, typed); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		written := text(typed)
		var want, got any
		if err := json.Unmarshal(answer, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(written), &got); err != nil {
			t.Fatal(err)
		}
		if at := voteDifference(want, got, what); at != "" {
			t.Fatal(at)
		}
		return written
	}

	snapshot := makeVoteSnapshot(30)
	rules := VoteRules{MinEntries: 20, MaxEntries: 53, MaxEntryBasisPoints: 500, MaxBytes: 1280, Names: "lowercase-letters"}
	// A later snapshot in which picks fall short in different ways.
	later := makeVoteSnapshot(30)
	for i := range later.Records {
		switch i % 5 {
		case 0:
			later.Records[i].SeatedDaysInWindow = votePtr(uint32(2))
		case 1:
			later.Records[i].Production = &VoteProduction{Forged: 100, Assigned: 1000}
		case 2:
			later.Records[i].Penalties = &VotePenalties{JailedInWindow: true, Ever: true}
		case 3:
			later.Records[i].Status, later.Records[i].Seated, later.Records[i].Rank = "resigned-temporary", false, nil
		}
	}
	values := 0
	for _, mode := range []string{"diversity", "reliability", "maximum-rewards", "support-newcomers"} {
		answer, err := s.Vote(ctx, "select", text(snapshot), text(VoteSelectRequest{Mode: mode, Account: "holder", Count: 20, Draw: 1, Rules: rules}), "")
		if err != nil {
			t.Fatal(err)
		}
		var selection VoteSelection
		written := stored(mode+" select", answer, &selection)

		fresh, err := s.Vote(ctx, "check", string(answer), text(later), "")
		if err != nil {
			t.Fatal(err)
		}
		fromStored, err := s.Vote(ctx, "check", written, text(later), "")
		if err != nil {
			t.Fatal(err)
		}
		if string(fresh) != string(fromStored) {
			t.Fatalf("%s: the stored choice is checked differently", mode)
		}
		var findings []VoteFinding
		stored(mode+" check", fresh, &findings)
		candidates, err := s.Vote(ctx, "evaluate", text(later), mode, "")
		if err != nil {
			t.Fatal(err)
		}
		var evaluated []VoteCandidate
		stored(mode+" evaluate", candidates, &evaluated)
		for _, candidate := range evaluated {
			for _, reason := range candidate.Reasons {
				values += len(reason.Fields)
			}
			for _, shortfall := range candidate.Shortfalls {
				values += len(shortfall.Fields)
			}
		}
	}
	if values == 0 {
		t.Fatal("no reason or shortfall had a value of its own")
	}
	// A reason made or changed by hand is written as it stands.
	if got := text(VoteReason{Kind: "drawn", Text: "x", Fields: map[string]json.RawMessage{"weight": json.RawMessage(`"5"`)}}); got != `{"kind":"drawn","text":"x","weight":"5"}` {
		t.Fatal(got)
	}
	if got := text(VoteShortfall{Kind: "offline", Text: "y"}); got != `{"kind":"offline","text":"y"}` {
		t.Fatal(got)
	}
}

// voteDifference names the first place where two JSON values differ. A member that is null counts as
// absent: the two notices of a selection are left out when there is none.
func voteDifference(want, got any, at string) string {
	switch want := want.(type) {
	case map[string]any:
		other, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: %v became %v", at, want, got)
		}
		for name := range other {
			if _, known := want[name]; !known {
				return fmt.Sprintf("%s.%s was added", at, name)
			}
		}
		for name, value := range want {
			if value == nil && other[name] == nil {
				continue
			}
			if d := voteDifference(value, other[name], at+"."+name); d != "" {
				return d
			}
		}
		return ""
	case []any:
		other, ok := got.([]any)
		if !ok || len(other) != len(want) {
			return fmt.Sprintf("%s: %v became %v", at, want, got)
		}
		for i := range want {
			if d := voteDifference(want[i], other[i], fmt.Sprintf("%s[%d]", at, i)); d != "" {
				return d
			}
		}
		return ""
	}
	if !reflect.DeepEqual(want, got) {
		return fmt.Sprintf("%s: %v became %v", at, want, got)
	}
	return ""
}
