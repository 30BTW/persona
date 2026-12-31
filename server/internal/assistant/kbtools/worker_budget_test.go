package kbtools

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
)

// slowProjects answers after delay unless the caller's deadline ends first.
type slowProjects struct {
	delay   time.Duration
	entries []wire.MemoryEntry
	bounds  *extmgr.MemoryReadBounds
}

func (slowProjects) PrimaryMemoryConfigured() bool { return true }

func (r slowProjects) PrimaryMemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	*r.bounds = b
	select {
	case <-ctx.Done():
		return []extmgr.MemorySourceRead{{Err: ctx.Err()}}
	case <-time.After(r.delay):
	}
	return []extmgr.MemorySourceRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: p.AllSharedProjects, Entries: r.entries}}}}
}

func TestWorkerSharedSearchBudget(t *testing.T) {
	h := newHost(t)
	for _, slug := range []string{"atlas", "beta"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name          string
		cross         bool
		delay         time.Duration
		status        string
		elapsed, call time.Duration
	}{
		{"slow shared search", true, 1600 * time.Millisecond, "ok", 1600 * time.Millisecond, 3 * time.Second},
		{"shared search near the limit", true, 2900 * time.Millisecond, "ok", 2900 * time.Millisecond, 3 * time.Second},
		{"shared search over the limit", true, 5 * time.Second, "unavailable", 3 * time.Second, 3 * time.Second},
		{"single project near the limit", false, 2500 * time.Millisecond, "ok", 2500 * time.Millisecond, 0},
		{"single project over the limit", false, 3 * time.Second, "unavailable", 2700 * time.Millisecond, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var bounds extmgr.MemoryReadBounds
				reader := slowProjects{delay: tc.delay, entries: []wire.MemoryEntry{projectHit("beta"), projectHit("atlas")}, bounds: &bounds}
				c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(func(context.Context) bool { return tc.cross }))
				search := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
				start := time.Now()
				rows, status, _ := search(t.Context(), "browser gate")
				if elapsed := time.Since(start); status != tc.status || elapsed != tc.elapsed || bounds.EngineTimeout != tc.call {
					t.Fatalf("status=%q elapsed=%s engine=%s", status, elapsed, bounds.EngineTimeout)
				}
				want := 0
				if tc.status == "ok" {
					want = 1
					if tc.cross {
						want = 2
					}
				}
				if len(rows) != want {
					t.Fatal(rows)
				}
				// Task openings keep their own budget.
				start = time.Now()
				c.HandoffFacts(t.Context(), "browser gate", "atlas", "en", func(context.Context) bool { return true })
				if elapsed := time.Since(start); elapsed > 2700*time.Millisecond || bounds.EngineTimeout != 0 {
					t.Fatalf("handoff elapsed=%s engine=%s", elapsed, bounds.EngineTimeout)
				}
			})
		})
	}
}

func TestWorkerSharedSearchNamesEveryOrigin(t *testing.T) {
	h := newHost(t)
	for _, slug := range []string{"atlas", "beta"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "Use metric units", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	var bounds extmgr.MemoryReadBounds
	reader := slowProjects{bounds: &bounds, entries: []wire.MemoryEntry{
		{ID: "global", Text: "Use metric units", Layer: "fact", Status: "active", SourceRef: kb.RememberSource(doc)},
		projectHit("beta"), projectHit("atlas"),
	}}
	c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(func(context.Context) bool { return true }))
	rows, status, _ := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)(t.Context(), "browser gate")
	want := []string{"[no project] Use metric units", "[project:beta] Browser gate for beta", "[project:atlas] Browser gate for atlas"}
	if status != "ok" || len(rows) != len(want) {
		t.Fatal(status, rows)
	}
	for i := range want {
		if rows[i].Text != want[i] {
			t.Errorf("row %d: %q want %q", i, rows[i].Text, want[i])
		}
	}
}
