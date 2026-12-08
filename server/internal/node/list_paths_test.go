package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestListHomeAliasRefreshesAfterExpiry(t *testing.T) {
	root := t.TempDir()
	before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
	for _, dir := range []string{before, after} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	pointLink := func(target string) {
		t.Helper()
		if err := os.Remove(home); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(target, home); err != nil {
			t.Fatal(err)
		}
	}
	pointLink(before)
	var cache listHomeAlias
	now := time.Now()
	calls := 0
	lookup := func(path string) string {
		calls++
		return realHome(path)
	}
	first, err := evalPathLinks(before)
	if err != nil {
		t.Fatal(err)
	}
	second, err := evalPathLinks(after)
	if err != nil {
		t.Fatal(err)
	}
	if got := cache.resolve(home, now, lookup); got != first {
		t.Fatalf("initial home alias = %q, want %q", got, first)
	}
	pointLink(after)
	if got := cache.resolve(home, now.Add(listHomeAliasTTL-time.Nanosecond), lookup); got != first || calls != 1 {
		t.Fatalf("home alias before expiry = %q with %d resolutions, want %q with one", got, calls, first)
	}
	if got := cache.resolve(home, now.Add(listHomeAliasTTL), lookup); got != second || calls != 2 {
		t.Fatalf("home alias at expiry = %q with %d resolutions, want %q with two", got, calls, second)
	}
}

func TestListHomeAliasCachesEmptyResolution(t *testing.T) {
	var cache listHomeAlias
	now := time.Now()
	home := t.TempDir()
	calls := 0
	lookup := func(string) string {
		calls++
		return ""
	}
	cache.resolve(home, now, lookup)
	cache.resolve(home, now.Add(time.Second), lookup)
	if calls != 1 {
		t.Fatalf("resolved an unchanged home %d times before expiry, want one", calls)
	}
}

func TestCodexListPassSkipsPathLookupsWithEmptyBlocklist(t *testing.T) {
	n := &Node{home: t.TempDir(), codices: newCodexRegistry()}
	pass := newCodexListPass()
	calls := 0
	pass.evalPath = func(path string) (string, error) {
		calls++
		return filepath.EvalSymlinks(path)
	}
	for range 3 {
		for _, home := range []string{n.codexHome(), filepath.Join(n.home, "other")} {
			if n.codexDirBlockedIn(home, pass) {
				t.Fatalf("empty blocklist denied %q", home)
			}
		}
	}
	if calls != 0 {
		t.Fatalf("empty blocklist made %d path lookups, want 0", calls)
	}
}

func TestCodexListPassRefreshesDefaultHomeBetweenRounds(t *testing.T) {
	n := &Node{home: t.TempDir(), codices: newCodexRegistry()}
	before, after, legacy := t.TempDir(), t.TempDir(), t.TempDir()
	n.codices.config.LegacyHome = canonicalCodexHome(legacy, n.home)
	n.codices.blockedDirs = []string{before, after, legacy}
	defaultHome := n.codexHome()
	pointLink := func(target string) {
		t.Helper()
		if err := os.Remove(defaultHome); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(target, defaultHome); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	for _, target := range []string{before, after} {
		pointLink(target)
		pass := newCodexListPass()
		calls := 0
		pass.evalPath = func(path string) (string, error) {
			if path == defaultHome {
				calls++
			}
			return filepath.EvalSymlinks(path)
		}
		for range 3 {
			for _, dir := range []string{before, after, legacy} {
				want := dir != target && dir != legacy
				if got := n.codexDirBlockedIn(dir, pass); got != want || got != n.codexDirBlocked(dir) {
					t.Fatalf("block decision for %q with default %q = %t, want %t", dir, target, got, want)
				}
			}
		}
		if calls != 1 {
			t.Fatalf("resolved the default home %d times in one round, want one", calls)
		}
	}
}

func TestListPassSharesGuestPathsAcrossSessionChecks(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	roomRoot := t.TempDir()
	const roomID = "11111111-1111-4111-8111-111111111111"
	roomCwd := filepath.Join(roomRoot, roomID)
	nestedCwd := filepath.Join(roomCwd, "nested")
	if err := os.MkdirAll(nestedCwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(n.dir, "guest-meeting")
	if err := os.Symlink(roomRoot, rootLink); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	newPass := func() *codexListPass {
		pass := newCodexListPass()
		pass.evalPath = func(path string) (string, error) {
			calls[path]++
			return filepath.EvalSymlinks(path)
		}
		return pass
	}
	pass := newPass()
	for _, cwd := range []string{roomCwd, nestedCwd, roomCwd} {
		if !n.roomStateIn(sessionState{Cwd: cwd}, pass) {
			t.Fatalf("%q was not recognized as a room", cwd)
		}
		guest, room, _, _, _ := n.guestSessionInfoLookup("", cwd, false, pass)
		if !guest || !room {
			t.Fatalf("guest lookup for %q returned guest=%t, room=%t", cwd, guest, room)
		}
	}
	for _, path := range []string{rootLink, roomCwd, nestedCwd} {
		if calls[path] != 1 {
			t.Errorf("resolved %q %d times in one pass, want one", path, calls[path])
		}
	}
	if err := os.Remove(rootLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), rootLink); err != nil {
		t.Fatal(err)
	}
	if n.roomStateIn(sessionState{Cwd: roomCwd}, newPass()) || calls[rootLink] != 2 {
		t.Fatalf("new pass did not follow the retargeted room root, resolutions: %d", calls[rootLink])
	}
}

func TestListPassRefreshesScopePathsBetweenRounds(t *testing.T) {
	before, after := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(before, link); err != nil {
		t.Fatal(err)
	}
	// A missing leaf uses the existing ancestor with its link followed.
	path := filepath.Join(link, "assistant")
	pass := newCodexListPass()
	calls := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		calls[path]++
		return filepath.EvalSymlinks(path)
	}
	first := sessionScopePath(filepath.Join(before, "assistant"))
	if got := sessionScopePathIn(path, pass); got != first {
		t.Fatalf("scope path = %q, want %q", got, first)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(after, link); err != nil {
		t.Fatal(err)
	}
	if got := sessionScopePathIn(path+string(filepath.Separator), pass); got != first {
		t.Fatalf("scope path in the same pass = %q, want %q", got, first)
	}
	if got := pass.realPath(path); got != first || calls[path] != 1 || calls[link] != 1 {
		t.Fatalf("real path = %q, want %q with one lookup each of the path and its parent, got %d and %d", got, first, calls[path], calls[link])
	}
	second := sessionScopePath(filepath.Join(after, "assistant"))
	if got := sessionScopePathIn(path, newCodexListPass()); got != second {
		t.Fatalf("scope path in a new pass = %q, want %q", got, second)
	}
}

func TestCodexListPassSharesRolloutStatsWithSort(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout.jsonl")
	compressed := path + ".zst"
	older := filepath.Join(root, "older.jsonl")
	for _, file := range []string{compressed, older} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(older, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	newPass := func() *codexListPass {
		pass := newCodexListPass()
		pass.statPath = func(path string) (os.FileInfo, error) {
			calls[path]++
			return os.Stat(path)
		}
		return pass
	}
	pass := newPass()
	for range 2 {
		if got, err := resolveCodexRolloutPath(path, pass); err != nil || got != compressed {
			t.Fatalf("rollout path = %q, %v, want %q", got, err, compressed)
		}
	}
	// Stat must see the caller's spelling, including a separator that may require a directory.
	withSeparator := compressed + string(filepath.Separator)
	_, _ = pass.stat(withSeparator)
	if calls[withSeparator] != 1 {
		t.Fatalf("stat calls for %q = %d, want one", withSeparator, calls[withSeparator])
	}
	if err := os.Remove(compressed); err != nil {
		t.Fatal(err)
	}
	if got := newestFirstIn([]string{older, compressed}, pass)[0]; got != compressed {
		t.Fatalf("newest rollout = %q, want %q from the same pass", got, compressed)
	}
	for _, file := range []string{path, compressed, older} {
		if calls[file] != 1 {
			t.Errorf("stat for %q called %d times in one pass, want one", file, calls[file])
		}
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCodexRolloutPath(path, newPass()); err != nil || got != path || calls[path] != 2 {
		t.Fatalf("rollout in a new pass = %q, %v with %d stats, want %q with two", got, err, calls[path], path)
	}
}

func TestCodexListPassSharesInitialDirectoryStamps(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "archived_sessions")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pass := newCodexListPass()
	calls := 0
	pass.statPath = func(path string) (os.FileInfo, error) {
		if path == dir {
			calls++
		}
		return os.Stat(path)
	}
	first := newMissLookIn(home, pass, false)
	if stamp := dirStampsIn([]string{dir}, pass)[0]; stamp != first.stamp[len(first.stamp)-1] || calls != 1 {
		t.Fatalf("initial stamp = %d with %d stats, want %d with one", stamp, calls, first.stamp[len(first.stamp)-1])
	}
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, at, at); err != nil {
		t.Fatal(err)
	}
	refreshed := newMissLookIn(home, pass, true)
	if stamp := refreshed.stamp[len(refreshed.stamp)-1]; stamp == first.stamp[len(first.stamp)-1] {
		t.Fatalf("renewed look reused the initial stamp %d", stamp)
	}
}
