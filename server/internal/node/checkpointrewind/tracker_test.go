package checkpointrewind

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCheckpointEndIsCapturedOffTheCallingPath(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	defer func() { _ = r.tracker.Wait(context.Background(), "session-1") }()
	r.write("a.txt", "working tree\n")
	start := time.Now()
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: r.dir, Status: proto.StatusWorking}})
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: r.dir, Status: proto.StatusDone}})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("turn-end handling blocked for %s", elapsed)
	}
	refs := waitForRefs(t, r, "session-1", 1)
	if len(refs) != 1 {
		t.Fatalf("turn-end refs: %+v", refs)
	}
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: r.dir, Status: proto.StatusDone}})
	if len(refsNow(t, r, "session-1")) != 1 {
		t.Fatal("the same turn was captured twice")
	}
}

func TestCheckpointQueuesTheNextTurnAndWaitsBeforeItStarts(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	cwds := []string{filepath.Join(r.dir, "a"), filepath.Join(r.dir, "b"), filepath.Join(r.dir, "c")}
	for _, cwd := range cwds {
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	firstStarted := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var calls []string
	r.hold = func(cwd string) {
		mu.Lock()
		calls = append(calls, cwd)
		n := len(calls)
		mu.Unlock()
		if n == 1 {
			close(firstStarted)
			<-release
		}
	}
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[0], Status: proto.StatusWorking}})
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[0], Status: proto.StatusDone}})
	<-firstStarted
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[1], Status: proto.StatusWorking}})
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[1], Status: proto.StatusDone}})
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[2], Status: proto.StatusWorking}})
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Cwd: cwds[2], Status: proto.StatusDone}})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	waited := make(chan error, 1)
	go func() { waited <- r.tracker.Wait(ctx, "session-1") }()
	select {
	case err := <-waited:
		t.Fatalf("wait returned before the capture was done: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if !slices.Equal(got, cwds) {
		t.Fatalf("captures = %v, want FIFO queue %v", got, cwds)
	}
}

func TestCheckpointFirstDoneObservationIsCaptured(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	defer func() { _ = r.tracker.Wait(context.Background(), "session-1") }()
	r.known = map[string]string{"session-1": r.dir}
	r.tracker.NoteEnds(r, t.Logf, []proto.Session{{SessionID: "session-1", Status: proto.StatusDone}})
	if refs := waitForRefs(t, r, "session-1", 1); len(refs) != 1 {
		t.Fatalf("first done observation refs: %+v", refs)
	}
}

func TestCheckpointPathBytesLimitAndConcurrencyCap(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []struct {
		name string
		size int
	}{{"a.bin", 100}, {"b.bin", 200}, {"c.bin", 5000}} {
		if err := os.WriteFile(filepath.Join(dir, f.name), make([]byte, f.size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Stops as soon as total exceeds limit (100+200=300 > 150) without adding c.bin (5000), and marks truncated.
	if got, scanned, totalFiles, truncated, err := MeasurePathBytes(context.Background(), dir, []string{"a.bin", "b.bin", "c.bin"}, 150); err != nil || got != 300 || scanned != 2 || totalFiles != 3 || !truncated {
		t.Fatalf("MeasurePathBytes = (%d, %d/%d, trunc=%v, %v), want (300, 2/3, true, nil)", got, scanned, totalFiles, truncated, err)
	}

	// NoteEnds bounds concurrent background captures to maxConcurrent.
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var cur, peak, done atomic.Int32
	r.hold = func(string) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		cur.Add(-1)
		done.Add(1)
	}
	var rows []proto.Session
	for i := range 8 {
		rows = append(rows, proto.Session{SessionID: fmt.Sprintf("sess-%d", i), Cwd: r.dir, Status: proto.StatusDone})
	}
	r.tracker.NoteEnds(r, t.Logf, rows)
	for range maxConcurrent {
		<-entered
	}
	select {
	case <-entered:
		t.Fatalf("more than %d concurrent captures entered", maxConcurrent)
	default:
	}
	close(release)
	for _, row := range rows {
		if err := r.tracker.Wait(context.Background(), row.SessionID); err != nil {
			t.Fatal(err)
		}
	}
	if done.Load() != 8 || peak.Load() > maxConcurrent {
		t.Fatalf("done=%d peak=%d, want done=8 peak<=%d", done.Load(), peak.Load(), maxConcurrent)
	}
}
