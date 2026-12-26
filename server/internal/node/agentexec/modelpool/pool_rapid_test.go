package modelpool

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

// fakeWorker is a deterministic Worker port double.
type fakeWorker struct {
	key          WarmKey
	alive        bool
	requests     int
	cmds         []string
	destroyCount atomic.Int32
}

func newFakeWorker(key WarmKey) *fakeWorker {
	return &fakeWorker{key: key, alive: true}
}

func (w *fakeWorker) WarmKey() WarmKey                  { return w.key }
func (w *fakeWorker) Alive() bool                       { return w.alive }
func (w *fakeWorker) Requests() int                     { return w.requests }
func (w *fakeWorker) AddRequest()                       { w.requests++ }
func (w *fakeWorker) SnapshotDynamicCommands() []string { return w.cmds }
func (w *fakeWorker) Destroy() {
	w.alive = false
	w.destroyCount.Add(1)
}

func rpKey(launcher string) WarmKey {
	return NewWarmKey(NewProcKey(launcher, [32]byte{}), "", [32]byte{}, "", "")
}

// startOrReuse drives acquire + worker registration exactly like the node caller.
func startOrReuse(t *testing.T, p *Pool, key WarmKey) (*fakeWorker, Worker, bool) {
	t.Helper()
	reused, victim, acquired := p.Acquire(key, "hello")
	if !acquired {
		return nil, victim, false
	}
	if victim != nil {
		victim.Destroy()
	}
	if w, ok := reused.(*fakeWorker); ok && w != nil {
		return w, nil, true
	}
	w := newFakeWorker(key)
	if !p.SetActive(key.Proc(), w) {
		t.Fatal("SetActive rejected after acquire")
	}
	return w, nil, true
}

// TestRapidPoolSelectionLRU fills a generated-capacity pool, touches keys in a generated order, and proves the next
// new key evicts exactly the least-recently-released worker.
func TestRapidPoolSelectionLRU(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxWorkers := rapid.IntRange(1, 4).Draw(rt, "maxWorkers")
		p := NewPool(WithMaxWorkers(maxWorkers))
		defer p.Close()

		keys := make([]WarmKey, maxWorkers)
		workers := make(map[string]*fakeWorker, maxWorkers)
		lastTouch := make(map[string]int, maxWorkers)
		tick := 0

		// Fill every slot once, in order. Release bumps the pool generation, so release order is recency order.
		for i := range maxWorkers {
			key := rpKey("k" + string(rune('a'+i)))
			keys[i] = key
			w, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("initial fill acquire rejected")
			}
			workers[key.Proc().LauncherKey()] = w
			p.Release(key.Proc(), w, true, false)
			tick++
			lastTouch[key.Proc().LauncherKey()] = tick
		}

		// Touch a generated sequence of existing keys (some repeated), updating recency.
		touches := rapid.IntRange(0, maxWorkers*2).Draw(rt, "touches")
		for range touches {
			idx := rapid.IntRange(0, maxWorkers-1).Draw(rt, "idx")
			key := keys[idx]
			w, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("touch acquire rejected")
			}
			p.Release(key.Proc(), w, true, false)
			tick++
			lastTouch[key.Proc().LauncherKey()] = tick
		}

		// Independent expectation: the smallest touch tick is the LRU victim.
		wantVictim := ""
		wantTick := int(^uint(0) >> 1)
		for launcher, tk := range lastTouch {
			if tk < wantTick {
				wantTick, wantVictim = tk, launcher
			}
		}

		fresh := rpKey("fresh")
		_, victim, acquired := p.Acquire(fresh, "hello")
		if !acquired {
			t.Fatal("new key on all-idle full pool must evict and acquire")
		}
		vw := victim.(*fakeWorker)
		if got := vw.WarmKey().Proc().LauncherKey(); got != wantVictim {
			t.Fatalf("LRU victim = %q, want %q", got, wantVictim)
		}
		if p.SlotCount() != maxWorkers {
			t.Fatalf("slot count after eviction = %d, want %d", p.SlotCount(), maxWorkers)
		}
	})
}

// TestRapidPoolBusyRejection proves a busy key is never double-served and a full all-busy pool goes cold.
func TestRapidPoolBusyRejection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxWorkers := rapid.IntRange(1, 3).Draw(rt, "maxWorkers")
		p := NewPool(WithMaxWorkers(maxWorkers))
		defer p.Close()

		keys := []WarmKey{rpKey("a"), rpKey("b"), rpKey("c"), rpKey("d")}
		var held []*fakeWorker
		for i := 0; i < maxWorkers; i++ {
			w, _, ok := startOrReuse(t, p, keys[i])
			if !ok {
				t.Fatal("fill acquire rejected")
			}
			held = append(held, w) // left busy
		}
		if _, _, acquired := p.Acquire(keys[maxWorkers], "hello"); acquired {
			t.Fatal("full all-busy pool must reject a new key")
		}
		if _, _, acquired := p.Acquire(keys[0], "hello"); acquired {
			t.Fatal("busy key must reject a second request")
		}
		// Free the first slot; the key can be acquired again.
		p.Release(keys[0].Proc(), held[0], false, false)
		if _, _, acquired := p.Acquire(keys[0], "hello"); !acquired {
			t.Fatal("acquire after release must succeed")
		}
	})
}

// TestRapidPoolRotation verifies the request-count cap rotates (destroys and drops) a worker exactly at maxRequests.
func TestRapidPoolRotation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxReq := rapid.IntRange(1, 6).Draw(rt, "maxRequests")
		p := NewPool(WithMaxRequests(maxReq))
		defer p.Close()
		key := rpKey("rot")

		var w *fakeWorker
		for i := 1; i <= maxReq; i++ {
			rw, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("acquire rejected")
			}
			w = rw
			p.Release(key.Proc(), w, true, true)
			if i < maxReq && w.destroyCount.Load() != 0 {
				t.Fatalf("worker rotated early at request %d/%d", i, maxReq)
			}
		}
		if w.destroyCount.Load() != 1 {
			t.Fatalf("worker destroyed %d times after cap, want 1", w.destroyCount.Load())
		}
		if p.SlotCount() != 0 {
			t.Fatal("rotated slot must be dropped")
		}
	})
}

// TestRapidPoolGenerationGuard exercises the generation check directly: a stale generation never evicts, the
// current one does. No timers or sleeps are involved.
func TestRapidPoolGenerationGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := NewPool()
		defer p.Close()
		key := rpKey("gen")
		w, _, ok := startOrReuse(t, p, key)
		if !ok {
			t.Fatal("acquire failed")
		}
		p.Release(key.Proc(), w, true, true) // arms the timer with the current generation

		p.Lock()
		gen := p.slots[key.Proc()].idleGen
		p.Unlock()
		if gen == 0 {
			t.Fatal("expected a nonzero idle generation")
		}
		p.EvictIfIdle(key.Proc(), gen-1) // stale
		if w.destroyCount.Load() != 0 {
			t.Fatal("stale generation evicted the worker")
		}
		p.EvictIfIdle(key.Proc(), gen) // current
		if w.destroyCount.Load() != 1 {
			t.Fatal("current generation did not evict the worker")
		}
		if p.SlotCount() != 0 {
			t.Fatal("evicted slot must be removed")
		}
	})
}

// TestRapidPoolConcurrentRelease hammers acquire/release under -race and asserts the slot cap always holds.
func TestRapidPoolConcurrentRelease(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		goroutines := rapid.IntRange(1, 8).Draw(rt, "goroutines")
		iterations := rapid.IntRange(1, 40).Draw(rt, "iterations")
		p := NewPool(WithMaxWorkers(3))
		defer p.Close()
		keys := []WarmKey{rpKey("k0"), rpKey("k1"), rpKey("k2"), rpKey("k3")}

		var wg sync.WaitGroup
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					key := keys[(g+i)%len(keys)]
					reused, victim, acquired := p.Acquire(key, "hello")
					if victim != nil {
						victim.Destroy()
					}
					if !acquired {
						continue
					}
					w, ok := reused.(*fakeWorker)
					if !ok || w == nil {
						w = newFakeWorker(key)
						p.SetActive(key.Proc(), w)
					}
					p.Release(key.Proc(), w, i%3 != 0, true)
					if p.SlotCount() > 3 {
						t.Errorf("slot cap violated: %d", p.SlotCount())
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

// TestRapidSlashMatching generates prompt/command pairs and checks the stage-1 boundary matcher never matches a
// command inside a larger token.
func TestRapidSlashMatching(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cmd := rapid.SampledFrom([]string{"plan", "grill-me", "learn"}).Draw(rt, "cmd")
		prefix := rapid.SampledFrom([]string{"/", "  /", "\t/"}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", " ", "\t", " arg", "\n", "x"}).Draw(rt, "suffix")
		prompt := prefix + cmd + suffix
		cmds := map[string]struct{}{cmd: {}}
		want := suffix == "" || suffix[0] == ' ' || suffix[0] == '\t' || suffix[0] == '\n'
		if got := PromptMatchesSlashCommand(prompt, cmds); got != want {
			t.Fatalf("PromptMatchesSlashCommand(%q) = %v, want %v", prompt, got, want)
		}
	})
}

func TestPoolSetActiveAndReleaseAfterStopProfile(t *testing.T) {
	p := NewPool()
	defer p.Close()

	key := rpKey("profile-a")
	if _, _, ok := p.Acquire(key, "hello"); !ok {
		t.Fatal("initial acquire failed")
	}
	// Profile drain removes the slot while worker w1 is still starting up.
	p.StopProfile("profile-a")
	w1 := newFakeWorker(key)
	if p.SetActive(key.Proc(), w1) {
		t.Fatal("SetActive succeeded after StopProfile evicted the slot")
	}
	p.Release(key.Proc(), w1, false, false)
	if w1.destroyCount.Load() != 1 {
		t.Fatalf("evicted w1 destroyCount = %d, want 1", w1.destroyCount.Load())
	}

	// Re-acquire by a newer caller (w2) after StopProfile: stale caller's SetActive and Release
	// must never clobber w2's active slot.
	if _, _, ok := p.Acquire(key, "hello"); !ok {
		t.Fatal("second acquire failed")
	}
	w2 := newFakeWorker(key)
	if !p.SetActive(key.Proc(), w2) {
		t.Fatal("SetActive rejected valid w2")
	}
	staleW := newFakeWorker(key)
	if p.SetActive(key.Proc(), staleW) {
		t.Fatal("SetActive overwrote an active slot holding a different worker")
	}
	p.Release(key.Proc(), staleW, false, false)
	if staleW.destroyCount.Load() != 1 {
		t.Fatalf("staleW destroyCount = %d, want 1", staleW.destroyCount.Load())
	}
	if w2.destroyCount.Load() != 0 {
		t.Fatalf("stale Release destroyed w2: destroyCount = %d", w2.destroyCount.Load())
	}
	if got := p.WorkerForLauncher("profile-a"); got != w2 {
		t.Fatalf("WorkerForLauncher after stale Release = %v, want w2", got)
	}
	// A stale caller whose startup failed (w == nil) must also leave w2's slot intact.
	p.Release(key.Proc(), nil, false, false)
	if got := p.WorkerForLauncher("profile-a"); got != w2 {
		t.Fatalf("WorkerForLauncher after nil stale Release = %v, want w2", got)
	}
	if _, _, ok := p.Acquire(key, "hello"); ok {
		t.Fatal("stale Release cleared busy flag on w2's active slot")
	}
	p.Release(key.Proc(), w2, true, true)
}

func TestPoolWorkerLookupsSkipNilAndPickMostRecent(t *testing.T) {
	p := NewPool(WithMaxWorkers(4))
	defer p.Close()

	fp1 := [32]byte{1}
	fp2 := [32]byte{2}
	fp3 := [32]byte{3}
	k1 := NewWarmKey(NewProcKey("launcher-a", fp1), "", [32]byte{}, "", "")
	k2 := NewWarmKey(NewProcKey("launcher-a", fp2), "", [32]byte{}, "", "")
	k3 := NewWarmKey(NewProcKey("launcher-a", fp3), "", [32]byte{}, "", "")

	w1, _, ok := startOrReuse(t, p, k1)
	if !ok {
		t.Fatal("acquire k1 failed")
	}
	p.Release(k1.Proc(), w1, true, false)

	w2, _, ok := startOrReuse(t, p, k2)
	if !ok {
		t.Fatal("acquire k2 failed")
	}
	p.Release(k2.Proc(), w2, true, false)

	// Acquire k3 without calling SetActive yet (cold-starting slot with worker == nil and newest lastUsed).
	if _, _, ok := p.Acquire(k3, "hello"); !ok {
		t.Fatal("acquire k3 failed")
	}

	// SoleWorker must skip k3's nil worker and return w2 (the newest live worker).
	if got := p.SoleWorker(); got != w2 {
		t.Fatalf("SoleWorker() = %v, want w2", got)
	}
	// WorkerForLauncher and WorkersByLauncher must deterministically return w2 across repeated calls.
	for range 32 {
		if got := p.WorkerForLauncher("launcher-a"); got != w2 {
			t.Fatalf("WorkerForLauncher(launcher-a) = %v, want w2", got)
		}
		if got := p.WorkersByLauncher()["launcher-a"]; got != w2 {
			t.Fatalf("WorkersByLauncher()[launcher-a] = %v, want w2", got)
		}
	}
	p.Release(k3.Proc(), nil, false, false)
}

func TestDefaultOutputSanitizerAndResolveCodexCommandBounds(t *testing.T) {
	var s defaultOutputSanitizer
	if got := s.RedactAndClip("hello", -1); got != "" {
		t.Fatalf("RedactAndClip(hello, -1) = %q, want empty", got)
	}
	if got := s.RedactAndClip("hello", 0); got != "" {
		t.Fatalf("RedactAndClip(hello, 0) = %q, want empty", got)
	}
	if got := s.RedactAndClip("hello", 2); got != "he" {
		t.Fatalf("RedactAndClip(hello, 2) = %q, want he", got)
	}

	ports := NewCodexResolvePorts(
		func() []string { return nil },
		func(path string, _ bool, env []string) (string, []string, error) { return path, env, nil },
		func(context.Context, []string, []string, string, string) error { return nil },
		func(argv, env []string, _, _ string) ([]string, []string) { return argv, env },
	)
	absBin := filepath.Join(t.TempDir(), "codex")
	if _, err := ResolveCodexCommand(context.Background(), absBin, nil, nil, t.TempDir(), nil, t.TempDir(), ports); err == nil {
		t.Fatal("ResolveCodexCommand with empty argv succeeded, want error")
	}
}

func TestRapidPoolStopProfileAndLookupInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := NewPool(WithMaxWorkers(4))
		defer p.Close()
		launchers := []string{"la", "lb"}
		keys := []WarmKey{
			NewWarmKey(NewProcKey("la", [32]byte{1}), "", [32]byte{}, "", ""),
			NewWarmKey(NewProcKey("la", [32]byte{2}), "", [32]byte{}, "", ""),
			NewWarmKey(NewProcKey("lb", [32]byte{1}), "", [32]byte{}, "", ""),
		}
		type pending struct {
			key WarmKey
			w   *fakeWorker
		}
		var starting []pending
		steps := rapid.IntRange(5, 30).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // Acquire (leave starting without SetActive yet)
				k := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, "k")]
				reused, victim, ok := p.Acquire(k, "hi")
				if victim != nil {
					victim.Destroy()
				}
				if ok {
					if rw, ok := reused.(*fakeWorker); ok && rw != nil {
						starting = append(starting, pending{key: k, w: rw})
					} else {
						starting = append(starting, pending{key: k, w: newFakeWorker(k)})
					}
				}
			case 1: // SetActive + Release on a pending entry
				if len(starting) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(starting)-1).Draw(rt, "idx")
				item := starting[idx]
				starting = append(starting[:idx], starting[idx+1:]...)
				active := p.SetActive(item.key.Proc(), item.w)
				keep := active && rapid.Bool().Draw(rt, "keep")
				p.Release(item.key.Proc(), item.w, keep, active)
			case 2: // StopProfile
				l := launchers[rapid.IntRange(0, len(launchers)-1).Draw(rt, "l")]
				p.StopProfile(l)
			case 3: // Verify SoleWorker / WorkerForLauncher invariants
				byL := p.WorkersByLauncher()
				if len(byL) > 0 && p.SoleWorker() == nil {
					rt.Fatalf("SoleWorker() == nil while WorkersByLauncher has %d live workers", len(byL))
				}
				for l, w := range byL {
					if got := p.WorkerForLauncher(l); got != w {
						rt.Fatalf("WorkerForLauncher(%q) = %v, want %v", l, got, w)
					}
				}
			}
		}
		for _, item := range starting {
			p.Release(item.key.Proc(), item.w, false, false)
		}
	})
}
