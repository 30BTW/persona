package history

import (
	"context"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Projection tests: era stamping, non-real filtering, slot inference guards and
// population-aware settlement wiring.

const synthMixedContextAnswer = `{
  "observations": [
    {
      "facet": "persona", "type": "education",
      "text": "The synthetic owner has a degree in Synthetic Studies from a synthetic college.",
      "kind": "state", "vt": {"f": "1904", "p": "year", "b": "event"}, "ctx": "real",
      "evidence": [{"n": 1, "quote": "I have a degree in Synthetic Studies.", "speaker": "Me"}]
    },
    {
      "facet": "persona", "type": "education",
      "text": "Hypothetical: if the owner had studied medicine.",
      "ctx": "hypothetical",
      "evidence": [{"n": 2, "quote": "if I had studied medicine", "speaker": "Me"}]
    },
    {
      "facet": "interaction", "type": "guardrail",
      "text": "A test probe instruction for the synthetic evaluation.",
      "ctx": "test",
      "evidence": [{"n": 3, "quote": "test probe", "speaker": "Test Harness"}]
    }
  ]
}`

func TestProjectUnitStampsEraAndFiltersNonReal(t *testing.T) {
	item := QueueItem{Chat: "synth-chat", Day: "2010-09-01", Fingerprint: "fp"}
	p, err := ProjectUnit(item, synthMixedContextAnswer, "2026-12-05T02:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if p.Observations != 3 {
		t.Errorf("observations parsed = %d want 3", p.Observations)
	}
	if p.NonRealFiltered != 2 {
		t.Errorf("non-real filtered = %d want 2", p.NonRealFiltered)
	}
	if len(p.Entries) != 1 {
		t.Fatalf("entries = %d want 1 (real observation only)", len(p.Entries))
	}
	e := p.Entries[0]
	if p.AsOf != "2026-12-05" {
		t.Errorf("projection AsOf = %q want 2026-12-05", p.AsOf)
	}
	if len(e.Evidence) != 1 || e.Evidence[0].Era != entry.EraHistory {
		t.Fatalf("every projected evidence row must be era=history: %+v", e.Evidence)
	}
	if e.Kind != entry.KindState || e.Vt == nil || e.Vt.F != "1904" {
		t.Fatalf("v2 envelope not projected: kind=%q vt=%+v", e.Kind, e.Vt)
	}
	// Deterministic id across replays.
	p2, err := ProjectUnit(item, synthMixedContextAnswer, "2027-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if p2.Entries[0].ID != e.ID {
		t.Fatalf("entry id not deterministic across timestamps: %s vs %s", p2.Entries[0].ID, e.ID)
	}
}

func TestResolveHistorySlotGuardsAndMapping(t *testing.T) {
	// Rule/trait envelope entries stay on the promotion channel, not slots.
	rule := &entry.Entry{Facet: entry.Interaction, Kind: entry.KindRule, Text: "always rinse jars before filling"}
	if _, _, ok := resolveHistorySlot(rule); ok {
		t.Error("rule entries must not resolve to core slots")
	}
	trait := &entry.Entry{Facet: entry.Persona, Kind: entry.KindTrait, Text: "roses climb the trellis"}
	if _, _, ok := resolveHistorySlot(trait); ok {
		t.Error("trait entries must not resolve to core slots")
	}
	// Non-self facets are excluded.
	tools := &entry.Entry{Facet: entry.Tools, Text: "the gate command uses a key"}
	if _, _, ok := resolveHistorySlot(tools); ok {
		t.Error("tools facet must not bind self core slots")
	}
	// Inferred readings are excluded.
	inferred := &entry.Entry{Facet: entry.Persona, Inferred: true, Text: "has a degree in Synthetic Studies"}
	if _, _, ok := resolveHistorySlot(inferred); ok {
		t.Error("inferred entries must not bind core slots via weak cues")
	}
	// Stable education slot (explicit canonical type or narrowed self profile phrase).
	edu := &entry.Entry{Facet: entry.Persona, Type: "edu.highest", Text: "My highest education is Synthetic Studies"}
	slot, spec, ok := resolveHistorySlot(edu)
	if !ok || slot != "self|edu.highest" || spec.Stability != "stable" {
		t.Fatalf("edu resolution = %q %+v ok=%v", slot, spec, ok)
	}
	// Volatile career level slot.
	level := &entry.Entry{Facet: entry.World, Type: "career.level", Text: "My job level is synth-level-h"}
	slot, spec, ok = resolveHistorySlot(level)
	if !ok || slot != "self|career.level" || spec.Stability != "volatile" {
		t.Fatalf("level resolution = %q %+v ok=%v", slot, spec, ok)
	}
	// Weak alias narrowing & Subject/Person ownership guards match curate.ResolveEntrySlot.
	foreignPerson := &entry.Entry{Facet: entry.Persona, Person: "person:synth-other", Type: "career.level", Text: "My job level is synth-level-x"}
	if _, _, ok := resolveHistorySlot(foreignPerson); ok {
		t.Error("entry owned by another Person must not resolve to a self core slot")
	}
	foreignSubject := &entry.Entry{Facet: entry.World, Subject: "person:synth-other", Text: "My employer is Synth Corp"}
	if _, _, ok := resolveHistorySlot(foreignSubject); ok {
		t.Error("entry with foreign Subject must not weakly bind a self core slot")
	}
	wideNarrative := &entry.Entry{Facet: entry.World, Text: "The employer is discussed in the synthetic industry report"}
	if _, _, ok := resolveHistorySlot(wideNarrative); ok {
		t.Error("wide narrative mention without self-owned value boundary must not bind a core slot")
	}
	colleagueClause := &entry.Entry{Facet: entry.Persona, Text: "Colleague synth-a moved. Based in SynthCity"}
	if _, _, ok := resolveHistorySlot(colleagueClause); ok {
		t.Error("later clause after colleague mention must not bind a self core slot")
	}
}

// fakePopulation is a SlotPopulationProvider returning fixed entries.
type fakePopulation struct{ entries []*entry.Entry }

func (f *fakePopulation) SlotPopulation(_ context.Context) ([]*entry.Entry, error) {
	return f.entries, nil
}

func TestSettleProjectionInvariantAgainstPopulation(t *testing.T) {
	// New history claim about a VOLATILE slot while a live current exists.
	answer := `{
      "observations": [
        {"facet":"world","type":"career.level",
         "text":"My job level is synth-level-h.",
         "kind":"state","vt":{"f":"1906","p":"year","b":"event"},"ctx":"real",
         "evidence":[{"n":1,"quote":"I was synth-level-h in 1906.","speaker":"Me"}]}
      ]
    }`
	item := QueueItem{Chat: "synth-chat", Day: "1906-06-01", Fingerprint: "fp"}
	p, err := ProjectUnitWithOptions(item, answer, "2026-12-05T00:00:00Z", ProjectOptions{LineWho: map[int]string{1: entry.WhoSelf}})
	if err != nil {
		t.Fatal(err)
	}
	live := &entry.Entry{
		ID: "live-level", Facet: entry.World, Grain: entry.Action, Kind: entry.KindState,
		Type: "career.level", Subject: "self", Predicate: "career.level",
		Text: "synth-level-i", Target: "synth-level-i",
		Status: entry.Stable, Origin: entry.Behavior,
		Vt:       &entry.ValidTime{F: "2024-03", P: "month", B: "stated"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-03-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
	}
	SettleUnitProjection(p, []*entry.Entry{live}, nil, "2026-12-05", nil)
	if len(p.SlotResults) != 1 {
		t.Fatalf("slot results = %+v", p.SlotResults)
	}
	d := p.SlotResults[0].Decision
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-i" || d.Current[0].Era != "" {
		t.Fatalf("live volatile current must remain: %+v", d.Current)
	}
	if len(d.Historical) != 1 || d.Historical[0].Value == "" || d.Historical[0].Era != entry.EraHistory {
		t.Fatalf("history claim must be retained as Historical: %+v", d.Historical)
	}

	// Empty STABLE slot with no population: history fills with the era mark.
	stableAnswer := `{
      "observations": [
        {"facet":"persona","type":"bio.hometown",
         "text":"My hometown is Synth Hometown.",
         "kind":"state","vt":{"f":"2008","p":"year","b":"event"},"ctx":"real",
         "evidence":[{"n":1,"quote":"My hometown is Synth Hometown.","speaker":"Me"}]}
      ]
    }`
	p2, err := ProjectUnitWithOptions(QueueItem{Chat: "synth-chat2", Day: "2008-07-01", Fingerprint: "fp2"}, stableAnswer, "2026-12-05T00:00:00Z", ProjectOptions{LineWho: map[int]string{1: entry.WhoSelf}})
	if err != nil {
		t.Fatal(err)
	}
	SettleUnitProjection(p2, nil, nil, "2026-12-05", nil)
	d2 := p2.SlotResults[0].Decision
	if len(d2.Current) != 1 || d2.Current[0].Era != entry.EraHistory || !d2.Current[0].Confirmed {
		t.Fatalf("stable empty slot should be filled by qualified history: %+v", d2.Current)
	}
	if p2.Entries[0].Count != 0 {
		t.Fatalf("projected all-history entry must keep live Count=0, got %d", p2.Entries[0].Count)
	}
}

// TestSettleUnitProjectionScopesToTouchedSlots verifies that SettleUnitProjection
// only settles slots referenced by the unit's own entries and skips unrelated
// slots present in the existing store population.
func TestSettleUnitProjectionScopesToTouchedSlots(t *testing.T) {
	population := []*entry.Entry{
		{
			ID: "live-name", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "identity.name", Target: "Theta Fixturely",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-city", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "loc.city", Target: "Synthville",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 2, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-live",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 3, Who: entry.WhoSelf, Role: "user"}},
		},
	}

	// Unit touching only career.level settles strictly self|career.level (1 slot, not 3).
	unitWithOneSlot := &UnitProjection{
		AsOf: "2026-12-15",
		Entries: []*entry.Entry{{
			ID: "h3-lvl", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-old",
			Status:   entry.Candidate,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2019-06-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		}},
	}
	SettleUnitProjection(unitWithOneSlot, population, nil, "2026-12-15", nil)
	if len(unitWithOneSlot.SlotResults) != 1 || unitWithOneSlot.SlotResults[0].Slot != "self|career.level" {
		t.Fatalf("expected strictly 1 touched slot (self|career.level), got %+v", unitWithOneSlot.SlotResults)
	}
	if len(unitWithOneSlot.SlotResults[0].Decision.Current) != 1 || unitWithOneSlot.SlotResults[0].Decision.Current[0].Value != "synth-level-live" {
		t.Fatalf("live incumbent on touched slot must still be settled: %+v", unitWithOneSlot.SlotResults[0].Decision)
	}

	// Unit touching zero slots produces zero SlotResults even when population has many slots.
	unitWithNoSlots := &UnitProjection{
		AsOf: "2026-12-15",
		Entries: []*entry.Entry{{
			ID: "h3-tools", Facet: entry.Tools, Kind: entry.KindState,
			Text:     "Prefer automated checks before release.",
			Status:   entry.Candidate,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2019-06-02", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		}},
	}
	SettleUnitProjection(unitWithNoSlots, population, nil, "2026-12-15", nil)
	if len(unitWithNoSlots.SlotResults) != 0 {
		t.Fatalf("unit touching no slots must produce 0 SlotResults, got %d", len(unitWithNoSlots.SlotResults))
	}
}

// TestSettleUnitProjectionMatchesFullPopulationOnTouchedSlots verifies that
// narrowing SettleUnitProjection to touched slots produces Decisions that are
// field-for-field equal to settling the full population + unit on every touched
// slot (both direct and pre-indexed paths).
func TestSettleUnitProjectionMatchesFullPopulationOnTouchedSlots(t *testing.T) {
	population := []*entry.Entry{
		{
			ID: "live-name", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "identity.name", Target: "Theta Fixturely",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2025-01", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-01-10", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level-old", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-1",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2024-03", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2024-03-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level-new", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-2",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2025-09", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-09-01", N: 2, Who: entry.WhoSelf, Role: "user", Chg: true}},
		},
		{
			ID: "live-city", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "loc.city", Target: "Synthville",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-02-01", N: 3, Who: entry.WhoSelf, Role: "user"}},
		},
	}
	unitEntries := []*entry.Entry{
		{
			ID: "h3-lvl", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-0",
			Status:   entry.Candidate,
			Vt:       &entry.ValidTime{F: "2018-06", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2018-06-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		},
		{
			ID: "h3-hometown", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "bio.hometown", Target: "Synth Old Town",
			Status:   entry.Candidate,
			Vt:       &entry.ValidTime{F: "2015-01", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2015-01-10", N: 2, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		},
	}

	const asOf = "2026-12-15"
	// Reference: settle every slot present across full population + unit entries.
	fullRecs := map[string][]settle.Record{}
	fullSpecs := map[string]settle.SlotSpec{}
	for _, e := range append(append([]*entry.Entry(nil), population...), unitEntries...) {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		fullSpecs[res.Slot] = res.Spec
		fullRecs[res.Slot] = append(fullRecs[res.Slot], historyEntryToRecord(e, res))
	}
	fullDecisions := map[string]settle.Decision{}
	for slot, recs := range fullRecs {
		fullDecisions[slot] = settle.Settle(settle.Input{
			Slot: slot, Spec: fullSpecs[slot], Records: recs, AsOf: asOf,
		})
	}

	direct := &UnitProjection{AsOf: asOf, Entries: unitEntries}
	SettleUnitProjection(direct, population, nil, asOf, nil)
	indexed := &UnitProjection{AsOf: asOf, Entries: unitEntries}
	settleUnitProjectionWithIndex(indexed, indexPopulationBySlot(population), nil, asOf, nil)

	if len(direct.SlotResults) != 2 || len(indexed.SlotResults) != 2 {
		t.Fatalf("expected 2 touched slots, got direct=%d indexed=%d", len(direct.SlotResults), len(indexed.SlotResults))
	}
	for i := range direct.SlotResults {
		sr := direct.SlotResults[i]
		want, ok := fullDecisions[sr.Slot]
		if !ok {
			t.Fatalf("unexpected touched slot %q", sr.Slot)
		}
		if !reflect.DeepEqual(sr.Decision, want) {
			t.Fatalf("direct narrowed Decision on %s diverged from full settle:\ngot =%+v\nwant=%+v", sr.Slot, sr.Decision, want)
		}
		if !reflect.DeepEqual(indexed.SlotResults[i].Decision, want) {
			t.Fatalf("indexed narrowed Decision on %s diverged from full settle:\ngot =%+v\nwant=%+v", sr.Slot, indexed.SlotResults[i].Decision, want)
		}
	}
}

// History answers skip the daily observation check, so projection enforces the
// workflow structure contract itself.
func TestProjectUnitBoundsWorkflowStructure(t *testing.T) {
	answer := `{
      "observations": [
        {"facet":"workflow","text":"Move the fictional library catalog in a fixed order.",
         "workflow_kind":"action_flow","task_type":"made_up_bucket","task_hint":" catalog move ",
         "steps":["inventory records"," ","validate identifiers","rehearse a subset","switch the catalog","keep a rollback copy","extra step"],
         "anti_patterns":["switching before validating","skipping the rehearsal","extra warning"],
         "ctx":"real","evidence":[{"n":1,"quote":"inventory first, then validate","speaker":"Me"}]},
        {"facet":"world","text":"The fictional library keeps a catalog.",
         "workflow_kind":"action_flow","task_type":"build_and_ship","task_hint":"catalog move",
         "steps":["inventory records","validate identifiers"],"anti_patterns":["skipping the rehearsal"],"exit_criteria":"done",
         "ctx":"real","evidence":[{"n":2,"quote":"the library keeps a catalog","speaker":"Me"}]}
      ]
    }`
	item := QueueItem{Chat: "synth-chat", Day: "1906-06-01", Fingerprint: "fp"}
	p, err := ProjectUnitWithOptions(item, answer, "2026-12-05T00:00:00Z", ProjectOptions{LineWho: map[int]string{1: entry.WhoSelf}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(p.Entries))
	}
	flow := p.Entries[0]
	if flow.WorkflowKind != entry.WorkflowActionFlow || flow.TaskType != "" || flow.TaskHint != "catalog move" ||
		len(flow.Steps) != 5 || len(flow.AntiPatterns) != 2 {
		t.Fatalf("workflow structure not bounded: %+v", flow.WorkflowPatch())
	}
	other := p.Entries[1]
	if other.WorkflowKind != "" || other.TaskType != "" || other.TaskHint != "" || other.ExitCriteria != "" ||
		other.Steps != nil || other.AntiPatterns != nil {
		t.Fatalf("non-workflow entry carries workflow structure: %+v", other.WorkflowPatch())
	}
}

func TestProjectUnitProjectsFactsAlongsideObservations(t *testing.T) {
	answer := `{
	  "summary": [],
	  "observations": [
	    {
	      "facet": "interaction",
	      "type": "communication",
	      "text": "The user prefers concise weekly release summaries.",
	      "domain": "work",
	      "ctx": "real",
	      "impact": {"moment": "report", "action": "keep weekly summaries concise"},
	      "evidence": [{"n": 1, "quote": "Keep weekly summaries concise.", "speaker": "Me"}]
	    }
	  ],
	  "facts": [
	    {
	      "claim": "Project Alpha uses Postgres for primary state storage.",
	      "about": "projects/alpha",
	      "when": "2024-03-10",
	      "kind": "decision",
	      "moment": "kb_lookup",
	      "impact": "state the primary storage engine for Project Alpha",
	      "impact_object": "Project Alpha",
	      "domain": "work",
	      "authority": "direct_self_statement",
	      "confidence": "high",
	      "evidence": [{"n": 2, "quote": "We settled on Postgres for Project Alpha.", "speaker": "Me"}]
	    },
	    "malformed-fact-entry",
	    {
	      "claim": "Hypothetical: what if Project Alpha moved to SQLite.",
	      "kind": "status",
	      "moment": "kb_lookup",
	      "impact": "none",
	      "domain": "work",
	      "ctx": "hypothetical",
	      "confidence": "low",
	      "evidence": [{"n": 3, "quote": "what if we used SQLite", "speaker": "Me"}]
	    },
	    {
	      "claim": "Bob Fixture leads the release automation rotation.",
	      "about": "people/p-bob",
	      "kind": "role",
	      "moment": "reply_person",
	      "impact": "route release rotation questions to Bob Fixture",
	      "impact_object": "Bob Fixture",
	      "domain": "work",
	      "authority": "reported_by_other",
	      "reported_by": "Carol Fixture",
	      "confidence": "medium",
	      "evidence": [{"n": 4, "quote": "Bob leads release automation now.", "speaker": "Carol Fixture"}]
	    }
	  ]
	}`

	item := QueueItem{Chat: "synth-group-1", Day: "2024-03-10", Fingerprint: "fp-facts"}
	p, err := ProjectUnit(item, answer, "2026-12-05T02:00:00Z")
	if err != nil {
		t.Fatalf("ProjectUnit: %v", err)
	}
	if p.NonRealFiltered != 1 {
		t.Errorf("NonRealFiltered = %d, want 1", p.NonRealFiltered)
	}
	if len(p.Entries) != 3 {
		t.Fatalf("entries = %d, want 3 (1 observation + 2 valid real facts)", len(p.Entries))
	}

	seenIDs := map[string]bool{}
	var factAlpha, factBob *entry.Entry
	for _, e := range p.Entries {
		if seenIDs[e.ID] {
			t.Fatalf("duplicate projected entry ID: %s", e.ID)
		}
		seenIDs[e.ID] = true
		if e.Status != entry.Candidate {
			t.Errorf("entry %s Status = %q, want %q", e.ID, e.Status, entry.Candidate)
		}
		if e.Count != 0 {
			t.Errorf("entry %s Count = %d, want 0", e.ID, e.Count)
		}
		if len(e.Evidence) != 1 || e.Evidence[0].Era != entry.EraHistory {
			t.Errorf("entry %s evidence missing EraHistory: %+v", e.ID, e.Evidence)
		}
		switch e.Text {
		case "Project Alpha uses Postgres for primary state storage.":
			factAlpha = e
		case "Bob Fixture leads the release automation rotation.":
			factBob = e
		}
	}
	if factAlpha == nil {
		t.Fatal("missing projected Project Alpha fact entry")
	}
	if factAlpha.Facet != entry.World || factAlpha.Grain != entry.Action || factAlpha.Type != "decision" {
		t.Errorf("factAlpha shape = facet=%q grain=%q type=%q", factAlpha.Facet, factAlpha.Grain, factAlpha.Type)
	}
	if factAlpha.Subject != "project:alpha" || factAlpha.ValidFrom != "2024-03-10" || factAlpha.Domain != entry.Work {
		t.Errorf("factAlpha metadata = subject=%q valid_from=%q domain=%q", factAlpha.Subject, factAlpha.ValidFrom, factAlpha.Domain)
	}
	if factAlpha.Impact.Moment != "kb_lookup" || factAlpha.Impact.Object != "Project Alpha" || !factAlpha.SingleSource {
		t.Errorf("factAlpha impact/single_source = %+v single=%v", factAlpha.Impact, factAlpha.SingleSource)
	}
	if factAlpha.First != item.Day || factAlpha.Last != item.Day {
		t.Errorf("factAlpha First/Last = %q/%q, want %q", factAlpha.First, factAlpha.Last, item.Day)
	}
	if factBob == nil {
		t.Fatal("missing projected Bob Fixture fact entry")
	}
	if factBob.Facet != entry.World || factBob.Subject != "person:p-bob" || factBob.Type != "role" {
		t.Errorf("factBob shape = facet=%q subject=%q type=%q", factBob.Facet, factBob.Subject, factBob.Type)
	}
	if factBob.Evidence[0].Who != "" || factBob.Evidence[0].ReportedBy != "Carol Fixture" {
		t.Errorf("factBob evidence attribution = %+v", factBob.Evidence[0])
	}
	// Legacy/no-LineWho projection degrades conservatively: never trusts model speaker "Me" as WhoSelf or direct_self_statement.
	if factAlpha.Evidence[0].Who != "" || factAlpha.Evidence[0].Authority.IsDirectUser() {
		t.Errorf("legacy no-LineWho fact must degrade conservatively, got %+v", factAlpha.Evidence[0])
	}

	// Deterministic IDs across replay timestamps.
	p2, err := ProjectUnit(item, answer, "2027-02-01T00:00:00Z")
	if err != nil {
		t.Fatalf("second ProjectUnit: %v", err)
	}
	if len(p2.Entries) != len(p.Entries) {
		t.Fatalf("second projection entries = %d, want %d", len(p2.Entries), len(p.Entries))
	}
	for i := range p.Entries {
		if p2.Entries[i].ID != p.Entries[i].ID {
			t.Fatalf("entry %d ID not deterministic: %s vs %s", i, p2.Entries[i].ID, p.Entries[i].ID)
		}
	}
}

func TestProjectUnitFactEvidenceValidityAndLineWhoVerification(t *testing.T) {
	answer := `{
	  "summary": [],
	  "observations": [],
	  "facts": [
	    {
	      "claim": "Empty object evidence must be rejected.",
	      "kind": "status", "moment": "kb_lookup", "impact": "none", "domain": "work", "confidence": "high",
	      "evidence": [{}]
	    },
	    {
	      "claim": "Null evidence must be rejected.",
	      "kind": "status", "moment": "kb_lookup", "impact": "none", "domain": "work", "confidence": "high",
	      "evidence": [null, {"n": 0, "quote": "missing line number"}, {"n": 1, "quote": "   "}]
	    },
	    {
	      "claim": "Missing required confidence must be rejected.",
	      "kind": "status", "moment": "kb_lookup", "impact": "remember", "domain": "work",
	      "evidence": [{"n": 1, "quote": "We use Postgres for Project Alpha.", "speaker": "Me"}]
	    },
	    {
	      "claim": "Invalid enum kind must be rejected.",
	      "kind": "not_a_fact_kind", "moment": "kb_lookup", "impact": "remember", "domain": "work", "confidence": "high",
	      "evidence": [{"n": 1, "quote": "We use Postgres for Project Alpha.", "speaker": "Me"}]
	    },
	    {
	      "claim": "Wrong-line quote misattribution must be rejected.",
	      "kind": "status", "moment": "kb_lookup", "impact": "remember location", "domain": "life", "confidence": "high",
	      "authority": "direct_self_statement",
	      "evidence": [{"n": 1, "quote": "I moved to North Harbor.", "speaker": "Me"}]
	    },
	    {
	      "claim": "Bob moved to North Harbor.",
	      "about": "people/p-bob",
	      "kind": "status", "moment": "kb_lookup", "impact": "remember Bob location", "domain": "life", "confidence": "high",
	      "authority": "direct_self_statement",
	      "evidence": [
	        null,
	        {"n": 99, "quote": "hallucinated line number", "speaker": "Me"},
	        {"n": 2, "quote": "I moved to North Harbor.", "speaker": "Me"}
	      ]
	    },
	    {
	      "claim": "Owner chose Postgres for Project Alpha.",
	      "about": "projects/alpha",
	      "kind": "decision", "moment": "kb_lookup", "impact": "remember DB choice", "domain": "work", "confidence": "high",
	      "authority": "direct_self_statement",
	      "evidence": [{"n": 1, "quote": "We use Postgres for Project Alpha.", "speaker": "Me"}]
	    }
	  ]
	}`
	item := QueueItem{Chat: "synth-group-verify", Day: "2024-05-10", Fingerprint: "fp-verify"}
	p, err := ProjectUnitWithOptions(item, answer, "2026-12-05T00:00:00Z", ProjectOptions{
		PromptVersion: "daily/25",
		LineWho: map[int]string{
			1: entry.WhoSelf,
			2: "person:p-bob",
		},
		LineSpeaker: map[int]string{
			1: "Synthetic Owner",
			2: "Bob Fixture",
		},
		LineBody: map[int]string{
			1: "We use Postgres for Project Alpha.",
			2: "I moved to North Harbor.",
		},
	})
	if err != nil {
		t.Fatalf("ProjectUnitWithOptions: %v", err)
	}
	if len(p.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 (empty/null/schema-invalid/wrong-line facts skipped, valid facts kept)", len(p.Entries))
	}
	bobFact := p.Entries[0]
	if len(bobFact.Evidence) != 1 || bobFact.Evidence[0].N != 2 {
		t.Fatalf("bobFact evidence = %+v, want single verified line 2", bobFact.Evidence)
	}
	if bobFact.Evidence[0].Who != "person:p-bob" || bobFact.Evidence[0].Speaker != "Bob Fixture" {
		t.Errorf("bobFact attribution must follow actual line Who, got %+v", bobFact.Evidence[0])
	}
	if bobFact.Evidence[0].Authority != entry.AuthReportedByOther || !bobFact.Evidence[0].Reported {
		t.Errorf("bobFact direct_self_statement must downgrade on non-self line, got %+v", bobFact.Evidence[0])
	}
	ownerFact := p.Entries[1]
	if len(ownerFact.Evidence) != 1 || ownerFact.Evidence[0].Who != entry.WhoSelf ||
		ownerFact.Evidence[0].Authority != entry.AuthDirectSelfStatement {
		t.Errorf("ownerFact verified self attribution wrong: %+v", ownerFact.Evidence)
	}
}

func TestIsProtectedHistoryConflictHandlesLineShift(t *testing.T) {
	cand := &entry.Entry{
		ID: "h3-old-line", Facet: entry.World, Grain: entry.Action, Type: "decision", Subject: "project:alpha",
		Text: "Project Alpha uses Postgres.",
		User: &entry.UserEdit{Text: "Project Alpha uses Postgres 16.", At: "2026-02-01T00:00:00Z"},
	}
	candEv := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/c-alpha", Day: "2024-01-10", N: 2, Quote: "We use Postgres.", Era: entry.EraHistory}}

	// Backfill shifted the message from line 2 to line 5 and rephrased the claim.
	incoming := &entry.Entry{
		ID: "h3-shifted-line", Facet: entry.World, Grain: entry.Action, Type: "decision", Subject: "project:alpha",
		Text: "Project Alpha runs on PostgreSQL.",
	}
	incomingEv := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/c-alpha", Day: "2024-01-10", N: 5, Quote: "We use Postgres", Era: entry.EraHistory}}

	if !IsProtectedHistoryConflict(incoming, cand, incomingEv, candEv) {
		t.Fatal("line-shifted same-quote edit must still be detected as a protected conflict")
	}
}

func TestPopulationSlotIndexReplacesExistingEntryByID(t *testing.T) {
	initial := &entry.Entry{
		ID: "h3-slot-1", Facet: entry.Persona, Grain: entry.Action, Kind: entry.KindState,
		Subject: "self", Predicate: "bio.hometown", Target: "Old Hometown",
		Status:   entry.Candidate,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/c1", Day: "2010-01-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
	}
	idx := indexPopulationBySlot([]*entry.Entry{initial})
	if len(idx.bySlot["self|bio.hometown"]) != 1 {
		t.Fatalf("initial slot count = %d, want 1", len(idx.bySlot["self|bio.hometown"]))
	}

	merged := initial.Clone()
	merged.Evidence = append(merged.Evidence, entry.Evidence{Source: entry.SrcChat, Ref: "chats/c2", Day: "2012-01-01", N: 2, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory})
	idx.appendEntries([]*entry.Entry{merged})

	recs := idx.bySlot["self|bio.hometown"]
	if len(recs) != 1 {
		t.Fatalf("slot count after updating same entry ID = %d, want 1 (must replace, not duplicate)", len(recs))
	}
	if len(recs[0].Evs) != 2 {
		t.Fatalf("replaced record evidence count = %d, want 2", len(recs[0].Evs))
	}
}

func TestPrepareEntryForCommitInvariants(t *testing.T) {
	base := func(id, text, first, last string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Action, Text: text,
			First: first, Last: last, Count: 0, Status: entry.Candidate,
			Origin:   entry.Behavior,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/c1", Day: last, N: 1, Quote: "q-" + last, Era: entry.EraHistory}},
		}
	}

	// Deleted, rejected (last verdict wrong), retired, merged, user-edited, exit-edited, pinned, and tombstoned are never resurrected/overwritten.
	blockedCases := []struct {
		name       string
		existing   *entry.Entry
		tombstones []entry.Tombstone
	}{
		{name: "deleted", existing: func() *entry.Entry { e := base("h3-1", "fact", "2024-01-01", "2024-01-01"); e.Deleted = true; return e }()},
		{name: "rejected", existing: func() *entry.Entry {
			e := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			e.Verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-01-01T00:00:00Z", By: "user"}}
			return e
		}()},
		{name: "retired", existing: func() *entry.Entry {
			e := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			e.Status = entry.Retired
			return e
		}()},
		{name: "merged", existing: func() *entry.Entry {
			e := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			e.MergedInto = "w-other"
			return e
		}()},
		{name: "user_edited", existing: func() *entry.Entry {
			e := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			e.User = &entry.UserEdit{Text: "Manual edit", At: "2026-01-01T00:00:00Z"}
			return e
		}()},
		{name: "exit_user_edited", existing: func() *entry.Entry {
			e := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			e.Export = &entry.ExportText{Text: "Exported", User: "Custom export", At: "2026-01-01T00:00:00Z"}
			return e
		}()},
		{name: "pinned", existing: func() *entry.Entry { e := base("h3-1", "fact", "2024-01-01", "2024-01-01"); e.Pinned = true; return e }()},
		{name: "tombstoned", tombstones: []entry.Tombstone{{Facet: entry.World, Key: "fact", Text: "fact"}}},
	}
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			in := base("h3-1", "fact", "2024-01-01", "2024-01-01")
			var exEv []entry.Evidence
			if tc.existing != nil {
				exEv = tc.existing.Evidence
			}
			got, _, action := PrepareEntryForCommit(in, tc.existing, in.Evidence, exEv, tc.tombstones)
			if action != CommitSkip || got != nil {
				t.Fatalf("PrepareEntryForCommit(%s) = (%+v, %v), want (nil, CommitSkip)", tc.name, got, action)
			}
		})
	}

	// Idempotent replay of an identical existing entry returns CommitUnchanged.
	sameIn := base("h3-same", "fact", "2024-03-01", "2024-03-01")
	sameEx := base("h3-same", "fact", "2024-03-01", "2024-03-01")
	_, _, action := PrepareEntryForCommit(sameIn, sameEx, sameIn.Evidence, sameEx.Evidence, nil)
	if action != CommitUnchanged {
		t.Fatalf("identical replay action = %v, want CommitUnchanged", action)
	}

	// Existing promoted live entry preserves non-zero Count, Stable Status, multiple live evidence rows, Categories, Members, and newer Last.
	incoming := base("h3-live", "fact", "2023-02-01", "2024-03-01")
	existing := &entry.Entry{
		ID: "h3-live", Facet: entry.World, Grain: entry.Action, Text: "fact",
		First: "2024-01-01", Last: "2026-04-15", Count: 3, Status: entry.Stable,
		StatusAt: "2026-04-01", Effective: "2026-04-02",
		Categories: []entry.Category{{Name: entry.CatFinance, By: "user"}},
		Members:    []string{"m-1", "m-2"},
		Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "Alpha"}},
		Origin:     entry.Behavior,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/live-1", Day: "2026-04-10", N: 5, Quote: "live quote 1"},
			{Source: entry.SrcChat, Ref: "chats/live-2", Day: "2026-04-15", N: 8, Quote: "live quote 2"},
		},
	}
	merged, mergedEv, action := PrepareEntryForCommit(incoming, existing, incoming.Evidence, existing.Evidence, nil)
	if action != CommitWrite || merged == nil {
		t.Fatalf("expected live merge CommitWrite, got (%+v, %v)", merged, action)
	}
	if merged.First != "2023-02-01" || merged.Last != "2026-04-15" || merged.Count != 3 || merged.Status != entry.Stable {
		t.Fatalf("live invariants lost: first=%q last=%q count=%d status=%q", merged.First, merged.Last, merged.Count, merged.Status)
	}
	if len(mergedEv) != 3 || mergedEv[0].Quote != "live quote 1" || mergedEv[1].Quote != "live quote 2" || mergedEv[2].Era != entry.EraHistory {
		t.Fatalf("live evidence rows not preserved alongside new history row: %+v", mergedEv)
	}
	if len(merged.Categories) != 1 || merged.Categories[0].Name != entry.CatFinance ||
		len(merged.Members) != 2 || len(merged.Scopes) != 1 || merged.Effective != "2026-04-02" {
		t.Fatalf("existing live metadata lost during merge: cats=%+v members=%v scopes=%+v eff=%q",
			merged.Categories, merged.Members, merged.Scopes, merged.Effective)
	}
	if incoming.Last != "2024-03-01" {
		t.Fatalf("incoming entry mutated in place: last=%q", incoming.Last)
	}
}
