package transcriptindex

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestSessionMarksWaitForTheFirstPrompt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	_ = os.WriteFile(p, []byte(`{"type":"session_meta","payload":{"originator":"codex-bot"}}`+"\n"), 0o600)
	if m := SessionMarks(p); m.Originator != "codex-bot" || m.First != "" {
		t.Fatalf("%+v", m)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	fmt.Fprintln(f, `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"hello there"}]}}}`)
	_ = f.Close()
	if m := SessionMarks(p); m.First != "hello there" {
		t.Fatalf("read again once it grew: %+v", m)
	}
}

// Marks of transcripts that left the window or were deleted are dropped once nobody asked for them in marksIdle; the
// files still asked for keep theirs. A machine whose script runs `claude -p` hundreds of times a day (#2105) no longer
// holds one entry per transcript it ever saw for the node's whole uptime.
func TestSessionMarksCacheSweep(t *testing.T) {
	now := time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)
	marksCache.Lock()
	saved, savedSwept := marksCache.m, marksCache.swept
	marksCache.m, marksCache.swept = map[string]*marksEntry{}, time.Time{}
	marksCache.Unlock()
	marksNow = func() time.Time { return now }
	t.Cleanup(func() {
		marksNow = time.Now
		marksCache.Lock()
		marksCache.m, marksCache.swept = saved, savedSwept
		marksCache.Unlock()
	})
	cached := func() int {
		marksCache.Lock()
		defer marksCache.Unlock()
		return len(marksCache.m)
	}

	dir := t.TempDir()
	const runs = 2000
	paths := make([]string, runs)
	for i := range paths {
		paths[i] = filepath.Join(dir, fmt.Sprintf("run-%04d.jsonl", i))
		body := `{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"run ` + fmt.Sprint(i) + `"}]}}` + "\n"
		if err := os.WriteFile(paths[i], []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start := heapInUse() // the paths are made before: what is measured is the cache's own
	for i, p := range paths {
		if m := SessionMarks(p); m.First != fmt.Sprintf("run %d", i) {
			t.Fatalf("%s: %+v", p, m)
		}
	}
	if n := cached(); n != runs {
		t.Fatalf("cached %d, want %d", n, runs)
	}
	held := heapInUse() - start
	live := paths[0]
	for _, p := range paths[1:] {
		_ = os.Remove(p)
	}
	SessionMarks(paths[1]) // a caller that still has a deleted path drops it at once
	if n := cached(); n != runs-1 {
		t.Fatalf("cached %d after a deleted path was asked for, want %d", n, runs-1)
	}

	// The live transcript is still asked for by every scan; the deleted ones are not.
	for step := time.Duration(0); step <= marksIdle+marksSweepEvery; step += 20 * time.Second {
		now = now.Add(20 * time.Second)
		if m := SessionMarks(live); m.First != "run 0" {
			t.Fatalf("live marks: %+v", m)
		}
	}
	if n := cached(); n != 1 {
		t.Fatalf("cached %d after the idle limit, want only the live transcript", n)
	}
	left := heapInUse() - start
	runtime.KeepAlive(paths)
	t.Logf("%d transcripts with a first prompt of at most %d bytes seen, then deleted: the cache held %.0f KB (%.0f B each), %.0f KB after the sweep",
		runs, len("run 1999"), float64(held)/1024, float64(held)/runs, float64(left)/1024)
	marksCache.Lock()
	_, ok := marksCache.m[live]
	marksCache.Unlock()
	if !ok {
		t.Fatal("the live transcript's marks were dropped")
	}

	// Nobody asks any more (the transcript left the window): the next sweep drops it too.
	other := filepath.Join(dir, "other.jsonl")
	_ = os.WriteFile(other, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"other"}]}}`+"\n"), 0o600)
	now = now.Add(marksIdle + marksSweepEvery)
	SessionMarks(other)
	marksCache.Lock()
	_, ok = marksCache.m[live]
	marksCache.Unlock()
	if ok || cached() != 1 {
		t.Fatalf("cached %d (live kept %v) once nobody asked for it, want only the new one", cached(), ok)
	}
	if m := SessionMarks(live); m.First != "run 0" {
		t.Fatalf("read again: %+v", m)
	}
}

func heapInUse() int64 {
	var ms runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}
