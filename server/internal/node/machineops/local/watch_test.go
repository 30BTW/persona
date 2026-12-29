package local

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// events collects what a watcher emits.
type events struct {
	mu  sync.Mutex
	got []changedEvent
	ch  chan struct{}
}

func newEvents() *events { return &events{ch: make(chan struct{}, 64)} }

func (e *events) emit(c changedEvent) {
	e.mu.Lock()
	e.got = append(e.got, c)
	e.mu.Unlock()
	e.ch <- struct{}{}
}

func (e *events) next(t *testing.T) changedEvent {
	t.Helper()
	select {
	case <-e.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no fs.changed within 5s")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.got[len(e.got)-1]
}

func (e *events) none(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case <-e.ch:
		t.Fatalf("unexpected fs.changed: %+v", e.got[len(e.got)-1])
	case <-time.After(wait):
	}
}

func fastWatch(w *Watcher) {
	w.every, w.gitEvery = 20*time.Millisecond, 40*time.Millisecond
}

func waitExit(t *testing.T, w *Watcher) {
	t.Helper()
	w.mu.Lock()
	exited := w.exited
	w.mu.Unlock()
	if exited == nil {
		t.Fatal("no run to wait for")
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the run's goroutine did not return")
	}
}

// writeWhole writes data to path whole: written beside it (in dir, which nobody watches), then renamed into place. A plain
// os.WriteFile creates the file empty and then writes it, and a poll between the two sees two real changes.
func writeWhole(t *testing.T, dir, path string, data []byte) {
	t.Helper()
	tmp := filepath.Join(dir, ".put-"+filepath.Base(path))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func TestFsWatchReportsChangesInWatchedFoldersOnly(t *testing.T) {
	dir := t.TempDir()
	watched, other := filepath.Join(dir, "watched"), filepath.Join(dir, "other")
	for _, d := range []string{watched, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w := newWatchWatcher(t, dir)
	ev := newEvents()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fastWatch(w)
	w.Start(ctx, ev.emit)
	defer w.Close()

	w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: watched, Cwd: dir}}})
	ev.none(t, 150*time.Millisecond) // the baseline is not a change

	if err := os.WriteFile(filepath.Join(other, "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev.none(t, 150*time.Millisecond) // a folder nobody has open is not looked at

	writeWhole(t, dir, filepath.Join(watched, "a.txt"), []byte("a"))
	if c := ev.next(t); len(c.Dirs) != 1 || c.Dirs[0] != watched || len(c.Git) != 0 {
		t.Fatalf("created file: %+v", c)
	}
	ev.none(t, 150*time.Millisecond) // reported once, not on every poll

	// A rewrite that changes the size shows in the listing, so it is a change too.
	writeWhole(t, dir, filepath.Join(watched, "a.txt"), []byte("longer"))
	if c := ev.next(t); len(c.Dirs) != 1 {
		t.Fatalf("rewritten file: %+v", c)
	}
	ev.none(t, 150*time.Millisecond)

	// Gone in one step (RemoveAll empties it first: a poll in between sees two real changes), then removed.
	if err := os.Rename(watched, filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if c := ev.next(t); len(c.Dirs) != 1 {
		t.Fatalf("removed folder: %+v", c)
	}
	ev.none(t, 150*time.Millisecond) // staying away is not a change
}

// A folder that stays in the set keeps its signature across set calls, so re-sending the same set is silent.
func TestFsWatchSetKeepsWhatStays(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	ev := newEvents()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fastWatch(w)
	w.Start(ctx, ev.emit)
	defer w.Close()

	d := fsWatchDir{Path: dir, Cwd: dir}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{d}})
	w.Set(fsWatchParams{Dirs: []fsWatchDir{d}})
	ev.none(t, 150*time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ev.next(t)
}

// The lifecycle: an empty set ends the goroutine, a new set starts one, the connection ending ends it, and the
// watcher never runs without a set.
func TestFsWatchLifecycleLeavesNothingRunning(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	fastWatch(w)
	w.Start(ctx, newEvents().emit)
	d := fsWatchParams{Dirs: []fsWatchDir{{Path: dir, Cwd: dir}}}

	w.Set(d)
	waitRunning(t, w, true)
	first := w.exited
	w.Set(fsWatchParams{}) // the last panel closed
	waitExit(t, w)
	waitRunning(t, w, false)

	w.Set(d) // opened again: a fresh run
	waitRunning(t, w, true)
	if w.exited == first {
		t.Fatal("a second run reused the finished one")
	}
	cancel() // the hub connection ends with the panel still open
	waitExit(t, w)
	waitRunning(t, w, false)

	w.Set(d) // a set after the connection ended starts nothing
	waitRunning(t, w, false)
	w.Close()

	// Only the run itself is allowed to come and go: nothing is left over once they are all over.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // sleep-ok: bounded goroutine-exit poll under a 2s deadline
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Fatalf("goroutines: %d before, %d after", before, got)
	}
}

func waitRunning(t *testing.T, w *Watcher, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		got := w.running
		w.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond) // sleep-ok: bounded watcher state poll under a 2s deadline
	}
	t.Fatalf("running never became %v", want)
}

// Limits: a browser sending more than the cap is cut to it, not refused.
func TestFsWatchCapsTheSet(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fastWatch(w)
	w.Start(ctx, newEvents().emit)
	defer w.Close()
	var p fsWatchParams
	for i := 0; i < maxFsWatchDirs+10; i++ {
		p.Dirs = append(p.Dirs, fsWatchDir{Path: filepath.Join(dir, string(rune('a'+i%26)), string(rune('a'+i/26))), Cwd: dir})
	}
	for i := 0; i < maxFsWatchGit+5; i++ {
		p.Git = append(p.Git, filepath.Join(dir, string(rune('a'+i))))
	}
	w.Set(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dirs) != maxFsWatchDirs || len(w.git) != maxFsWatchGit {
		t.Fatalf("watching %d folders and %d git dirs", len(w.dirs), len(w.git))
	}
}

// A folder over the cap is watched as the tree shows it (the first maxDirEntries in treeOrder), not as os.ReadDir lists
// it: an edit or rename of a shown entry that sorts past the cap in byte order is a change, and an edit of an entry the
// tree leaves out is not.
// A folder outside what the path guard allows is never read by the poll: its signature is the error's.
func hasGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A name git would read as pathspec magic (":!x", ":(glob)y") used to stop check-ignore with a fatal error at that
// name; it sorts before letters, so a.log and every other name after it lost its Ignored mark.
func TestFsWatchGenerationRejectsLateOlderSet(t *testing.T) {
	dir := t.TempDir()
	w := newWatchWatcher(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, func(changedEvent) {})
	defer w.Close()
	old, fresh := filepath.Join(dir, "old"), filepath.Join(dir, "new")

	entered, release := make(chan struct{}), make(chan struct{})
	w.beforeSet = func() {
		select {
		case <-entered:
			// The newer set has no reason to wait for the older one.
		default:
			close(entered)
			<-release
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: old, Cwd: dir}}, Generation: 1})
	}()
	<-entered
	w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: fresh, Cwd: dir}}, Generation: 2})
	close(release)
	<-done
	current := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.dirs) != 1 {
			return fmt.Sprintf("%v", w.dirs)
		}
		for d := range w.dirs {
			return d.Path
		}
		return ""
	}
	if got := current(); got != fresh {
		t.Fatalf("a late generation-1 set replaced generation 2: %q", got)
	}
	w.Set(fsWatchParams{Dirs: []fsWatchDir{{Path: old, Cwd: dir}}, Generation: 1})
	if got := current(); got != fresh {
		t.Fatalf("an older generation accepted later: %q", got)
	}
}

// scriptedGitHost models the git signature sequence a repeated edit produces:
// the status text stays the same while the file's size/time move.
type scriptedGitHost struct {
	mu  sync.Mutex
	sig string
}

func (h *scriptedGitHost) GitSignature(context.Context, string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sig
}

func (h *scriptedGitHost) set(sig string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sig = sig
}

// TestFsWatchGitStatusChanges restores the second half of the parent test: a second edit whose git status text is
// unchanged but whose size/time moved changes the signature, so the watcher notifies again; an unchanged signature is
// emitted at most once. The root test TestFsWatchGitSignatureMovesWithFileStat pins the real git composition.
func TestFsWatchGitStatusChanges(t *testing.T) {
	dir := t.TempDir()
	host := &scriptedGitHost{sig: "status M a.txt;stat1"}
	w := NewWatcher(host, nil)
	ev := newEvents()
	fastWatch(w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, ev.emit)
	defer w.Close()

	w.Set(fsWatchParams{Git: []string{dir}})
	ev.none(t, 150*time.Millisecond) // the baseline is not a change

	host.set("status M a.txt;stat2")
	if c := ev.next(t); len(c.Git) != 1 || c.Git[0] != dir || len(c.Dirs) != 0 {
		t.Fatalf("first modified: %+v", c)
	}

	// Editing an already-modified file leaves the status text alone; its time and size still move.
	host.set("status M a.txt;stat3")
	if c := ev.next(t); len(c.Git) != 1 || c.Git[0] != dir || len(c.Dirs) != 0 {
		t.Fatalf("modified again: %+v", c)
	}

	ev.none(t, 250*time.Millisecond)
}

// The fs.changed event uses omitempty on both lists: a directory-only change must not carry "git": null and vice versa.
func TestChangedEventJSONOmitsEmptyFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   changedEvent
		want string
	}{
		{"dirs only", changedEvent{Dirs: []string{"/d"}}, `{"dirs":["/d"]}`},
		{"git only", changedEvent{Git: []string{"/g"}}, `{"git":["/g"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.ev)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(b); got != tc.want {
				t.Fatalf("json = %s, want %s", got, tc.want)
			}
		})
	}
}
