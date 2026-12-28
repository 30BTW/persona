package relay

import (
	"sync"
	"testing"
)

func TestRefCountsAcquireRelease(t *testing.T) {
	var mu sync.Mutex
	m := map[string]int{}
	r := NewRefCounts(&mu, &m)
	rel1 := r.Acquire("a")
	rel2 := r.Acquire("a")
	if got := r.Count("a"); got != 2 {
		t.Fatalf("count=%d want 2", got)
	}
	rel1()
	if got := r.Count("a"); got != 1 {
		t.Fatalf("count=%d want 1", got)
	}
	rel1() // once-guarded: a duplicate release does not drop below one
	if got := r.Count("a"); got != 1 {
		t.Fatalf("duplicate release changed count to %d", got)
	}
	rel2()
	if got := r.Count("a"); got != 0 {
		t.Fatalf("count=%d want 0", got)
	}
	if _, ok := m["a"]; ok {
		t.Fatal("the key was not deleted at zero")
	}
}

func TestRefCountsSetClearKeys(t *testing.T) {
	var mu sync.Mutex
	var m map[string]int
	r := NewRefCounts(&mu, &m)
	r.Set("a", 3)
	r.Set("b", 1)
	if got := r.Keys(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("keys=%v", got)
	}
	r.Set("a", 0)
	if got := r.Count("a"); got != 0 {
		t.Fatalf("set zero left %d", got)
	}
	r.Clear("b")
	if got := r.Keys(); len(got) != 0 {
		t.Fatalf("clear left %v", got)
	}
}

func TestRefCountsLockedVariants(t *testing.T) {
	var mu sync.Mutex
	m := map[string]int{}
	r := NewRefCounts(&mu, &m)
	mu.Lock()
	r.AddLocked("a")
	r.AddLocked("a")
	r.ReleaseLocked("a")
	r.SetLocked("b", 2)
	keys := r.KeysLocked()
	mu.Unlock()
	if r.Count("a") != 1 || r.Count("b") != 2 || len(keys) != 2 {
		t.Fatalf("locked variants: a=%d b=%d keys=%v", r.Count("a"), r.Count("b"), keys)
	}
}
