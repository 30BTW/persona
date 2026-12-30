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
