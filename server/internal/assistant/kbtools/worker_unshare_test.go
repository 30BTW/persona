package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestReviewUnshare(t *testing.T) {
	for _, mode := range []string{"before", "after", "stable", "rename", "slugChanged"} {
		t.Run(mode, func(t *testing.T) {
			h := newHost(t)
			if _, err := h.e.ApplyUser(kb.KindProject, "beta", kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
				t.Fatal(err)
			}
			put := func(tags []string) {
				if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Release", Body: "Browser gate", Tags: tags}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			put([]string{kb.RememberTag, kb.WorkerShareTag})
			doc, _ := h.e.Store.Item(kb.KindDoc, retainedRememberID)
			hit := projectHit("beta")
			hit.Observation = true
			hit.SourceRefs = []string{hit.SourceRef, kb.RememberSource(doc)}
			reader := &versionedWorker{generation: 1, semanticReadFunc: func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
				if !p.AllSharedProjects {
					t.Fatal("missing grant")
				}
				return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: true, Entries: []wire.MemoryEntry{hit}}}
			}}
			flags := 0
			enabled := func(context.Context) bool {
				flags++
				if (flags == 2 && mode == "before") || (flags == 3 && mode == "after") {
					v := h.e.Store.MutationVersion()
					put([]string{kb.RememberTag})
					now, ok := h.e.Store.Item(kb.KindDoc, retainedRememberID)
					if !ok || kb.SharedRemember(now) {
						t.Fatal("unshare failed")
					}
					t.Logf("shared=false kb=%d->%d provider=%d", v, h.e.Store.MutationVersion(), reader.generation)
				}
				if flags == 2 && (mode == "rename" || mode == "slugChanged") {
					slug := "beta"
					if mode == "slugChanged" {
						slug = "delta"
					}
					platformtest.ArchiveWriter(h.e.Store.Dir)(t, "projects/beta/meta.json", `{"name":"New label","slug":"`+slug+`"}`)
				}
				return true
			}
			search := NewWithSync(h, reader, WithWorkerCrossProjectSearch(enabled)).WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "" }, t.Logf)
			rows, status, _ := search(t.Context(), "browser gate")
			t.Logf("flags=%d rows=%d status=%s", flags, len(rows), status)
			if (len(rows) > 0) != (mode == "stable" || mode == "rename") {
				t.Error("unexpected result")
			}
		})
	}
}
