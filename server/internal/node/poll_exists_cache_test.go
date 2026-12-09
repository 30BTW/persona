package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func countedPollExistsPass(t *testing.T, n *Node, at time.Time) (*codexListPass, map[string]int) {
	t.Helper()
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	pass := n.newPollListPass()
	pass.pollExistsAt = at
	calls := map[string]int{}
	pass.statPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Stat(path)
	}
	pass.lstatPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Lstat(path)
	}
	return pass, calls
}

func TestPollListPassWiring(t *testing.T) {
	n := &Node{}
	before := time.Now()
	poll := n.newPollListPass()
	after := time.Now()
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if poll.pollExists != &n.pollExists || poll.lstatPath == nil {
			t.Fatal("poll pass did not attach the node's existence cache and lstat")
		}
		// A zero pass time would make every directory look unsettled, so the cache would never answer.
		if poll.pollExistsAt.Before(before) || poll.pollExistsAt.After(after) {
			t.Fatalf("poll pass time = %v, want between %v and %v", poll.pollExistsAt, before, after)
		}
	} else if poll.pollExists != nil || poll.lstatPath != nil {
		t.Fatal("poll pass enabled caching on a platform without directory change times")
	}
	direct := newCodexListPass()
	if direct.pollExists != nil || direct.lstatPath != nil {
		t.Fatal("ordinary list pass enabled poll existence caching")
	}
}

func TestPollExistsCacheMissingParentIsPassLocal(t *testing.T) {
	n := &Node{}
	dir := filepath.Join(t.TempDir(), "codex-app-history")
	path := filepath.Join(dir, "thread.jsonl")
	at := time.Now().Add(time.Hour)
	pass, calls := countedPollExistsPass(t, n, at)
	if _, err := pass.pathPresence(path); err != os.ErrNotExist || calls[dir] != 1 || calls[path] != 0 {
		t.Fatalf("missing parent lookup returned %v with %d parent stats and %d file probes", err, calls[dir], calls[path])
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pass.pathPresence(path); err != os.ErrNotExist || calls[dir] != 1 || calls[path] != 0 {
		t.Fatal("the same pass did not reuse the missing parent stat")
	}
	next, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, next) || calls[dir] != 1 || calls[path] != 1 {
		t.Fatalf("the next pass missed the new file or made %d parent stats and %d file probes, want one each", calls[dir], calls[path])
	}
}

func TestPollExistsCacheDirectoryChanges(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	zst := path + ".zst"
	staged := filepath.Join(t.TempDir(), "staged")
	now := time.Now()
	mtime := now.Add(-time.Hour)

	check := func(want string) {
		t.Helper()
		// Give each mutation a distinct mtime even on a filesystem with coarse timestamps.
		mtime = mtime.Add(time.Minute)
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			pass, _ := countedPollExistsPass(t, n, now.Add(time.Hour))
			got, err := resolveCodexRolloutPath(path, pass)
			if got != want || (want == "" && !errors.Is(err, os.ErrNotExist)) || (want != "" && err != nil) {
				t.Fatalf("rollout = (%q, %v), want %q", got, err, want)
			}
		}
	}
	check("")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check(path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.WriteFile(staged, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	check(path)
	if err := os.WriteFile(zst, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(zst)
	if err := os.Remove(zst); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestPollExistsCacheDirectoryChangeTime(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctime := fileChangeTime(before)
	if ctime.IsZero() {
		t.Skip("directory change time is unavailable")
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) {
		t.Fatal("could not warm the cache")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) || calls[path] != 0 {
		t.Fatal("the unchanged directory did not yield a cache hit")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the directory change time to advance", func() bool {
		if err := os.Chtimes(dir, before.ModTime(), before.ModTime()); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("directory identity or modification time changed")
		}
		return fileChangeTime(after).After(ctime)
	})
	pass, calls = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(path, pass) || calls[path] != 1 {
		t.Fatalf("changed ctime did not reveal deletion with one file lookup, got %d lookups", calls[path])
	}
}

func TestPollExistsCacheMaxAge(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	present := filepath.Join(dir, "present.jsonl")
	missing := filepath.Join(dir, "missing.jsonl")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	check := func(elapsed time.Duration, wantPresent, wantMissing bool, wantCalls int) {
		t.Helper()
		pass, calls := countedPollExistsPass(t, n, at.Add(elapsed))
		stat := pass.statPath
		pass.statPath = func(path string) (os.FileInfo, error) {
			if path == dir {
				return dirInfo, nil // Model a filesystem whose directory stamp stays fixed when entries change.
			}
			return stat(path)
		}
		if got := transcriptFileExistsIn(present, pass); got != wantPresent || calls[present] != wantCalls {
			t.Errorf("at %v original file presence = %t with %d lookups, want %t with %d", elapsed, got, calls[present], wantPresent, wantCalls)
		}
		if got := transcriptFileExistsIn(missing, pass); got != wantMissing || calls[missing] != wantCalls {
			t.Errorf("at %v new file presence = %t with %d lookups, want %t with %d", elapsed, got, calls[missing], wantMissing, wantCalls)
		}
	}
	check(0, true, false, 1)
	if err := os.Remove(present); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check(59*time.Second, true, false, 0)
	check(60*time.Second, false, true, 1)
	check(61*time.Second, false, true, 0)
}

func TestPollExistsCacheRacyDirectory(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	mtime := time.Now().Add(time.Hour)
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := dirInfo.ModTime().Add(pollExistsSettle / 2)
	lookup := func() bool {
		pass, _ := countedPollExistsPass(t, n, at)
		pass.statPath = func(path string) (os.FileInfo, error) {
			if path == dir {
				return dirInfo, nil // Simulate a filesystem reporting the same stamp for both mutations.
			}
			return os.Stat(path)
		}
		return transcriptFileExistsIn(path, pass)
	}
	if lookup() {
		t.Fatal("found the file before creation")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !lookup() {
		t.Fatal("reused a missing result from a directory that changed within the racy window")
	}
}

func TestPollExistsCacheLookupErrors(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	denied := &os.PathError{Op: "stat", Path: path, Err: os.ErrPermission}
	pass.lstatPath = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	pass.statPath = func(p string) (os.FileInfo, error) {
		if p == path {
			return nil, denied
		}
		return os.Stat(p)
	}
	if got, err := resolveCodexRolloutPath(path, pass); got != "" || err != denied {
		t.Fatalf("lookup after permission error = (%q, %v), want original error", got, err)
	}

	pass, _ = countedPollExistsPass(t, n, at)
	pass.statPath = func(p string) (os.FileInfo, error) {
		if p == dir {
			return nil, os.ErrPermission
		}
		return os.Stat(p)
	}
	if !transcriptFileExistsIn(path, pass) {
		t.Fatal("directory stat error prevented a direct file lookup")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) || calls[path] != 1 {
		t.Fatalf("lookup after the error made %d file calls, want one successful call", calls[path])
	}
}

func TestPollExistsCacheSymlinksAndDirectLookups(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	link := filepath.Join(dir, "linked.jsonl")
	target := filepath.Join(t.TempDir(), "target")
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if transcriptFileExistsIn(link, pass) {
		t.Fatal("dangling link counted as a transcript")
	}
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(link, pass) || !fileExists(link) {
		t.Fatal("target creation remained invisible through the link")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(link, pass) || fileExists(link) || fileExists(dir) {
		t.Fatal("a dangling link or directory counted as a transcript")
	}
	if got, err := resolveCodexRolloutPath(dir, nil); got != dir || err != nil {
		t.Fatalf("direct rollout lookup changed its directory handling: (%q, %v)", got, err)
	}

	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) {
		t.Fatal("could not warm the poll cache")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || !transcriptFileExistsIn(path, pass) {
		t.Fatal("a nil pass must observe deletion independently of the memoized poll")
	}
}

func TestPollExistsCacheSymlinkParent(t *testing.T) {
	n := &Node{}
	first, second := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "dirlink")
	path := filepath.Join(link, "rollout.jsonl")
	if err := os.WriteFile(filepath.Join(first, "rollout.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) {
		t.Fatal("could not warm the cache through the symlink")
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) || calls[path] != 0 {
		t.Fatal("the unchanged symlink target did not yield a cache hit")
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	pass, calls = countedPollExistsPass(t, n, at)
	if transcriptFileExistsIn(path, pass) || calls[path] != 1 {
		t.Fatalf("repointed symlink did not reveal the missing file with one lookup, got %d lookups", calls[path])
	}
}

func TestPollExistsCacheBound(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	path := func(i int) string { return filepath.Join(dir, fmt.Sprintf("%d.jsonl", i)) }
	for i := range pollExistsMax + 1 {
		if transcriptFileExistsIn(path(i), pass) {
			t.Fatal("found a missing file")
		}
	}
	if got := n.pollExists.entries.len(); got != pollExistsMax {
		t.Fatalf("cache has %d entries, want %d", got, pollExistsMax)
	}
	pass, calls := countedPollExistsPass(t, n, at)
	transcriptFileExistsIn(path(pollExistsMax), pass)
	transcriptFileExistsIn(path(0), pass)
	if calls[path(pollExistsMax)] != 0 || calls[path(0)] != 1 {
		t.Fatalf("recent and evicted file lookups made %d and %d calls, want 0 and 1", calls[path(pollExistsMax)], calls[path(0)])
	}
}

func TestPollExistsCacheKeepsMetadataFresh(t *testing.T) {
	n := &Node{}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour)
	pass, _ := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) {
		t.Fatal("could not warm the existence cache")
	}
	const next = "first and second"
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, calls := countedPollExistsPass(t, n, at)
	if !transcriptFileExistsIn(path, pass) || calls[path] != 0 {
		t.Fatalf("existence lookup made %d file calls after a content-only change, want none", calls[path])
	}
	info, err := pass.stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(next)) || calls[path] != 1 {
		t.Fatalf("metadata observed size %d with %d stats, want %d with one stat", info.Size(), calls[path], len(next))
	}
}

func TestSessionListPollExistsCache(t *testing.T) {
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	noFakeCodexBus(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := remoteTestNode(t)
	home := canonicalCodexHome(n.codexHome(), n.home)
	cwd := t.TempDir()
	now := time.Now()
	at := now.Add(time.Hour)
	const count = 300
	sources := make([]codexSource, 0, count)
	paginated := make(map[string]codexAppThread, count)
	historyDir := n.codexAppHistoryDir()
	dirs := map[string]bool{historyDir: true}
	for i := range count {
		id := fmt.Sprintf("019a0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -1-i%3)
		written := day.Add(-time.Hour + time.Duration(i)*time.Second)
		writeRollout(t, n.home, id, cwd, day, written)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		path := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
		n.registerCanonicalCodex(home, id, path)
		sources = append(sources, codexSource{home: home, thread: id, path: path})
		paginated[id] = codexAppThread{ID: id, RolloutPath: path, Paginated: true}
		dirs[dir] = true
	}
	// Keep the fixture on the per-row list path. Each paginated App history projection is absent on disk.
	n.codices.index.mu.Lock()
	n.codices.index.homes = map[string]*codexHomeScan{home: {fresh: at, ok: true}}
	n.codices.index.mu.Unlock()
	list := func(pass *codexListPass) []proto.Session {
		pass.paginated[home] = paginated
		return n.sessionListIn(context.Background(), false, pass)
	}

	t.Run("missing_history_directory", func(t *testing.T) {
		if _, err := os.Stat(historyDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("history directory stat returned %v, want a missing directory", err)
		}
		pass, calls := countedPollExistsPass(t, n, at)
		if rows := list(pass); len(rows) != count {
			t.Fatalf("listed %d rows, want %d", len(rows), count)
		}
		if calls[historyDir] != 1 {
			t.Fatalf("missing history directory had %d stats, want one", calls[historyDir])
		}
		for _, src := range sources {
			if got := calls[n.codexAppHistoryFile(src)]; got != 0 {
				t.Fatalf("thread %s made %d history file probes under a missing directory, want zero", src.thread, got)
			}
		}
	})

	if err := os.MkdirAll(historyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var baseline string
	for round := range 4 {
		pass, calls := countedPollExistsPass(t, n, at)
		if round == 0 {
			pass.pollExists = nil
		}
		rows := list(pass)
		if len(rows) != count {
			t.Fatalf("round %d listed %d rows, want %d", round, len(rows), count)
		}
		byThread := rowsByThread(rows)
		wantHistory := 1
		if round >= 2 {
			wantHistory = 0
		}
		for _, src := range sources {
			if row := byThread[src.thread]; row.Status != proto.StatusOffline || row.Rev == 0 {
				t.Fatalf("round %d: thread %s has status %q and revision %d", round, src.thread, row.Status, row.Rev)
			}
			if rollout, history := calls[src.path], calls[n.codexAppHistoryFile(src)]; rollout != 1 || history != wantHistory {
				t.Fatalf("round %d: rollout and App-history stats = %d and %d per thread, want 1 and %d", round, rollout, history, wantHistory)
			}
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			baseline = string(raw)
		} else if string(raw) != baseline {
			t.Fatalf("round %d: session list changed with existence caching enabled", round)
		}
	}

	// Count existence probes in isolation. The whole list still needs the rollout's size and timestamp.
	for _, warm := range []bool{false, true} {
		pass, calls := countedPollExistsPass(t, n, at)
		wantFiles := 0
		if !warm {
			pass.pollExists = nil
			wantFiles = 1
		}
		pass.paginated[home] = paginated
		for _, src := range sources {
			if got, err := resolveCodexRolloutPath(src.path, pass); got != src.path || err != nil {
				t.Fatalf("rollout = (%q, %v), want %q", got, err, src.path)
			}
			if got := n.codexAppHistoryPath(src, pass); got != "" {
				t.Fatalf("found an unprojected App history: %q", got)
			}
			if rollout, history := calls[src.path], calls[n.codexAppHistoryFile(src)]; rollout != wantFiles || history != wantFiles {
				t.Fatalf("warm=%t: rollout and App-history probes = %d and %d per thread, want %d each", warm, rollout, history, wantFiles)
			}
		}
		if warm {
			for dir := range dirs {
				if calls[dir] != 1 {
					t.Fatalf("warm parent %q had %d stats, want one", dir, calls[dir])
				}
			}
		}
	}

	t.Run("rollout_growth", func(t *testing.T) {
		src := sources[0]
		pass, _ := countedPollExistsPass(t, n, at)
		before := rowsByThread(list(pass))[src.thread].Rev
		if before == 0 {
			t.Fatal("the original rollout revision is missing")
		}
		line := event("task_complete") + "\n"
		appendFile(t, src.path, line)

		pass, calls := countedPollExistsPass(t, n, at.Add(time.Second))
		if got, err := resolveCodexRolloutPath(src.path, pass); got != src.path || err != nil || calls[src.path] != 0 {
			t.Fatalf("appended rollout lookup = (%q, %v) with %d file probes, want a cache hit", got, err, calls[src.path])
		}
		after := rowsByThread(list(pass))[src.thread].Rev
		if want := before + int64(len(line)); after != want || calls[src.path] != 1 {
			t.Fatalf("appended rollout revision = %d with %d file stats, want %d with one stat", after, calls[src.path], want)
		}
	})

	t.Run("offline_claude_deletion", func(t *testing.T) {
		const id = "11111111-0000-4000-8000-000000000001"
		dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
		path := filepath.Join(dir, id+".jsonl")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeClaudeTranscript(t, dir, id, "check the list", nil, time.Hour)
		mtime := now.Add(-time.Hour)
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		row := func(pass *codexListPass) (proto.Session, bool) {
			for _, s := range list(pass) {
				if s.SessionID == id {
					return s, true
				}
			}
			return proto.Session{}, false
		}
		forgetOfflineScan()
		pass, _ := countedPollExistsPass(t, n, at)
		if s, ok := row(pass); !ok || s.Agent != "claude" || s.Status != proto.StatusOffline {
			t.Fatal("the Claude transcript did not produce an offline row")
		}
		pass, calls := countedPollExistsPass(t, n, at)
		if got := n.transcriptPathIn(id, pass); got != path || calls[path] != 0 {
			t.Fatalf("Claude transcript path = %q with %d probes, want a cache hit for %q", got, calls[path], path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		pass, calls = countedPollExistsPass(t, n, at.Add(time.Second))
		if got := n.transcriptPathIn(id, pass); got != "" || calls[path] != 1 {
			t.Fatalf("deleted Claude transcript path = %q with %d probes, want no path after one probe", got, calls[path])
		}

		// The offline inventory has a separate directory scan cache. Refresh it without waiting for its timer.
		forgetOfflineScan()
		if _, ok := row(pass); ok {
			t.Fatal("the deleted Claude transcript still has an offline row")
		}
	})
}
