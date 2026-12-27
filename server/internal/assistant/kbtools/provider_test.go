package kbtools_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/kbtools/kbtoolstest"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/extmgr"
)

func TestMemoryScenePreservesPoolMetadata(t *testing.T) {
	pool := memoryapp.CachedPool([]memoryapp.Entry{{}}, false, []string{"pool"}, 4096, map[string]int{"old": 2}, nil)
	r := &kbtoolstest.SceneReader{Scene: []extmgr.MemorySourceRead{{Err: context.DeadlineExceeded}}}
	read := func() memoryapp.Merged {
		return kbtools.ReadScene(t.Context(), r, (memoryapp.Scene{}).WithCallerScene(wire.MemoryCallerSceneOwnerMain), true, pool)
	}
	if b := read(); b.Tagged() || b.Budget() != 4096 || !slices.Equal(b.Names(), pool.Names()) || b.Drops()["old"] != 2 || len(b.Entries()) != len(pool.Entries()) {
		t.Fatal(b)
	}
	if r.Budget <= 0 || r.Budget > 350*time.Millisecond {
		t.Fatalf("legacy budget: %s", r.Budget)
	}
	r.Scene = append(r.Scene, extmgr.MemorySourceRead{Name: "new", Extension: "sample", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "added", Text: "sample", Status: "active"}}}}, Drops: map[string]int{"where": 1}})
	if b := read(); b.Tagged() || b.Budget() != 4096 || !slices.Equal(b.Names(), []string{"new", "pool"}) || b.Drops()["old"] != 2 || b.Drops()["sample/where"] != 1 || len(pool.Drops()) != 1 {
		t.Fatal(b)
	}
}

func TestSceneQueryPrivacyBeforeDispatch(t *testing.T) {
	r := &kbtoolstest.SceneReader{Configured: true}
	pool := memoryapp.CachedPool([]memoryapp.Entry{{}}, true, nil, 0, nil, nil)
	for _, query := range []string{"my API key", "my passphrase", "medical diagnosis", "API_KEY", "pass-word"} {
		if got := kbtools.ReadScene(t.Context(), r, memoryapp.Scene{}.WithQuery(query), false, pool); len(got.Entries()) != 0 {
			t.Fatal("private query restored the legacy pool")
		}
	}
	if len(r.Asked) != 0 {
		t.Fatal("private query reached an engine")
	}
	for _, query := range []string{"hi", strings.Repeat("x", 2049)} {
		kbtools.ReadScene(t.Context(), r, memoryapp.Scene{}.WithQuery(query), false, memoryapp.Merged{})
	}
	if len(r.Asked) != 2 {
		t.Fatal("automatic-only restrictions applied to explicit queries")
	}
}

func TestLegacyScenePrivacy(t *testing.T) {
	r := &kbtoolstest.SceneReader{}
	entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: "local", Text: "Check the work plan", Domain: "work", Status: "active"})
	if !ok {
		t.Fatal("invalid fixture")
	}
	pool := memoryapp.CachedPool([]memoryapp.Entry{entry}, true, nil, 0, nil, nil)
	scene := memoryapp.NewScene("studio", "work", nil, "")
	for _, auto := range []bool{false, true} {
		for _, q := range []string{"my API key", "medical diagnosis", "<context>"} {
			if len(kbtools.ReadScene(t.Context(), r, scene.WithQuery(q), auto, pool).Entries()) != 1 {
				t.Fatal("lost pool")
			}
		}
	}
	if len(r.Asked) != 0 {
		t.Fatal("legacy reader received a private query")
	}
	kbtools.ReadScene(t.Context(), r, scene.WithQuery("delivery"), true, pool)
	if len(r.Asked) != 1 {
		t.Fatal("ordinary query blocked")
	}
}

type expiringReader struct {
	kbtoolstest.SceneReader
	generation uint64
	revoke     bool
}

func (r *expiringReader) MemorySourcesGeneration() uint64 { return r.generation }
func (r *expiringReader) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	if r.revoke {
		r.generation++
		return nil
	}
	<-ctx.Done()
	return nil
}
func TestSceneDeadlineKeepsOnlyLivePool(t *testing.T) {
	r := &expiringReader{}
	pool := memoryapp.CachedPool([]memoryapp.Entry{{}}, true, nil, 42, nil, new(uint64))
	read := func(ctx context.Context) int {
		return kbtools.ReadScene(ctx, r, memoryapp.Scene{}.WithQuery("delivery"), true, pool).Budget()
	}
	if read(t.Context()) != 42 {
		t.Error("timeout lost current pool")
	}
	r.Configured = true
	if read(t.Context()) != 0 {
		t.Error("primary timeout restored the legacy pool")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if read(ctx) != 0 {
		t.Error("cancelled parent")
	}
	r.Configured = false
	r.revoke = true
	if read(t.Context()) != 0 {
		t.Error("revoked pool")
	}
}

func TestSceneLostGrantDropsPool(t *testing.T) {
	r := &kbtoolstest.SceneReader{Configured: true, Scene: []extmgr.MemorySourceRead{{Err: memorypurge.ErrRevoked}}}
	pool := memoryapp.CachedPool([]memoryapp.Entry{{}}, true, nil, 42, nil, nil)
	if got := kbtools.ReadScene(t.Context(), r, memoryapp.Scene{}.WithQuery("delivery"), true, pool); len(got.Entries()) != 0 {
		t.Fatal("retained pool after explicit revocation")
	}
}

func TestSceneFiltersSensitiveLiveAndCachedEntries(t *testing.T) {
	private := wire.MemoryEntry{ID: "scoped", Text: "Sample personal note", Domain: "life", Status: "active"}
	entries, _, _, _ := memoryapp.BatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{private}}})
	if len(entries) != 1 {
		t.Fatal("invalid fixture")
	}
	pool := memoryapp.CachedPool(entries, true, nil, 0, nil, nil)
	reader := &kbtoolstest.SceneReader{}
	scene := (memoryapp.Scene{}).WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff)
	if len(kbtools.ReadScene(t.Context(), reader, scene, true, pool).Entries()) != 0 {
		t.Error("personal cache disclosed")
	}
	reader.Scene = []extmgr.MemorySourceRead{{Extension: "sample", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{private}}}}}
	for _, cache := range []memoryapp.Merged{{}, pool} {
		if len(kbtools.ReadScene(t.Context(), reader, scene, true, cache).Entries()) != 0 {
			t.Error("personal result disclosed")
		}
	}
	if len(kbtools.ReadScene(t.Context(), reader, scene.WithCallerScene(wire.MemoryCallerSceneOwnerMain), true, pool).Entries()) != 1 {
		t.Error("owner result lost")
	}
}

func TestReadSceneFiltersProviderOnColdAndWarmCache(t *testing.T) {
	r := &kbtoolstest.SceneReader{Scene: []extmgr.MemorySourceRead{{
		Extension: "sample", Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{
			{ID: "private", Domain: "health", Text: "private sample", Status: "active"},
			{ID: "work", Domain: "work", Text: "work sample", Status: "active"},
		}}},
	}}}
	owner := memoryapp.Scene{}.WithCallerScene(wire.MemoryCallerSceneOwnerMain)
	work := memoryapp.Scene{}.WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	pool := kbtools.ReadScene(t.Context(), r, owner, false, memoryapp.Merged{})
	if len(pool.Entries()) != 2 {
		t.Fatal("owner did not receive both records")
	}
	for _, cached := range []memoryapp.Merged{{}, pool} {
		got := kbtools.ReadScene(t.Context(), r, work, false, cached).Entries()
		if len(got) != 1 || got[0].ID() != "work" {
			t.Fatalf("work scene received unexpected records: %v", got)
		}
	}
}
