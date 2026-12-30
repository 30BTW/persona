package curate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestWrongLineageRetiresAndBlocksNearVariantsAcrossRestart(t *testing.T) {
	c := lockedCurator(t)
	makeEntry := func(text, object, scope string) *entry.Entry {
		ref := "chats/fixture-" + hash(text, object, scope)[:12]
		return &entry.Entry{
			Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable, Text: text,
			Object: object, Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: scope}}, Domain: entry.Work,
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: ref + "-a", Day: "2026-02-01", N: 1, Quote: text},
				{Source: entry.SrcAssistant, Ref: ref + "-b", Day: "2026-02-02", N: 1, Quote: text},
			},
		}
	}
	original := "Inspect the ceramic filter gauge before starting the kiln at 800 degrees"
	root := makeEntry(original, "fixture-kiln", "fixture-room")
	twin := makeEntry(strings.Replace(original, "starting", "heating", 1), "fixture-kiln", "fixture-room")
	twin.Status = entry.Candidate
	otherScope := makeEntry(strings.Replace(original, "starting", "warming", 1), "fixture-kiln", "fixture-annex")
	differentValue := makeEntry(strings.Replace(original, "800", "900", 1), "fixture-kiln", "fixture-room")
	lineage := makeEntry("A prior firing note for the same correction", "fixture-kiln", "fixture-room")
	root.LedgerRef, lineage.LedgerRef = "fixture-rule", "fixture-rule"
	for _, e := range []*entry.Entry{root, twin, otherScope, differentValue, lineage} {
		e.ID = c.Observe(e, "fixture")
		if e.ID == "" {
			t.Fatalf("fixture not admitted: %q", e.Text)
		}
	}
	got, err := c.MarkWrongBy(root.ID, "assistant", "synthetic correction")
	if err != nil || got == nil || got.Status != entry.Retired || got.Live() {
		t.Fatalf("mark wrong returned %+v, %v", got, err)
	}
	if _, err := c.MarkWrongBy(root.ID, "assistant", "retry"); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*entry.Entry{root, twin, lineage} {
		got := c.St.S.Entries[e.ID]
		if got.Status != entry.Retired || len(got.Verdicts) != 1 || !markedWrong(got) {
			t.Fatalf("wrong cohort entry = %+v", got)
		}
	}
	for _, e := range []*entry.Entry{otherScope, differentValue} {
		if got := c.St.S.Entries[e.ID]; !got.Live() || got.Status != entry.Stable {
			t.Fatalf("unrelated entry = %+v", got)
		}
	}
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c2 := &Curator{St: reopened, Loc: time.UTC, Live: &Live{}}
	reopened.Lock()
	defer reopened.Unlock()
	if len(reopened.S.WrongLineages) != 1 {
		t.Fatalf("persisted corrections = %d, want 1", len(reopened.S.WrongLineages))
	}
	variant := strings.Replace(original, "filter gauge", "filter dial", 1)
	if id := c2.Observe(makeEntry(variant, "fixture-kiln", "fixture-room"), "after-restart"); id != "" {
		t.Fatalf("near variant resurrected as %q", id)
	}
	if id := c2.Observe(makeEntry(variant, "fixture-oven", "fixture-room"), "after-restart"); id == "" {
		t.Fatal("a different object was blocked by approximate wording")
	}
	exact := makeEntry(original, "fixture-kiln", "fixture-room")
	exact.Grain = entry.Class
	if id := c2.Observe(exact, "after-restart"); id != "" {
		t.Fatal("exact fingerprint was not retained")
	}
	if err := c2.UserAct(root.ID, ActRight, "synthetic undo"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]entry.Status{root.ID: entry.Stable, twin.ID: entry.Candidate, lineage.ID: entry.Stable} {
		if got := c2.St.S.Entries[id]; got.Status != want || !got.Live() {
			t.Fatalf("restored %q to %s, want %s", id, got.Status, want)
		}
	}
}

func TestLegacyWrongVerdictRetiresOnConsolidation(t *testing.T) {
	c := lockedCurator(t)
	e := c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Text: "Record the kiln temperature every minute"}, "fixture")
	e.Verdicts = []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-03"}}
	if err := c.Consolidate(context.Background(), nil, "2026-02-10", newRunT()); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Entries[e.ID]; got.Status != entry.Retired || len(got.Verdicts) != 1 || len(c.St.S.WrongLineages) != 1 {
		t.Fatalf("legacy correction = %+v", got)
	}
}

func TestConfirmedEnvironmentValueClosesPreviousInterval(t *testing.T) {
	c := lockedCurator(t)
	c.Now = func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) }
	c.Loc = time.UTC
	add := func(id, text, scope, first string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable, Text: text, First: first,
			Object: "fixture-device", Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: scope}},
		}
		c.St.PutNewEntry(e)
		return e
	}
	old := add("old", "Memory threshold is 8 GiB.", "fixture-room", "2026-02-01")
	current := add("current", "Memory threshold updated to 16 GiB.", "fixture-room", "2026-02-06")
	other := add("elsewhere", "Memory threshold is 8 GiB.", "fixture-annex", "2026-02-01")
	capacity := add("capacity", "Memory capacity is 8 GiB.", "fixture-room", "2026-02-01")
	limit := add("limit", "Memory limit is 4 GiB.", "fixture-room", "2026-02-01")
	pinned := add("pinned", "Memory threshold is 4 GiB.", "fixture-room", "2026-02-01")
	pinned.Pinned = true
	current.Evidence = []entry.Evidence{{Day: "2026-02-06", Role: "assistant", Quote: current.Text}}
	c.supersedeEnvironmentSlots("2026-02-07", "fixture")
	if !old.Live() {
		t.Fatal("an unconfirmed report closed the old value")
	}
	if err := c.UserAct(current.ID, ActRight, "synthetic confirmation"); err != nil {
		t.Fatal(err)
	}
	if old.ValidTo != "2026-02-07" || old.Live() || current.ValidFrom != old.ValidTo || !current.Live() ||
		!slices.Contains(old.Flags, flagSupersededBy+current.ID) {
		t.Fatalf("wrong validity transition: old=%+v current=%+v", old, current)
	}
	for _, kept := range []*entry.Entry{other, capacity, limit, pinned} {
		if !kept.Live() {
			t.Fatalf("unrelated or protected setting was closed: %+v", kept)
		}
	}
	oldRAM := add("old-ram", "The fixture has 8 GiB of RAM.", "fixture-annex", "2026-02-01")
	newRAM := add("new-ram", "The fixture has 16 GiB of RAM.", "fixture-annex", "2026-02-06")
	newRAM.Status = entry.Candidate
	newRAM.Evidence = []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/fixture", Day: "2026-02-06", Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, Chg: true, Quote: newRAM.Text,
	}}
	c.supersedeEnvironmentSlots("2026-02-07", "fixture")
	if oldRAM.ValidTo != "2026-02-06" || newRAM.Status != entry.Candidate {
		t.Fatalf("direct correction did not close the old interval without changing promotion: %+v / %+v", oldRAM, newRAM)
	}
}

func TestConsolidationRequiresExplicitSituation(t *testing.T) {
	for _, tt := range []struct {
		name, text, situation, sourceSituation, want string
	}{
		{"english", "In this case, check the gauge.", "", "Before a kiln restart", "Before a kiln restart — check the gauge."},
		{"chinese", "在这种情况下，检查压力表。", "窑炉停止后", "", "窑炉停止后 — 检查压力表。"},
		{"missing", "In such cases, check the gauge.", "", "", ""},
		{"recursive", "这种场合先检查压力表。", "在这种情况下", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := lockedCurator(t)
			a := act(entry.Interaction, "Check the kiln gauge after a pause.", "chats/fixture", "2026-02-04", "synthetic quote")
			a.Situation = tt.sourceSituation
			id := c.Observe(a, "fixture")
			run := newRunT()
			c.applyDecisions(entry.Interaction, []*entry.Entry{a}, []consDecision{
				{Item: "a1", Action: "new", New: &consNew{Text: tt.text, Situation: tt.situation}},
			}, map[string]string{"a1": id}, nil, run)
			if tt.want == "" {
				if len(c.St.S.Entries) != 1 || run.Counts["consolidate_missing_situation"] != 1 {
					t.Fatalf("context-free class was persisted: %v", run.Counts)
				}
				return
			}
			parent := c.St.S.Entries[c.St.S.Entries[id].Parent]
			if parent == nil || parent.Text != tt.want {
				t.Fatalf("expected contextual class %q, got %+v", tt.want, parent)
			}
		})
	}
}

func TestDatedCommitmentsLeaveActiveStateAfterGrace(t *testing.T) {
	c := lockedCurator(t)
	st := c.St.S
	const due = "2026-02-10"
	add := func(id string, cm *entry.Commitment, pinned bool) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Action, Status: entry.Stable, Text: "Send the ceramic sample",
			Commitment: cm, Pinned: pinned, MemoryClass: entry.ClassEphemeral, Last: "2026-02-12",
		}
		c.St.PutNewEntry(e)
		return e
	}
	expired := add("expired", &entry.Commitment{Due: due}, false)
	kept := []*entry.Entry{
		add("pinned", &entry.Commitment{Due: due}, true),
		add("undated", &entry.Commitment{Due: "tomorrow"}, false),
		add("done", &entry.Commitment{Due: due, Done: due}, false),
		add("future", &entry.Commitment{Due: "2026-02-15"}, false),
	}
	c.markCommitments("2026-02-13", newRunT())
	if expired.Status != entry.Stable {
		t.Fatal("commitment slept during the grace period")
	}
	c.markCommitments("2026-02-14", newRunT())
	if expired.Status != entry.Dormant {
		t.Fatalf("commitment state = %s, want dormant", expired.Status)
	}
	for _, e := range kept {
		if e.Status != entry.Stable {
			t.Fatalf("commitment %q changed to %s", e.ID, e.Status)
		}
	}
	path := filepath.Join(c.St.Dir, store.ItemsSidecarFile)
	if err := os.WriteFile(path, []byte(`{
		"due":{"class":"fact","kind":"commitment","status":"active","claim":"Send the ceramic sample by 2026-02-10."},
		"dated":{"class":"fact","kind":"commitment","status":"active","claim":"Promised to send a sample","when":"2026-02-10"}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseItems, err := c.St.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseItems()
	c.ageItemCommitments("2026-02-13", newRunT())
	if st.Items["due"].Status != "active" {
		t.Fatal("legacy commitment slept during the grace period")
	}
	c.ageItemCommitments("2026-02-14", newRunT())
	releaseItems()
	items, err := store.LoadReadOnlyItems(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if items["due"].Status != "dormant" || items["dated"].Status != "active" {
		t.Fatalf("legacy deadline handling failed: %+v / %+v", items["due"], items["dated"])
	}
}

func TestItemConflictsKeepContradictionsAndIgnoreForwardProgress(t *testing.T) {
	for _, tt := range []struct {
		name, first, second, laterScope string
		conflict                        bool
	}{
		{"approved", "Fixture ticket K-3 is in progress", "Fixture ticket K-3 was approved", "", false},
		{"merged", "Fixture ticket K-3 is open", "Fixture ticket K-3 was merged", "", false},
		{"completed", "占位工单 K-3 审批中", "占位工单 K-3 已完成", "", false},
		{"regression", "Fixture ticket K-3 was closed", "Fixture ticket K-3 is pending", "", true},
		{"different ticket", "Fixture ticket K-3 is pending", "Fixture ticket K-4 was approved", "", true},
		{"different scope", "Fixture ticket K-3 is pending", "Fixture ticket K-3 was approved", "fixture-room", true},
		{"incompatible", "Fixture ticket K-3 was approved", "Fixture ticket K-3 was rejected", "", true},
		{"negated", "Fixture ticket K-3 is pending", "Fixture ticket K-3 was not approved", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := lockedCurator(t)
			byID := map[string]*store.Item{
				"a": {ID: "a", Class: store.Fact, Kind: "status", Claim: tt.first, About: "fixture-project", Status: "active", LastSeen: "2026-02-03"},
				"b": {ID: "b", Class: store.Fact, Kind: "status", Claim: tt.second, About: "fixture-project", Status: "active", FirstSeen: "2026-02-04", Scope: tt.laterScope},
			}
			run := newRunT()
			out := schema.WeeklyOutput{}
			out.Conflicts = append(out.Conflicts, schema.Conflict{IDs: []string{"b", "a"}, Reason: "synthetic conflict"})
			c.applyItemClusterLocked(byID, out, run)
			if got := run.Counts["proposal_item_conflict"] != 0; got != tt.conflict {
				t.Fatalf("conflict = %v, want %v", got, tt.conflict)
			}
		})
	}
}
