package dispatchmatch

import (
	"testing"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOverlapPublicationKeepsItsBasis(t *testing.T) {
	cache := NewOverlapCache()
	cache.TodoChanged() // basis 1
	first := []wire.PlanTaskOverlap{{TaskIndex: 0, TodoID: "todo-1"}}
	if !cache.Publish("plan-bg", 1, first) {
		t.Fatal("first publication must report a change")
	}
	first[0].TodoID = "mutated-input"
	if got := cache.Cached("plan-bg"); len(got) != 1 || got[0].TodoID != "todo-1" {
		t.Fatalf("Cached() = %+v, want the stored copy", got)
	}

	basis := cache.TodoChanged()
	if basis != 2 {
		t.Fatalf("TodoChanged() = %d, want 2", basis)
	}
	stale := []wire.PlanTaskOverlap{{TaskIndex: 1, TodoID: "todo-2"}}
	if !cache.Publish("plan-bg", 1, stale) {
		t.Fatal("publishing different overlaps must report a change even on a stale basis")
	}
	if got := cache.Cached("plan-bg"); got != nil {
		t.Fatalf("old overlaps visible: %+v", got)
	}

	// The stale publication is stored at its own version and becomes readable again when the basis moves back to it.
	if got := cache.Cached("plan-bg"); got != nil {
		t.Fatalf("old overlaps visible before the basis returns: %+v", got)
	}
	cache.mu.Lock()
	cache.version = 1
	cache.mu.Unlock()
	got := cache.Cached("plan-bg")
	if len(got) != 1 || got[0].TaskIndex != 1 || got[0].TodoID != "todo-2" {
		t.Fatalf("Cached() after basis return = %+v, want the stored stale entry", got)
	}
	got[0].TodoID = "mutated-read"
	again := cache.Cached("plan-bg")
	if again[0].TodoID != "todo-2" {
		t.Fatalf("returned slices share backing storage: %+v", again)
	}

	// An empty publication deletes the entry and reports only a real removal.
	if !cache.Publish("plan-bg", 1, nil) {
		t.Fatal("empty publication must report removal of nonempty overlaps")
	}
	if cache.Publish("plan-bg", 1, nil) {
		t.Fatal("empty publication must report no change after the entry was removed")
	}
	if cache.Cached("plan-bg") != nil {
		t.Fatal("removed overlaps still visible")
	}
	cache.Publish("plan-bg", 1, []wire.PlanTaskOverlap{{TaskIndex: 2}})
	if !cache.Publish("plan-bg", 1, nil) {
		t.Fatal("empty publication must report removal of nonempty overlaps")
	}
}

func TestOverlapClaimRefreshDeduplicatesBasis(t *testing.T) {
	cache := NewOverlapCache()
	if ver, ok := cache.ClaimRefresh("conv1"); ver != 0 || !ok {
		t.Fatalf("first claim = (%d,%v), want (0,true)", ver, ok)
	}
	if ver, ok := cache.ClaimRefresh("conv1"); ver != 0 || ok {
		t.Fatalf("duplicate claim = (%d,%v), want (0,false)", ver, ok)
	}
	cache.TodoChanged()
	if ver, ok := cache.ClaimRefresh("conv1"); ver != 1 || !ok {
		t.Fatalf("new-basis claim = (%d,%v), want (1,true)", ver, ok)
	}
}
