package memoryapp

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func standingProjectEntry(t *testing.T, id, text, project string) Entry {
	t.Helper()
	e := standingEntry(t, id, text, true)
	e.record.Subjects = []string{"project:" + project}
	return e
}

func standingProjectCandidates(v *Version, batch []Entry, projects []string) ([]proto.AssistantEntry, StandingTurn, PinSnapshot) {
	scene := NewScene("", "work", projects, "").WithCallerScene(wire.MemoryCallerSceneOwnerLeader)
	f := NewAssembly(scene, RoleStanding, "").WithSource("", true, nil, true).
		WithMemory(true, [4]string{}, false, "leader", time.Time{}, "English", nil).WithBudget(StandingDefault, true)
	extUse := func(e proto.AssistantEntry) sceneuse.InfoUse {
		return ExtensionInfoUse(e, true, func(string) ([]string, bool) { return nil, true }, func(c []string) ([]string, bool) { return c, true })
	}
	turn := v.Begin()
	selected, snap := turn.Select(batch)
	entries, info := Sources(nil, StandingOnly(selected), scene, "English", nil, extUse)
	permitted, _ := SelectEntries(entries, f, info, func(u sceneuse.InfoUse, s sceneuse.Scene) sceneuse.UsageRule {
		return sceneuse.BaseUsage(u, s, sceneuse.Grant{})
	})
	return permitted, turn, snap
}

func runStandingProjectTurn(v *Version, batch []Entry, projects []string) (string, []string) {
	permitted, turn, snap := standingProjectCandidates(v, batch, projects)
	section, delivered := StandingAll(permitted, "English")
	turn.Remember(snap, delivered)
	return section, EntryIDs(delivered)
}

func TestStandingPinsRecheckCurrentProjects(t *testing.T) {
	p := ExtensionEntryIDPrefix
	a := standingProjectEntry(t, "rule-z", "Use short summaries", "alpha")
	b := standingProjectEntry(t, "rule-b", "Verify links before sending", "beta")
	c := standingProjectEntry(t, "rule-a", "List follow-up dates", "beta")
	d := standingProjectEntry(t, "rule-m", "Always include test evidence", "alpha")
	blocked := standingProjectEntry(t, "rule-excluded", "Never carry this rule into alpha", "alpha")
	blocked.where = &proto.AssistantEntryWhere{
		Mode:     proto.AssistantEntryApplicabilityAny,
		Excluded: []proto.AssistantEntryPlace{{Kind: proto.AssistantEntryPlaceProject, ID: "alpha"}},
	}
	note := standingEntry(t, "note-a", "A non-standing project note", false)
	batch := []Entry{a, b, c, d, blocked, note}
	reversed := slices.Clone(batch)
	slices.Reverse(reversed)
	narrow, wide := []string{"alpha"}, []string{"alpha", "beta"}
	wantNarrow := []string{p + "rule-z", p + "rule-m"}
	wantWide := []string{p + "rule-a", p + "rule-b", p + "rule-z", p + "rule-m"}

	var v Version
	first, got := runStandingProjectTurn(&v, batch, narrow)
	if !slices.Equal(got, wantNarrow) {
		t.Fatalf("initial project scope delivered %v, want %v", got, wantNarrow)
	}
	opening := v.state.Load()
	expanded, got := runStandingProjectTurn(&v, batch, wide)
	if !slices.Equal(got, wantWide) {
		t.Fatalf("expanded project scope delivered %v, want %v", got, wantWide)
	}
	if section, got := runStandingProjectTurn(&v, reversed, wide); section != expanded || !slices.Equal(got, wantWide) {
		t.Fatalf("reversed input changed the expanded section: got %v and %q, want %v and %q", got, section, wantWide, expanded)
	}
	if section, got := runStandingProjectTurn(&v, reversed, narrow); section != first || !slices.Equal(got, wantNarrow) {
		t.Fatalf("narrowed project scope delivered %v and %q, want %v and %q", got, section, wantNarrow, first)
	}
	if v.state.Load() != opening {
		t.Fatal("project scope changes replaced the original pin")
	}
}

func TestStandingPinsKeepExactBudgetPriority(t *testing.T) {
	a := standingProjectEntry(t, "rule-a", "Summarize decisions clearly", "alpha")
	b := standingProjectEntry(t, "rule-b", "Verify links", "beta")
	batch := []Entry{b, a}
	pin := []proto.AssistantEntry{a.Assistant("English")}
	pair := []proto.AssistantEntry{b.Assistant("English"), pin[0]}
	pinSection, _ := StandingWithActiveRecall(pin, "English", StandingDefault, false)
	unpinnedSection, _ := StandingWithActiveRecall(pair[:1], "English", StandingDefault, false)
	pairSection, _ := StandingWithActiveRecall(pair, "English", StandingDefault, false)
	oldPinBytes := len(pinSection)
	wide := []string{"alpha", "beta"}
	for _, tc := range []struct {
		name     string
		projects []string
	}{
		{"initially denied", []string{"alpha"}},
		{"initially over budget", wide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v Version
			permitted, turn, snap := standingProjectCandidates(&v, batch, tc.projects)
			section, kept := StandingWithActiveRecall(permitted, "English", oldPinBytes, false)
			if section != pinSection || !slices.Equal(EntryIDs(kept), EntryIDs(pin)) {
				t.Fatalf("opening budget kept %v and rendered %q, want only the pin", EntryIDs(kept), section)
			}
			turn.Remember(snap, kept)
			for _, input := range [][]Entry{batch, {a, b}} {
				permitted, _, _ = standingProjectCandidates(&v, input, wide)
				for _, want := range []struct {
					limit   int
					section string
					entries []proto.AssistantEntry
				}{
					{oldPinBytes - 1, unpinnedSection, pair[:1]},
					{oldPinBytes, pinSection, pin},
					{len(pairSection) - 1, pinSection, pin},
					{len(pairSection), pairSection, pair},
				} {
					section, kept := StandingWithActiveRecall(permitted, "English", want.limit, false)
					if section != want.section || len(section) > want.limit || !slices.Equal(EntryIDs(kept), EntryIDs(want.entries)) {
						t.Fatalf("budget %d kept %v and rendered %q, want %v and %q", want.limit, EntryIDs(kept), section, EntryIDs(want.entries), want.section)
					}
				}
			}
		})
	}
}

func TestStandingDuplicateIDsKeepOneCanonicalRule(t *testing.T) {
	pin := standingProjectEntry(t, "rule-z", "Include test evidence", "alpha")
	winner := standingProjectEntry(t, "rule-a", "Confirm dates before sending", "beta")
	duplicate := standingProjectEntry(t, "rule-a", "Verify links before sending", "alpha")
	otherScope := standingProjectEntry(t, "rule-a", "Confirm dates before sending", "gamma")
	other := standingProjectEntry(t, "rule-m", "List follow-up dates", "beta")
	forward := []Entry{pin, duplicate, otherScope, other, winner}
	reversed := slices.Clone(forward)
	slices.Reverse(reversed)
	narrow, wide := []string{"alpha"}, []string{"alpha", "beta"}
	wantSection, wantRows := StandingAll([]proto.AssistantEntry{winner.Assistant("English"), other.Assistant("English"), pin.Assistant("English")}, "English")
	wantIDs := EntryIDs(wantRows)

	for _, input := range [][]Entry{forward, reversed} {
		var v Version
		if section, ids := runStandingProjectTurn(&v, input, wide); section != wantSection || !slices.Equal(ids, wantIDs) {
			t.Errorf("first turn delivered %v and %q, want %v and %q", ids, section, wantIDs, wantSection)
		}
	}

	var v Version
	if _, ids := runStandingProjectTurn(&v, forward, narrow); !slices.Equal(ids, []string{ExtensionEntryIDPrefix + pin.ID()}) {
		t.Errorf("original project scope delivered %v, want only the original pin", ids)
	}
	state := v.state.Load()
	// A discarded copy does not change the standing version.
	for _, input := range [][]Entry{forward, reversed, {pin, other, winner}} {
		if section, ids := runStandingProjectTurn(&v, input, wide); section != wantSection || !slices.Equal(ids, wantIDs) {
			t.Errorf("expanded project scope delivered %v and %q, want %v and %q", ids, section, wantIDs, wantSection)
		}
		if v.state.Load() != state {
			t.Fatal("reordering or removing a discarded copy changed the pin")
		}
	}
}

func TestStandingPinsProjectScopeProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "count")
		initial := rapid.IntRange(0, n-1).Draw(rt, "initial access")
		expanded := rapid.IntRange(initial+1, n).Draw(rt, "expanded access")
		narrowed := rapid.IntRange(0, initial).Draw(rt, "narrowed access")
		projects := []string{"unrelated"}
		var batch []Entry
		var ids []string
		for i := range n {
			id := "rule-" + strconv.Itoa(i)
			projects = append(projects, id)
			batch = append(batch, standingProjectEntry(t, id, "Standing project rule "+id, id))
			ids = append(ids, ExtensionEntryIDPrefix+id)
		}
		opening := rapid.Permutation(batch).Draw(rt, "opening order")
		first := rapid.Permutation(batch).Draw(rt, "first later order")
		second := rapid.Permutation(batch).Draw(rt, "second later order")

		var v Version
		_, pins := runStandingProjectTurn(&v, opening, projects[:initial+1])
		if got := slices.Sorted(slices.Values(pins)); !slices.Equal(got, ids[:initial]) {
			rt.Fatalf("opening selection got %v, want %v", got, ids[:initial])
		}
		state := v.state.Load()
		section, got := runStandingProjectTurn(&v, first, projects[:expanded+1])
		if sorted := slices.Sorted(slices.Values(got)); !slices.Equal(sorted, ids[:expanded]) {
			rt.Fatalf("expanded access got %v, want %v", sorted, ids[:expanded])
		}
		if !slices.Equal(got[len(got)-len(pins):], pins) {
			rt.Fatalf("expanded selection %v did not retain pin order %v", got, pins)
		}
		if replay, replayIDs := runStandingProjectTurn(&v, second, projects[:expanded+1]); replay != section || !slices.Equal(replayIDs, got) {
			rt.Fatalf("permuted input changed the expanded selection: %v became %v", got, replayIDs)
		}
		_, got = runStandingProjectTurn(&v, second, projects[:narrowed+1])
		want := slices.DeleteFunc(slices.Clone(pins), func(id string) bool {
			return !slices.Contains(ids[:narrowed], id)
		})
		if !slices.Equal(got, want) {
			rt.Fatalf("narrowed access got %v, want %v", got, want)
		}
		if v.state.Load() != state {
			rt.Fatal("unchanged standing content replaced the original pin")
		}
	})
}
