package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Access is checked once, after the engine answers: whatever changed during the
// read decides what is delivered.
func TestReviewDelivery(t *testing.T) {
	for _, mode := range []string{"otherProject", "local", "sensitive", "merged", "retired", "switch", "noProject", "timeout", "disabled", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			h := newHost(t)
			h.e.Store.RecordSourceEvents = func() bool { return true }
			for _, slug := range []string{"atlas", "beta", "gamma"} {
				if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
					t.Fatal(err)
				}
			}
			hit := projectHit("beta")
			if mode == "retired" {
				if err := h.e.AppendProjectMemory("beta", kb.ProjectMemoryRecord{ID: "old", Type: kb.ProjectMemoryDecision, Decision: hit.Text, Verification: kb.ProjectMemoryAccepted}); err != nil {
					t.Fatal(err)
				}
			}
			modify := func() {
				p := &kb.Project{Slug: "beta", Status: "active"}
				switch mode {
				case "otherProject":
					p.Slug, p.LocalOnly = "gamma", true
				case "local":
					p.LocalOnly = true
				case "sensitive":
					p.SensitiveCategories = []string{"health"}
				case "merged":
					p.Status = "merged"
				case "retired":
					if _, err := h.e.RetireProjectMemory("beta", "old", "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
						t.Fatal(err)
					}
					return
				default:
					return
				}
				if err := h.e.Store.PutProject(p); err != nil {
					t.Fatal(err)
				}
			}
			calls, flags := 0, 0
			enabled := func(ctx context.Context) bool {
				flags++
				return mode != "disabled" && (mode != "switch" || flags == 1)
			}
			ctx := t.Context()
			if mode == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
				calls++
				if private || p.AllSharedProjects == (mode == "disabled") {
					t.Fatal(p)
				}
				if mode == "timeout" {
					<-ctx.Done()
				}
				modify()
				return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: p.AllSharedProjects && mode != "legacy", Entries: []wire.MemoryEntry{hit}}}
			})
			search := NewWithSync(h, reader, WithWorkerCrossProjectSearch(enabled)).WorkerSearch(func(context.Context) (string, string) {
				if mode == "noProject" {
					return "task", ""
				}
				return "task", "atlas"
			}, func(string, ...any) {})
			rows, status, _ := search(ctx, "browser gate")
			t.Logf("calls=%d flags=%d rows=%d status=%q", calls, flags, len(rows), status)
			// Local retirement leaves the provider copy available until the provider removes it.
			wantHit := mode == "retired" || mode == "noProject" || mode == "otherProject" || mode == "legacy"
			if calls != 1 || wantHit != (len(rows) > 0) {
				t.Errorf("unexpected release %v", rows)
			}
			if wantHit && (len(rows) != 1 || rows[0].Text != "[project:beta] "+hit.Text || status != "ok") {
				t.Errorf("wrong result: %v", rows)
			}
			if mode == "timeout" && status != "unavailable" {
				t.Error(status)
			}
		})
	}
}
