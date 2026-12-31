package kbtools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/kb"
)

// One withdrawn decision used to hide every reworded fact of its project, so
// the worker saw only an older answer from another project. Both now arrive in
// the engine's order with their source times, and the reader picks the latest.
func TestWorkerSeesNewAnswerBesideWithdrawnDecision(t *testing.T) {
	h := newHost(t)
	for slug, summary := range map[string]string{"atlas": "The gate used PR 101.", "beta": "Gate: resubmitted as PR 202, PR 101 closed."} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: summary}}); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for id, decision := range map[string]string{"old": "Paint the fence green", "replaced": "Use a manual gate"} {
		if err := h.e.AppendProjectMemory("beta", kb.ProjectMemoryRecord{ID: id, RecordedAt: day.Format(time.RFC3339Nano), Type: kb.ProjectMemoryDecision, Decision: decision, Verification: kb.ProjectMemoryAccepted}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.e.AppendProjectMemory("beta", kb.ProjectMemoryRecord{ID: "next", SupersedesID: "replaced", RecordedAt: day.Add(time.Hour).Format(time.RFC3339Nano), Type: kb.ProjectMemoryDecision, Decision: "Use an automatic gate", Verification: kb.ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.RetireProjectMemory("beta", "old", "obsolete", kb.ProjectMemoryOwner, day.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	fact := func(slug, id, text string, at time.Time) wire.MemoryEntry {
		hit := projectHit(slug)
		hit.ID, hit.Text, hit.UpdatedAt = id, text, at.Format(time.RFC3339Nano)
		return hit
	}
	undated := func(id, text string) wire.MemoryEntry {
		hit := fact("beta", id, text, day)
		hit.UpdatedAt = ""
		return hit
	}
	entries := []wire.MemoryEntry{
		fact("atlas", "1", "The browser gate PR 101 is open.", day),
		fact("beta", "2", "The browser gate was resubmitted as PR 202.", day.Add(48*time.Hour)),
		fact("beta", "3", "The fence was to be green.", day.Add(20*time.Millisecond)),
		fact("beta", "4", "Someone said: paint the fence green.", day.Add(72*time.Hour)),
		undated("5", "The gate opens at nine."),
		undated("6", "Someone said: paint the fence green."),
	}
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: p.AllSharedProjects, Entries: entries}}
	})
	search := NewWithSync(h, reader, WithWorkerCrossProjectSearch(func(context.Context) bool { return true })).WorkerSearch(func(context.Context) (string, string) { return "task", "beta" }, t.Logf)
	// Repeated questions of one task have no quota.
	for range 21 {
		rows, status, _ := search(t.Context(), "Which PR is the browser gate?")
		if status != "ok" || len(rows) != len(entries) || !strings.HasSuffix(rows[0].Text, entries[0].Text) || !strings.HasSuffix(rows[1].Text, entries[1].Text) || !strings.HasSuffix(rows[4].Text, entries[4].Text) {
			t.Fatal(status, rows)
		}
		if rows[0].UpdatedAt == nil || rows[1].UpdatedAt == nil || !rows[1].UpdatedAt.Equal(day.Add(48*time.Hour)) || !rows[0].UpdatedAt.Equal(day) {
			t.Fatal("lost the source times", rows)
		}
	}
}
