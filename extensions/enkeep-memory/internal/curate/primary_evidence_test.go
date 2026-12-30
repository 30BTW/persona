package curate

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"testing"
)

func TestPrimaryEvidenceFloor(t *testing.T) {
	st := &store.State{}
	for _, f := range []entry.Facet{entry.Tools, entry.World, entry.People, entry.Persona} {
		e := &entry.Entry{Facet: f, Grain: entry.Action, Count: 1, Status: entry.Candidate, Flags: []string{"durable"}, Evidence: []entry.Evidence{{Role: "tool", Quote: "Missing format", Source: entry.SrcTools}}, Kinds: []string{entry.SrcTools}, Pitfall: "Missing format", Fix: "Supply format"}
		for _, mode := range []string{ApplicabilityMergeOn, ApplicabilityMergeOff} {
			d, _ := SettleWithMode(st, e, Tally{For: []occurrence{{"example", "2025-01-01"}}}, "2025-01-01", mode)
			if d.Status != entry.Candidate {
				t.Fatalf("%s/%s: %s", f, mode, d.Status)
			}
		}
		e.Count = 2
		if st.NeedsCorroboration(e, 0) {
			t.Fatalf("%s: independent sightings blocked", f)
		}
		e.Count = 1
		for _, auth := range []entry.SpeakerAuthority{entry.AuthDirectSelfStatement, entry.AuthDirectSelfCorrection, entry.AuthUserConfirmedSeed} {
			e.Evidence = []entry.Evidence{{Authority: auth, Who: entry.WhoSelf, Role: "user", Source: entry.SrcAssistant, Quote: "Use the supplied format"}}
			if st.NeedsCorroboration(e, 0) {
				t.Fatalf("%s: explicit %s blocked", f, auth)
			}
		}
	}
}

func TestObserveDiagnosticReplayAndIndependentSightings(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	observe := func(key, text, ref, day string, seq int) string {
		return c.Observe(&entry.Entry{Facet: entry.Tools, Flags: []string{entry.ToolErrorFlagPrefix + key}, Text: text, Pitfall: "missing format", Fix: "Supply format", Status: entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcTools, Ref: ref, Day: day, Seq: seq, Role: "tool", Quote: "missing input"}}}, "test")
	}
	const key = "abcd123456"
	id := observe(key, "Supply format", "units/a", "2025-01-01", 2)
	if id == "" || c.St.S.Entries[id].Status != entry.Candidate {
		t.Fatal("first diagnostic promoted")
	}
	for _, seq := range []int{2, 4} {
		if got := observe(key, "Format required", "units/a", "2025-01-01", seq); got != id {
			t.Fatal(got)
		}
	}
	if c.St.S.Entries[id].Count != 1 {
		t.Fatal("repeat within session inflated support")
	}
	if got := observe(key, "Pass a format", "units/b", "2025-01-01", 2); got != id || c.St.S.Entries[id].Count != 2 {
		t.Fatal("independent sighting lost")
	}
	settled := c.St.S.Entries[id]
	if decision, _ := Settle(c.St.S, settled, tally(c.St.S, settled), "2025-01-01"); decision.Status != entry.Stable {
		t.Fatalf("corroborated diagnostic: %+v", decision)
	}
	if got := observe("123456abcd", "Supply format", "units/a", "2025-01-01", 2); got == id || got == "" {
		t.Fatal("distinct diagnostics merged")
	}
}

func TestSecondaryEvidenceCannotEnterPrimaryPool(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	for _, f := range []entry.Facet{entry.Interaction, entry.Workflow, entry.Judgement, entry.Persona} {
		e := &entry.Entry{Facet: f, Text: "Use the short checklist", Evidence: []entry.Evidence{{Who: entry.WhoSelf, Role: "user", Authority: entry.AuthAutomatedDispatch, Quote: "Use the short checklist"}}}
		if id := c.Observe(e, "test"); id != "" {
			t.Fatalf("dispatch entered %s", f)
		}
	}
	for _, f := range []entry.Facet{entry.World, entry.Tools} {
		e := &entry.Entry{Facet: f, Text: "Use the previous route", Status: entry.Stable, Evidence: []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/example", Quote: "Use the previous route"}}}
		if id := c.Observe(e, "test"); id != "" {
			t.Fatalf("summary entered %s", f)
		}
	}
}

func TestSettleHonorsExplicitConfirmationAndMixedPrimaryEvidence(t *testing.T) {
	st := &store.State{}
	tallyOne := Tally{For: []occurrence{{"example", "2025-01-01"}}}
	directPrimary := entry.Evidence{
		Source:    entry.SrcAssistant,
		Ref:       "chats/direct-1",
		Day:       "2025-01-01",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "Always verify the dry run output first",
	}
	memoryRow := entry.Evidence{
		Source: entry.SrcMemory,
		Ref:    "memory/notes.md",
		Day:    "2025-01-01",
		Quote:  "Always verify the dry run output first",
	}

	pinnedNote := &entry.Entry{
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Origin: entry.OriginAssistantNote,
		Status: entry.Stable,
		Pinned: true,
		Count:  1,
		Last:   "2025-01-01",
	}
	for _, mode := range []string{ApplicabilityMergeOn, ApplicabilityMergeOff} {
		if d, _ := SettleWithMode(st, pinnedNote, tallyOne, "2025-01-01", mode); d.Status != entry.Stable {
			t.Fatalf("pinned assistant note (%s) = %s, want stable", mode, d.Status)
		}
	}

	confirmedSeed := &entry.Entry{
		Facet:      entry.Interaction,
		Grain:      entry.Action,
		Origin:     entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Status:     entry.Stable,
		Count:      1,
		Last:       "2025-01-01",
		Evidence:   []entry.Evidence{memoryRow},
	}
	for _, mode := range []string{ApplicabilityMergeOn, ApplicabilityMergeOff} {
		if d, _ := SettleWithMode(st, confirmedSeed, tallyOne, "2025-01-01", mode); d.Status != entry.Stable {
			t.Fatalf("confirmed seed (%s) = %s, want stable", mode, d.Status)
		}
	}

	mixedPrimary := &entry.Entry{
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Count:    1,
		Last:     "2025-01-01",
		Flags:    []string{"durable"},
		Evidence: []entry.Evidence{memoryRow, directPrimary},
	}
	if d, _ := Settle(st, mixedPrimary, tallyOne, "2025-01-01"); d.Status != entry.Stable {
		t.Fatalf("mixed primary evidence settled to %s, want stable", d.Status)
	}

	pureSecondary := &entry.Entry{
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Count:    2,
		Last:     "2025-01-01",
		Flags:    []string{"durable"},
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host/s1", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthAutomatedDispatch, Quote: "Use short checklist"}},
	}
	for _, mode := range []string{ApplicabilityMergeOn, ApplicabilityMergeOff} {
		if d, _ := SettleWithMode(st, pureSecondary, Tally{For: []occurrence{{"a", "2025-01-01"}, {"b", "2025-01-02"}}}, "2025-01-02", mode); d.Status != entry.Candidate {
			t.Fatalf("pure dispatch (%s) = %s, want candidate", mode, d.Status)
		}
	}

	wrongPinned := &entry.Entry{
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Origin:   entry.OriginAssistantNote,
		Status:   entry.Stable,
		Pinned:   true,
		Count:    1,
		Last:     "2025-01-01",
		Verdicts: []entry.Verdict{{By: "user", Mark: "right"}, {By: "user", Mark: "wrong"}},
	}
	if !st.SecondaryObservation(wrongPinned) {
		t.Fatal("latest user verdict wrong bypassed SecondaryObservation")
	}
}
