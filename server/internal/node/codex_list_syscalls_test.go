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

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTraexPathInSharesListPassAndSkipsMissingHomeSubdirs(t *testing.T) {
	n := remoteTestNode(t)
	traexHome := n.traexHome()
	if _, err := os.Stat(traexHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing traexHome %q, got err=%v", traexHome, err)
	}

	pass := newCodexListPass()
	calls := map[string]int{}
	pass.statPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Stat(path)
	}

	ids := []string{
		"11111111-1111-4111-8111-000000000001",
		"11111111-1111-4111-8111-000000000002",
		"11111111-1111-4111-8111-000000000003",
	}
	for _, id := range ids {
		if got := n.traexPathIn(id, pass); got != "" {
			t.Fatalf("traexPathIn(%q) = %q, want empty", id, got)
		}
	}
	if calls[traexHome] != 1 {
		t.Fatalf("missing traexHome stat count = %d, want 1", calls[traexHome])
	}
	for p, count := range calls {
		if p != traexHome && pathWithin(p, traexHome) {
			t.Fatalf("missing traexHome still stat'ed child %q (%d times), want 0", p, count)
		}
	}

	// Once traexHome exists with a rollout, a new pass resolves it identically to traexPath.
	day := time.Now()
	dir := filepath.Join(traexHome, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+ids[0]+".jsonl")
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + ids[0] + `","cwd":"/work/app","originator":"codex-tui","source":"cli"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := newCodexListPass()
	if got, want := n.traexPathIn(ids[0], fresh), n.traexPath(ids[0]); got != rollout || got != want {
		t.Fatalf("traexPathIn = %q, traexPath = %q, want %q", got, want, rollout)
	}
}

func TestAssistantSessionRouteMemoizedPerPass(t *testing.T) {
	n := remoteTestNode(t)
	parentID := "22222222-2222-4222-8222-000000000001"
	pass := newCodexListPass()
	statCalls := 0
	pass.statPath = func(path string) (os.FileInfo, error) {
		statCalls++
		return os.Stat(path)
	}

	if n.isAssistantSessionIn(parentID, pass) {
		t.Fatal("unknown parent unexpectedly treated as assistant")
	}
	afterFirst := statCalls
	if afterFirst == 0 {
		t.Fatal("expected first assistantSessionRoute lookup to touch filesystem")
	}
	for range 5 {
		if n.isAssistantSessionIn(parentID, pass) {
			t.Fatal("memoized parent lookup changed result")
		}
	}
	if statCalls != afterFirst {
		t.Fatalf("repeated isAssistantSessionIn made %d extra stats, want 0", statCalls-afterFirst)
	}

	// State changes are observed by a fresh pass (nothing leaks across passes).
	n.state.put(parentID, sessionState{RuntimeAssistant: true})
	if n.isAssistantSessionIn(parentID, pass) {
		t.Fatal("same pass should return its memoized answer")
	}
	if !n.isAssistantSessionIn(parentID, newCodexListPass()) {
		t.Fatal("new pass did not observe updated assistant ownership")
	}
}

func TestCodexSharedRemoteInAndDesktopRunningUsePass(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test for POSIX homes")
	}
	n := remoteTestNode(t)
	realHome := canonicalCodexHome(t.TempDir(), n.home)
	alias := filepath.Join(t.TempDir(), "codex-alias")
	if err := os.Symlink(realHome, alias); err != nil {
		t.Fatal(err)
	}
	remote := &codexRemote{
		spec:  proto.CodexServer{ID: "r1", Home: realHome, Endpoint: codexControlEndpoint(realHome)},
		ready: true,
		wire:  &codexConn{},
	}
	n.codices.mu.Lock()
	n.codices.remotes[remote.spec.ID] = remote
	n.codices.desktopHomes = map[string]bool{realHome: true}
	n.codices.mu.Unlock()

	pass := newCodexListPass()
	evalCalls := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		evalCalls[path]++
		return filepath.EvalSymlinks(path)
	}
	for range 5 {
		if got := n.codexSharedRemoteIn(alias, pass); got != remote {
			t.Fatalf("codexSharedRemoteIn = %v, want %v", got, remote)
		}
	}
	if evalCalls[alias] != 1 {
		t.Fatalf("codexSharedRemoteIn resolved %q %d times in one pass, want 1", alias, evalCalls[alias])
	}
	if got := n.codexSharedRemote(alias); got != remote {
		t.Fatalf("codexSharedRemote = %v, want %v", got, remote)
	}

	// desktopRunning also resolves alias through pass rather than bypassing it.
	noFakeCodexBus(t)
	pass.desktop[alias] = false
	pass.desktopQueue[alias] = ""
	for range 3 {
		if !pass.desktopRunning(n, alias) {
			t.Fatal("desktopRunning did not recognize aliased desktop home")
		}
	}
	if evalCalls[alias] != 1 {
		t.Fatalf("desktopRunning added extra evalPath calls for %q: got %d, want 1", alias, evalCalls[alias])
	}
}

func TestCodexQueueCanOpenInUsesPass(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codexQueueCanOpen is darwin-only")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cli := "/Applications/Codex.app/Contents/Resources/codex"
	defaultHome := filepath.Join(userHome, ".codex")
	otherHome := t.TempDir()

	pass := newCodexListPass()
	evalCalls := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		evalCalls[path]++
		return filepath.EvalSymlinks(path)
	}
	for range 5 {
		if got, want := codexQueueCanOpenIn(cli, defaultHome, pass), codexQueueCanOpen(cli, defaultHome); got != want {
			t.Fatalf("codexQueueCanOpenIn(default) = %t, want %t", got, want)
		}
		if got, want := codexQueueCanOpenIn(cli, otherHome, pass), codexQueueCanOpen(cli, otherHome); got != want {
			t.Fatalf("codexQueueCanOpenIn(other) = %t, want %t", got, want)
		}
	}
	for path, count := range evalCalls {
		if count > 1 {
			t.Fatalf("codexQueueCanOpenIn called evalPath(%q) %d times in one pass, want <= 1", path, count)
		}
	}
}

func TestToolLoopOfInUsesPass(t *testing.T) {
	n := remoteTestNode(t)
	const id = "33333333-3333-4333-8333-000000000001"
	dir := filepath.Join(n.home, ".claude", "projects", "-work-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.setPath(id, path)

	pass := newCodexListPass()
	statCalls := map[string]int{}
	pass.statPath = func(p string) (os.FileInfo, error) {
		statCalls[p]++
		return os.Stat(p)
	}
	for range 3 {
		if got := n.toolLoopOfIn(id, pass); got != nil {
			t.Fatalf("unexpected tool loop candidate: %+v", got)
		}
	}
	if statCalls[path] != 1 {
		t.Fatalf("toolLoopOfIn stat'ed %q %d times in one pass, want 1", path, statCalls[path])
	}
}

func TestCodexSourceArchivedSkipsEvalSymlinks(t *testing.T) {
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	dayA := filepath.Join(home, "sessions", "2026", "09", "01")
	dayB := filepath.Join(home, "sessions", "2026", "09", "02")
	archivedDir := filepath.Join(home, "archived_sessions")
	for _, d := range []string{dayA, dayB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Case 1: archived_sessions does not exist yet — active day dirs still need zero EvalSymlinks.
	pass := newCodexListPass()
	evalCalls := 0
	pass.evalPath = func(path string) (string, error) {
		evalCalls++
		return filepath.EvalSymlinks(path)
	}
	for _, d := range []string{dayA, dayB} {
		src := codexSource{home: home, thread: remoteRaw, path: filepath.Join(d, "rollout.jsonl")}
		if n.codexSourceArchived(remoteRaw, src, pass) {
			t.Fatalf("active rollout in %q falsely marked archived", d)
		}
	}
	if evalCalls != 0 {
		t.Fatalf("missing archived_sessions triggered %d evalPath calls, want 0", evalCalls)
	}

	// Case 2: archived_sessions exists, plus symlinked home alias and symlinked day dir pointing to archived_sessions.
	if err := os.MkdirAll(archivedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pass = newCodexListPass()
	evalCalls = 0
	pass.evalPath = func(path string) (string, error) {
		evalCalls++
		return filepath.EvalSymlinks(path)
	}
	for _, d := range []string{dayA, dayB} {
		src := codexSource{home: home, thread: remoteRaw, path: filepath.Join(d, "rollout.jsonl")}
		if n.codexSourceArchived(remoteRaw, src, pass) {
			t.Fatalf("active rollout in %q falsely marked archived", d)
		}
	}
	directArchived := codexSource{home: home, thread: remoteRaw, path: filepath.Join(archivedDir, "rollout.jsonl")}
	if !n.codexSourceArchived(remoteRaw, directArchived, pass) {
		t.Fatal("direct archived_sessions rollout was not recognized as archived")
	}
	if runtime.GOOS != "windows" {
		alias := filepath.Join(t.TempDir(), "codex-alias")
		if err := os.Symlink(home, alias); err != nil {
			t.Fatal(err)
		}
		aliasArchived := codexSource{home: home, thread: remoteRaw, path: filepath.Join(alias, "archived_sessions", "rollout.jsonl")}
		if !n.codexSourceArchived(remoteRaw, aliasArchived, pass) {
			t.Fatal("symlinked alias archived_sessions rollout was not recognized as archived")
		}
		linkedDay := filepath.Join(home, "sessions", "2026", "09", "03")
		if err := os.Symlink(archivedDir, linkedDay); err != nil {
			t.Fatal(err)
		}
		linkedArchived := codexSource{home: home, thread: remoteRaw, path: filepath.Join(linkedDay, "rollout.jsonl")}
		if !n.codexSourceArchived(remoteRaw, linkedArchived, pass) {
			t.Fatal("day dir symlinked to archived_sessions was not recognized as archived")
		}
	}
	if evalCalls != 0 {
		t.Fatalf("codexSourceArchived made %d evalPath calls across existing dirs/symlinks, want 0", evalCalls)
	}
}

func TestPollArchiveStatHitExpiryAndInvalidation(t *testing.T) {
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	n := &Node{}
	dir := t.TempDir()
	zstPath := filepath.Join(dir, "rollout-a.jsonl.zst")
	jsonlPath := filepath.Join(dir, "rollout-b.jsonl")
	for _, p := range []string{zstPath, jsonlPath} {
		if err := os.WriteFile(p, []byte("initial-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{zstPath, jsonlPath, dir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(time.Hour)

	// Pass 1 (cold): presence probe populates pollExists with settled regular-file FileInfo; archiveStat reuses p.stats.
	pass, calls := countedPollExistsPass(t, n, at)
	if _, err := resolveCodexRolloutPath(zstPath, pass); err != nil {
		t.Fatalf("resolveCodexRolloutPath: %v", err)
	}
	st1, err := pass.archiveStat(zstPath)
	if err != nil || st1.Size() != int64(len("initial-bytes")) || calls[zstPath] != 1 {
		t.Fatalf("cold archiveStat = (%v, %v) with %d calls, want size %d and 1 call", st1, err, calls[zstPath], len("initial-bytes"))
	}

	// Pass 2 (warm, +1s): 0 file stat/lstat calls for .jsonl.zst; plain .jsonl still stats fresh.
	pass, calls = countedPollExistsPass(t, n, at.Add(time.Second))
	if _, err := resolveCodexRolloutPath(zstPath, pass); err != nil {
		t.Fatal(err)
	}
	st2, err := pass.archiveStat(zstPath)
	if err != nil || st2.Size() != st1.Size() || !st2.ModTime().Equal(st1.ModTime()) || calls[zstPath] != 0 {
		t.Fatalf("warm archiveStat = (%v, %v) with %d calls, want cached FileInfo with 0 calls", st2, err, calls[zstPath])
	}
	if _, err := pass.archiveStat(jsonlPath); err != nil || calls[jsonlPath] != 1 {
		t.Fatalf("archiveStat on plain .jsonl made %d calls, want 1 (never cached)", calls[jsonlPath])
	}

	// Direct non-polling pass always stats .jsonl.zst fresh.
	direct := newCodexListPass()
	directCalls := 0
	direct.statPath = func(p string) (os.FileInfo, error) {
		if p == zstPath {
			directCalls++
		}
		return os.Stat(p)
	}
	if _, err := direct.archiveStat(zstPath); err != nil || directCalls != 1 {
		t.Fatalf("direct pass archiveStat made %d calls, want 1", directCalls)
	}

	// At pollExistsMaxAge (60s), cache expires and re-probes once.
	pass, calls = countedPollExistsPass(t, n, at.Add(pollExistsMaxAge))
	if _, err := pass.archiveStat(zstPath); err != nil || calls[zstPath] != 1 {
		t.Fatalf("expired archiveStat made %d calls, want 1", calls[zstPath])
	}

	// Atomic replacement updates parent dir stamp and immediately exposes new size on the next pass.
	staged := filepath.Join(t.TempDir(), "staged.zst")
	const replacement = "replaced-archive-payload"
	if err := os.WriteFile(staged, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, zstPath); err != nil {
		t.Fatal(err)
	}
	bump := old.Add(time.Minute)
	if err := os.Chtimes(dir, bump, bump); err != nil {
		t.Fatal(err)
	}
	pass, calls = countedPollExistsPass(t, n, at.Add(pollExistsMaxAge+time.Second))
	st3, err := pass.archiveStat(zstPath)
	if err != nil || st3.Size() != int64(len(replacement)) || calls[zstPath] != 1 {
		t.Fatalf("post-replace archiveStat size=%v err=%v calls=%d, want %d with 1 call", st3, err, calls[zstPath], len(replacement))
	}

	// Replacing with a symlink must never cache FileInfo across passes.
	target := filepath.Join(t.TempDir(), "real.zst")
	if err := os.WriteFile(target, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(zstPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, zstPath); err != nil {
		t.Fatal(err)
	}
	bump = bump.Add(time.Minute)
	if err := os.Chtimes(dir, bump, bump); err != nil {
		t.Fatal(err)
	}
	pass, _ = countedPollExistsPass(t, n, at.Add(pollExistsMaxAge+2*time.Second))
	if st, err := pass.archiveStat(zstPath); err != nil || st.Size() != 2 {
		t.Fatalf("symlink archiveStat = (%v, %v), want size 2", st, err)
	}
	if err := os.WriteFile(target, []byte("v1-grown"), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, calls = countedPollExistsPass(t, n, at.Add(pollExistsMaxAge+3*time.Second))
	if st, err := pass.archiveStat(zstPath); err != nil || st.Size() != int64(len("v1-grown")) || calls[zstPath] == 0 {
		t.Fatalf("symlink target growth after cache: st=%v err=%v calls=%d, want fresh stat of size %d", st, err, calls[zstPath], len("v1-grown"))
	}
}

func TestPollArchiveStatUnsettledFileNotCached(t *testing.T) {
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	n := &Node{}
	dir := t.TempDir()
	zstPath := filepath.Join(dir, "rollout-fresh.jsonl.zst")
	if err := os.WriteFile(zstPath, []byte("part1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Parent directory is settled (1h old), but file mtime is within pollExistsSettle of the pass.
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Lstat(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	settledDirTime := fileChangeTime(dirInfo)
	if dirInfo.ModTime().After(settledDirTime) {
		settledDirTime = dirInfo.ModTime()
	}
	// Make pass time > pollExistsSettle past dir, while file mtime is in the future (within settle window).
	passAt := settledDirTime.Add(pollExistsSettle + time.Minute)
	unsettledFileTime := passAt.Add(-pollExistsSettle / 2)
	if err := os.Chtimes(zstPath, unsettledFileTime, unsettledFileTime); err != nil {
		t.Fatal(err)
	}
	_ = fileInfo

	// Keep dir stamp fixed as a settled directory while testing unsettled file behavior.
	oldDir := passAt.Add(-time.Hour)
	if err := os.Chtimes(dir, oldDir, oldDir); err != nil {
		t.Fatal(err)
	}
	settledDir, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}

	makePass := func(at time.Time) (*codexListPass, map[string]int) {
		pass, calls := countedPollExistsPass(t, n, at)
		origStat := pass.statPath
		pass.statPath = func(p string) (os.FileInfo, error) {
			if p == dir {
				calls[p]++
				return settledDir, nil
			}
			return origStat(p)
		}
		return pass, calls
	}

	pass, calls := makePass(passAt)
	if _, err := resolveCodexRolloutPath(zstPath, pass); err != nil {
		t.Fatal(err)
	}
	if calls[zstPath] != 1 {
		t.Fatalf("cold lookup made %d probes, want 1", calls[zstPath])
	}
	// Because the file was unsettled at passAt, entry.info must stay nil; a later pass must re-lstat it
	// even if enough time has elapsed that the old mtime would now look old.
	if err := os.WriteFile(zstPath, []byte("part1-and-part2"), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, calls = makePass(passAt.Add(10 * time.Second))
	st, err := pass.archiveStat(zstPath)
	if err != nil || st.Size() != int64(len("part1-and-part2")) || calls[zstPath] != 1 {
		t.Fatalf("unsettled archive was cached: st=%v err=%v calls=%d, want size %d with 1 probe", st, err, calls[zstPath], len("part1-and-part2"))
	}
}

func TestSessionListPollArchiveStatCompressedRollouts(t *testing.T) {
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
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	const count = 40
	var paths []string
	var heldID, heldPath string
	for i := range count {
		id := fmt.Sprintf("019b0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -2-i%4)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl.zst")
		raw := `{"timestamp":"` + day.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","originator":"codex-tui","source":"cli"}}` + "\n" +
			event("task_started") + "\n" + event("task_complete") + "\n"
		if err := os.WriteFile(p, enc.EncodeAll([]byte(raw), nil), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, day, day); err != nil {
			t.Fatal(err)
		}
		n.registerCanonicalCodex(home, id, p)
		paths = append(paths, p)
		if i == 0 {
			heldID, heldPath = id, p
		}
	}
	n.codices.mu.Lock()
	n.codices.liveRollouts = map[string]string{heldID: codexHolderCLI}
	n.codices.index.mu.Lock()
	n.codices.index.homes = map[string]*codexHomeScan{home: {fresh: at, ok: true}}
	n.codices.index.mu.Unlock()
	n.codices.mu.Unlock()

	wantRows := n.sessionListIn(context.Background(), false, nil)
	wantJSON, err := json.Marshal(wantRows)
	if err != nil {
		t.Fatal(err)
	}

	// Warm pass.
	pass, _ := countedPollExistsPass(t, n, at)
	_ = n.sessionListIn(context.Background(), false, pass)

	// Steady-state pass: offline .jsonl.zst rollouts make 0 per-file stats; live-held rollout still stats fresh.
	pass, calls := countedPollExistsPass(t, n, at.Add(time.Second))
	gotRows := n.sessionListIn(context.Background(), false, pass)
	gotJSON, err := json.Marshal(gotRows)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("compressed rollout session list changed with archiveStat\n got %s\nwant %s", gotJSON, wantJSON)
	}
	for _, p := range paths {
		wantCalls := 0
		if p == heldPath {
			wantCalls = 1
		}
		if calls[p] != wantCalls {
			t.Fatalf("warm poll pass made %d stats on %q (held=%t), want %d", calls[p], p, p == heldPath, wantCalls)
		}
	}
}

func TestCodexWriterLockHeldInUsesDirNamesAndMemoizesPerPass(t *testing.T) {
	if !pollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	lockDir := filepath.Join(home, "thread-writer-locks")

	origProbe := probeCodexWriterLock
	probes := map[string]int{}
	lockedSet := map[string]bool{}
	probeCodexWriterLock = func(src codexSource) bool {
		probes[src.thread]++
		return lockedSet[src.thread]
	}
	t.Cleanup(func() { probeCodexWriterLock = origProbe })

	at := time.Now().Add(time.Hour)
	absentA := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000001"}
	absentB := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000002"}
	presentHeld := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000003"}
	presentFree := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000004"}

	// 1. Missing lockDir: zero OS lock probes, one stat on lockDir.
	pass, stats, reads := countedPollDirNamesPass(t, n, at)
	for _, src := range []codexSource{absentA, absentB} {
		if n.codexWriterLockHeldIn(src, pass) {
			t.Fatalf("missing lockDir reported %s held", src.thread)
		}
	}
	if len(probes) != 0 || stats[lockDir] != 1 || reads[lockDir] != 0 {
		t.Fatalf("missing lockDir probes=%v stats=%d reads=%d, want 0 probes, 1 stat, 0 reads", probes, stats[lockDir], reads[lockDir])
	}

	// 2. Present lockDir with two lock files (one held, one free) and absent threads.
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{presentHeld.thread, presentFree.thread} {
		if err := os.WriteFile(filepath.Join(lockDir, id+".lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	lockedSet[presentHeld.thread] = true

	// Cold pass reads lockDir once, probes present files once even when asked twice, never probes absent files.
	pass, _, reads = countedPollDirNamesPass(t, n, at)
	for range 2 {
		if n.codexWriterLockHeldIn(absentA, pass) || n.codexWriterLockHeldIn(absentB, pass) {
			t.Fatal("absent lock file reported held")
		}
		if !n.codexWriterLockHeldIn(presentHeld, pass) {
			t.Fatal("held lock file reported free")
		}
		if n.codexWriterLockHeldIn(presentFree, pass) {
			t.Fatal("free lock file reported held")
		}
	}
	if reads[lockDir] != 1 || probes[absentA.thread] != 0 || probes[absentB.thread] != 0 ||
		probes[presentHeld.thread] != 1 || probes[presentFree.thread] != 1 {
		t.Fatalf("cold pass reads=%d probes=%v, want 1 read and 1 probe each for present files only", reads[lockDir], probes)
	}

	// 3. Warm pass: 0 directory reads, still probes existing lock file and observes lock state flip without dir change.
	lockedSet[presentFree.thread] = true
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(time.Second))
	if !n.codexWriterLockHeldIn(presentFree, pass) {
		t.Fatal("warm pass missed newly acquired lock on existing .lock file")
	}
	if n.codexWriterLockHeldIn(absentA, pass) {
		t.Fatal("absent thread falsely held on warm pass")
	}
	if reads[lockDir] != 0 || probes[absentA.thread] != 0 || probes[presentFree.thread] != 2 {
		t.Fatalf("warm pass reads=%d probes=%v, want 0 reads, 0 absent probes, 2 presentFree probes", reads[lockDir], probes)
	}

	// 4. Creating a brand-new .lock file updates lockDir and is observed immediately on the next pass.
	if err := os.WriteFile(filepath.Join(lockDir, absentA.thread+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bump := old.Add(time.Minute)
	if err := os.Chtimes(lockDir, bump, bump); err != nil {
		t.Fatal(err)
	}
	lockedSet[absentA.thread] = true
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(2*time.Second))
	if !n.codexWriterLockHeldIn(absentA, pass) || reads[lockDir] != 1 || probes[absentA.thread] != 1 {
		t.Fatalf("newly created lock file: held probe=%d reads=%d, want 1 each", probes[absentA.thread], reads[lockDir])
	}

	// 5. Nil pass always probes directly.
	if !n.codexWriterLockHeldIn(absentA, nil) || probes[absentA.thread] != 2 {
		t.Fatalf("nil pass did not probe directly: probes=%d", probes[absentA.thread])
	}

	// 6. Permission/read error on lockDir falls back to direct probe (fail-safe).
	pass, _, _ = countedPollDirNamesPass(t, n, at.Add(3*time.Second))
	pass.statPath = func(p string) (os.FileInfo, error) {
		if p == lockDir {
			return nil, os.ErrPermission
		}
		return os.Stat(p)
	}
	lockedSet[absentB.thread] = true
	if !n.codexWriterLockHeldIn(absentB, pass) || probes[absentB.thread] != 1 {
		t.Fatalf("lockDir stat error did not fall back to direct probe: probes=%d", probes[absentB.thread])
	}

	// 7. Test hook n.takeovers.lockHeld takes precedence over pass.
	hookCalled := 0
	n.takeovers.lockHeld = func(src codexSource) bool {
		hookCalled++
		return src.thread == absentB.thread
	}
	t.Cleanup(func() { n.takeovers.lockHeld = nil })
	pass, _, _ = countedPollDirNamesPass(t, n, at.Add(4*time.Second))
	if !n.codexWriterLockHeldIn(absentB, pass) || hookCalled != 1 {
		t.Fatalf("takeovers.lockHeld hook not respected: hookCalled=%d", hookCalled)
	}
}

func BenchmarkCodexListSteadyStateCompressed(b *testing.B) {
	if !pollExistsOn {
		b.Skip("the poll cache requires directory change times")
	}
	b.Setenv("CODEX_HOME", "")
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	n, base := testNode(b)
	n.hosts = herdrHosts(nil)
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	n.metas = map[string]quickMeta{}
	n.bgScans = map[string]*bgScan{}
	n.dir = filepath.Join(base, ".persona")
	n.configureCodex(proto.CodexConfig{})
	home := canonicalCodexHome(n.codexHome(), n.home)
	cwd := b.TempDir()
	now := time.Now()
	at := now.Add(time.Hour)
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		b.Fatal(err)
	}
	defer enc.Close()

	const count = 200
	const subagents = 20
	missingParent := "019c0000-0000-7000-8000-ffffffffffff"
	for i := range count {
		id := fmt.Sprintf("019c0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -2-i%20)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl.zst")
		source := `"cli"`
		if i < subagents {
			source = `{"subagent":{"thread_spawn":{"parent_thread_id":"` + missingParent + `","depth":1}}}`
		}
		raw := `{"timestamp":"` + day.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","originator":"codex-tui","source":` + source + `}}` + "\n" +
			event("task_started") + "\n" + event("task_complete") + "\n"
		if err := os.WriteFile(p, enc.EncodeAll([]byte(raw), nil), 0o600); err != nil {
			b.Fatal(err)
		}
		if err := os.Chtimes(p, day, day); err != nil {
			b.Fatal(err)
		}
		n.registerCanonicalCodex(home, id, p)
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		b.Fatal(err)
	}
	old := now.Add(-time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		b.Fatal(err)
	}
	n.codices.index.mu.Lock()
	n.codices.index.homes = map[string]*codexHomeScan{home: {fresh: at, ok: true}}
	n.codices.index.mu.Unlock()

	for _, mode := range []struct {
		name string
		poll bool
	}{{"poll_cache", true}, {"direct_pass", false}} {
		b.Run(mode.name, func(b *testing.B) {
			newPass := func(t time.Time) *codexListPass {
				var p *codexListPass
				if mode.poll {
					p = n.newPollListPass()
					p.pollExistsAt = t
				} else {
					p = newCodexListPass()
				}
				p.desktop[home] = false
				p.desktopQueue[home] = ""
				return p
			}
			// Warm caches.
			if rows := n.codexSessionsIn(map[string]bool{}, newPass(at)); len(rows) != count {
				b.Fatalf("listed %d rows, want %d", len(rows), count)
			}
			b.ReportAllocs()
			round := 0
			for b.Loop() {
				p := newPass(at.Add(time.Duration(round%50+1) * time.Second))
				_ = n.codexSessionsIn(map[string]bool{}, p)
				round++
			}
		})
	}
}
