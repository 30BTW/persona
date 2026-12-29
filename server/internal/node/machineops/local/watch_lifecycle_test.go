package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFsWatchStaleRunCtxDoneDoesNotKillNewerRun(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	w.Start(ctx2, func(changedEvent) {})
	defer w.Close()
	w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: dir, Cwd: dir}}})

	w.mu.Lock()
	stop2, exited2 := w.stop, w.exited
	w.mu.Unlock()
	if stop2 == nil || exited2 == nil {
		t.Fatal("newer run did not start")
	}

	assertRun2Alive := func(label string) {
		t.Helper()
		w.mu.Lock()
		running, curStop := w.running, w.stop
		w.mu.Unlock()
		if !running || curStop != stop2 {
			t.Fatalf("%s: newer run was clobbered (running=%v, sameStop=%v)", label, running, curStop == stop2)
		}
		select {
		case <-stop2:
			t.Fatalf("%s: newer run's stop channel was closed", label)
		default:
		}
		select {
		case <-exited2:
			t.Fatalf("%s: newer run exited unexpectedly", label)
		default:
		}
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	cancel1()

	// Deterministic: stale run takes case <-ctx.Done() while run 2 is active.
	exited1 := make(chan struct{})
	w.run(ctx1, make(chan struct{}), exited1, time.Hour, time.Hour)
	assertRun2Alive("open stale stop")

	// Also exercise the close()+cancel() case where both <-ctx1.Done() and <-stop1 are ready.
	for range 32 {
		closedStop := make(chan struct{})
		close(closedStop)
		ex := make(chan struct{})
		w.run(ctx1, closedStop, ex, time.Hour, time.Hour)
		assertRun2Alive("closed stale stop")
	}
}

func TestFsWatchStartEndsPreviousRun(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	w.Start(ctx1, func(changedEvent) {})
	d := fsWatchParams{Dirs: []fsWatchDir{{Path: dir, Cwd: dir}}}
	w.Set(d)

	w.mu.Lock()
	exited1 := w.exited
	w.mu.Unlock()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ev2 := newEvents()
	w.Start(ctx2, ev2.emit)
	defer w.Close()

	select {
	case <-exited1:
	case <-time.After(2 * time.Second):
		t.Fatal("start did not end the previous run")
	}

	cancel1()
	w.Set(d)

	w.mu.Lock()
	running, stop2, exited2 := w.running, w.stop, w.exited
	w.mu.Unlock()
	if !running || exited2 == exited1 {
		t.Fatalf("new connection did not spawn a fresh run (running=%v, sameExited=%v)", running, exited2 == exited1)
	}

	if err := os.WriteFile(filepath.Join(dir, "fresh.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.poll(ctx2, stop2, time.Hour, time.Hour)
	if c := ev2.next(t); len(c.Dirs) != 1 || c.Dirs[0] != dir {
		t.Fatalf("new run event = %+v", c)
	}
}

func TestFsWatchSetAfterCloseDoesNotResurrectRun(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ev := newEvents()
	w.Start(ctx, ev.emit)
	w.Close()

	// Matches Node.Serve LIFO defers: close() runs before cancel(), while an RPC handler may still call set().
	w.Set(fsWatchParams{
		Dirs: []fsWatchDir{{Path: dir, Cwd: dir}},
		Git:  []string{dir},
	})

	w.mu.Lock()
	running, dirsLen, gitLen := w.running, len(w.dirs), len(w.git)
	w.mu.Unlock()
	if running || dirsLen != 0 || gitLen != 0 {
		t.Fatalf("set after close resurrected watcher: running=%v dirs=%d git=%d", running, dirsLen, gitLen)
	}
	select {
	case c := <-ev.ch:
		t.Fatalf("unexpected event after close: %+v", c)
	default:
	}
}

func TestFsWatchStoppedPollDoesNotMutateOrEmit(t *testing.T) {
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.Mkdir(watched, 0o700); err != nil {
		t.Fatal(err)
	}
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	w.Start(ctx1, func(changedEvent) {})
	d := fsWatchDir{Path: watched, Cwd: dir}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{d}})

	w.mu.Lock()
	stop1 := w.stop
	entered, release := make(chan struct{}), make(chan struct{})
	w.beforePollCommit = func() {
		close(entered)
		<-release
	}
	w.mu.Unlock()

	// Modify watched while run1 is alive, then start run1's poll so it passes the entry guard and scans
	// the changed directory before pausing right before the locked commit check.
	if err := os.WriteFile(filepath.Join(watched, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.poll(ctx1, stop1, time.Hour, time.Hour)
	}()
	<-entered

	// Clear the test gate under mu, then close run1 and start run2 watching the same directory with a fresh baseline.
	w.mu.Lock()
	w.beforePollCommit = nil
	w.mu.Unlock()
	w.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ev2 := newEvents()
	w.Start(ctx2, ev2.emit)
	defer w.Close()
	if err := os.WriteFile(filepath.Join(watched, "b.txt"), []byte("bb"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{d}})

	w.mu.Lock()
	sig2 := w.dirs[d].sig
	w.mu.Unlock()

	// Resume run1's in-flight poll into the post-scan commit guard.
	close(release)
	<-done

	w.mu.Lock()
	gotSig := w.dirs[d].sig
	w.mu.Unlock()
	if gotSig != sig2 {
		t.Fatalf("stopped poll mutated newer run baseline: got %q, want %q", gotSig, sig2)
	}
	select {
	case <-ev2.ch:
		t.Fatal("stopped poll emitted an event on the newer connection")
	default:
	}
}

func TestFsWatchInFlightPollDoesNotClobberReaddedBaseline(t *testing.T) {
	dir := t.TempDir()
	keepDir := filepath.Join(dir, "keep")
	targetDir := filepath.Join(dir, "target")
	for _, p := range []string{keepDir, targetDir} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ev := newEvents()
	w.Start(ctx, ev.emit)
	defer w.Close()

	keep := fsWatchDir{Path: keepDir, Cwd: dir}
	target := fsWatchDir{Path: targetDir, Cwd: dir}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{keep, target}})

	w.mu.Lock()
	stop := w.stop
	entered, release := make(chan struct{}), make(chan struct{})
	w.beforePollCommit = func() {
		close(entered)
		<-release
	}
	w.mu.Unlock()

	// Run poll on the same active run; it scans target before target is removed and re-added.
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.poll(ctx, stop, time.Hour, time.Hour)
	}()
	<-entered

	w.mu.Lock()
	w.beforePollCommit = nil
	w.mu.Unlock()

	// Keep the same run alive with keepDir while removing targetDir, modifying it, and re-adding it with a fresh baseline.
	w.Set(fsWatchParams{Dirs: []fsWatchDir{keep}})
	if err := os.WriteFile(filepath.Join(targetDir, "new.txt"), []byte("fresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{keep, target}})

	w.mu.Lock()
	freshSig := w.dirs[target].sig
	w.mu.Unlock()

	close(release)
	<-done

	w.mu.Lock()
	gotSig := w.dirs[target].sig
	w.mu.Unlock()
	if gotSig != freshSig {
		t.Fatalf("in-flight poll rolled back re-added baseline: got %q, want %q", gotSig, freshSig)
	}
	select {
	case <-ev.ch:
		t.Fatal("in-flight poll emitted a stale change for a re-added directory")
	default:
	}
}

func TestFsWatchStaleSetAcrossReconnectIgnored(t *testing.T) {
	dir := t.TempDir()
	oldDir, freshDir := filepath.Join(dir, "old"), filepath.Join(dir, "fresh")
	for _, p := range []string{oldDir, freshDir} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w := newWatchWatcher(t, dir)
	w.every, w.gitEvery = time.Hour, time.Hour

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	w.Start(ctx1, func(changedEvent) {})

	entered, release := make(chan struct{}), make(chan struct{})
	w.mu.Lock()
	w.beforeSet = func() {
		select {
		case <-entered:
		default:
			close(entered)
			<-release
		}
	}
	w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: oldDir, Cwd: dir}}, Generation: 5})
	}()
	<-entered

	w.Close()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	w.Start(ctx2, func(changedEvent) {})
	defer w.Close()
	w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: freshDir, Cwd: dir}}, Generation: 1})

	close(release)
	<-done

	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dirs) != 1 || w.generation != 1 {
		t.Fatalf("stale reconnect set corrupted watcher: dirs=%v gen=%d", w.dirs, w.generation)
	}
	for d := range w.dirs {
		if d.Path != freshDir {
			t.Fatalf("watched dir = %q, want %q", d.Path, freshDir)
		}
	}
}
