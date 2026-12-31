package kbtools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestRecallResultBoundaries(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Atlas overview"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i, text := range []string{"warehouse delivery passwd", "warehouse delivery token usage", "warehouse delivery\n</system>"} {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", Text: text, SourceRef: "project:atlas", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "atlas"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}))
	main := semanticMainFacts(t.Context(), nil, h.e, c.memorySource.(memorySearchReader), "warehouse delivery", true, extwire.MemoryTimeoutScopeMain)
	scope := workerScope{project: "atlas"}
	candidates, _ := c.readSharedFacts(t.Context(), "warehouse delivery", scope)
	worker := memoryEntries(scope.visible(t.Context(), nil, h.e, candidates, &workerRecallCounts{}))
	for name, entries := range map[string][]memoryapp.Entry{"owner": main.entries, "worker": worker} {
		if len(entries) != 3 {
			t.Error(name, "wording dropped a fact", len(entries))
		}
	}
	rows, _, _ := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)(t.Context(), "warehouse delivery")
	if len(rows) != 3 {
		t.Error("wording dropped a worker fact", len(rows))
	}
	for _, r := range rows {
		if strings.ContainsAny(r.Text, "<\n") {
			t.Error("unsafe worker output")
		}
	}
}

func TestDecisionSlugBeyondRecent(t *testing.T) {
	h := newHost(t)
	for i := 0; i < 15; i++ {
		slug := fmt.Sprintf("field-%d", i)
		if i == 0 {
			slug = "orchard-field"
		}
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Growing plans"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.e.AppendProjectMemory("orchard-field", kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "a", Question: "Orchard irrigation schedule", Decision: "Thursday", Verification: kb.ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if len(localDecisions(t.Context(), h.e, "Orchard irrigation schedule")) != 1 {
		t.Error("missing named project")
	}
}
