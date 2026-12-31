package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// #26506 ARK P2 follow-up: the transcript scan cache memoizes take verdicts on file identity.

func TestHeldScanCacheMemoizesOnFileIdentity(t *testing.T) {
	c := &heldScanCache{}
	mt := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	if _, ok := c.get("k", mt, 100); ok {
		t.Fatal("empty cache must miss")
	}
	c.put("k", mt, 100, true)
	if got, ok := c.get("k", mt, 100); !ok || !got {
		t.Fatalf("same identity must hit cached taken=true: got=%v ok=%v", got, ok)
	}
	// A growth (append) changes size -> miss even at the same mtime tick.
	if _, ok := c.get("k", mt, 101); ok {
		t.Fatal("size change must invalidate the entry")
	}
	// A new mtime with the same size (rotation/replace) -> miss.
	if _, ok := c.get("k", mt.Add(time.Second), 100); ok {
		t.Fatal("mtime change must invalidate the entry")
	}
	c.put("k", mt.Add(time.Second), 100, false)
	if got, ok := c.get("k", mt.Add(time.Second), 100); !ok || got {
		t.Fatalf("new verdict must be cached as taken=false: got=%v ok=%v", got, ok)
	}
}

func TestHeldScanCachePruneScopedToSessionRecords(t *testing.T) {
	c := &heldScanCache{}
	mt := time.Now()
	c.put("sessA\x00"+"key1", mt, 1, true)
	c.put("sessA\x00"+"key2", mt, 1, false)
	c.put("sessB\x00"+"key3", mt, 1, true)
	// sessA's key1 record is gone from the log; key2 remains; sessB untouched.
	c.prune("sessA", map[string]bool{"key2": true})
	if _, ok := c.get("sessA\x00"+"key1", mt, 1); ok {
		t.Fatal("pruned record's cache entry must be removed")
	}
	if _, ok := c.get("sessA\x00"+"key2", mt, 1); !ok {
		t.Fatal("live record's cache entry must survive")
	}
	if _, ok := c.get("sessB\x00"+"key3", mt, 1); !ok {
		t.Fatal("other session's cache entry must survive")
	}
}

// taken scans a real transcript once, caches the verdict, and reuses it for an unchanged
// file; a later append that carries the take line changes the file identity and yields the new verdict.
func TestHeldRecordTakenMemoizesAndInvalidatesOnAppend(t *testing.T) {
	var l HeldSends
	const id = "0d000000-0000-4000-8000-000000000020"
	text := "Memoized take verdict message."
	p := filepath.Join(t.TempDir(), id+".jsonl")
	appendLine := func(line string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	appendLine(`{"type":"system","content":"Held peer message — from Release lead (peer claims name: Persona); review"}`)
	h := heldSend{send: dialogwire.HeldSend{Text: text}, at: time.Now(), offset: 0}

	// No take line yet: false, and an entry is cached.
	if l.scans.taken(p, id, h) {
		t.Fatal("message not yet taken must report false")
	}
	key := id + "\x00" + heldRecordKey(h)
	l.scans.mu.Lock()
	entry, cached := l.scans.m[key]
	l.scans.mu.Unlock()
	if !cached {
		t.Fatal("first scan must populate the cache")
	}
	if entry.taken {
		t.Fatal("cached verdict must be false")
	}
	// Unchanged file: the cache serves the same verdict without a rescan (the entry stays identical).
	if l.scans.taken(p, id, h) {
		t.Fatal("cached false verdict must be reused")
	}
	l.scans.mu.Lock()
	entry2 := l.scans.m[key]
	l.scans.mu.Unlock()
	if entry2 != entry {
		t.Fatal("unchanged file must reuse the cached entry")
	}
	// Append the take line: size/mtime change -> rescan -> true.
	appendLine(`{"type":"queue-operation","operation":"enqueue","content":"` + text + `"}`)
	if !l.scans.taken(p, id, h) {
		t.Fatal("after the take line is appended the verdict must become true")
	}
	l.scans.mu.Lock()
	entry3 := l.scans.m[key]
	l.scans.mu.Unlock()
	if !entry3.taken {
		t.Fatal("invalidated cache must hold the new taken=true verdict")
	}
}

// Concurrency soak for the #26506 ARK expiry-race fix: continuous adds of fresh records and reconciles (which prune
// expired records) must never wipe a concurrently added live record. Run under -race in CI/devbox.
func TestHeldSendReconcileConcurrentAddAndExpiry(t *testing.T) {
	l := &HeldSends{}
	const id = "0d000000-0000-4000-8000-000000000021"
	from := dialogwire.HeldSend{From: "Release lead"}
	now := time.Now()
	// Seed an expired record so the all-expired pruning branch is reachable from the first reconciles.
	l.Add(id, "expired seed", from, "", false, now.Add(-heldSendKeep-time.Hour), 0)

	var wg sync.WaitGroup
	var adds, reconciles, scans atomic.Int64
	stop := make(chan struct{})
	stopWorkers := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer stopWorkers() // also when the wait below fails
	wg.Add(2)
	go func() {
		defer wg.Done()
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			adds.Add(1)
			l.Add(id, fmt.Sprintf("fresh concurrent message %d-%d", i, time.Now().UnixNano()),
				from, dialogwire.HeldNoMode, true, time.Now(), 0)
			i++
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			reconciles.Add(1)
			l.reconcile(id, time.Now(), nil, HeldEpisodeFromStatus(""))
		}
	}()
	// Also exercise the scan cache concurrently through the log's lock paths.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			scans.Add(1)
			_ = l.HasConfirmed(id, time.Now())
			_ = l.HasRecords(id)
		}
	}()
	// Soak until every worker has run 30,000 times rather than for a fixed 400 ms: the same work on any machine
	// (on a development Mac about 0.1 s, and 0.6 s under -race, where 400 ms gave ~19,000 reconciles).
	waitForTitle(t, "30,000 runs of each concurrent worker", func() bool {
		return adds.Load() >= 30_000 && reconciles.Load() >= 30_000 && scans.Load() >= 30_000
	})
	stopWorkers()

	l.mu.Lock()
	remaining := append([]heldSend(nil), l.sent[id]...)
	l.mu.Unlock()
	if len(remaining) == 0 {
		t.Fatal("concurrent expiry pruning wiped the session's records including fresh adds")
	}
	for _, h := range remaining {
		if time.Since(h.at) > heldSendKeep {
			t.Fatalf("an expired record survived reconcile: %s", h.send.Text)
		}
	}
}

// The cache file identity uses stat metadata; a missing path falls back to a direct scan without caching.
func TestHeldRecordTakenMissingPath(t *testing.T) {
	var l HeldSends
	h := heldSend{send: dialogwire.HeldSend{Text: "x"}, at: time.Now()}
	if l.scans.taken(filepath.Join(t.TempDir(), "absent.jsonl"), "s", h) {
		t.Fatal("missing transcript must report not taken")
	}
}
