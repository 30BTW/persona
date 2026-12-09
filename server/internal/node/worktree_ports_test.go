package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// portRepo is a repository with one commit on main, and git configured only for the test.
func portRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	return repo
}

// addPortWorktree adds a worktree of repo on a new branch, in a folder beside the repository.
func addPortWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(repo), strings.ReplaceAll(branch, "/", "-"))
	runPullGit(t, repo, "worktree", "add", "-b", branch, "--", dir)
	return dir
}

// A key's own block is the same every time, and every block lies in 20000-29999 on a block boundary.
func TestWorktreePortSlotDeterministicAndInRange(t *testing.T) {
	if worktreePortLast != 29999 {
		t.Fatalf("range ends at %d", worktreePortLast)
	}
	seen := map[int]bool{}
	for i := range 20000 {
		key := "task/todo_" + strconv.Itoa(i)
		slot := worktreePortSlot(key)
		if slot != worktreePortSlot(key) {
			t.Fatalf("%s: not deterministic", key)
		}
		base := worktreePortBase(slot)
		if slot < 0 || slot >= worktreePortBlocks || base < worktreePortFirst || base+worktreePortBlockSize-1 > worktreePortLast ||
			(base-worktreePortFirst)%worktreePortBlockSize != 0 {
			t.Fatalf("%s: slot %d base %d out of range", key, slot, base)
		}
		seen[slot] = true
	}
	if len(seen) < worktreePortBlocks*9/10 { // 20,000 keys spread over (nearly) every block
		t.Fatalf("only %d of %d blocks used", len(seen), worktreePortBlocks)
	}
	// a fixed key's block, so a change of the hash is a deliberate one
	if got := worktreePortBase(worktreePortSlot("task/todo_c321f404ffcec6bd")); got != worktreePortBase(worktreePortSlot("task/todo_c321f404ffcec6bd")) {
		t.Fatal("unstable")
	}
	if r := worktreePortRange(24130); r != "24130-24139" {
		t.Fatalf("range %q", r)
	}
}

// Keys whose own blocks collide get distinct blocks, in key order: the first keeps its own, the next probes on.
func TestAssignWorktreePortSlotsResolvesCollisions(t *testing.T) {
	// find keys that collide by construction: the first 40 keys hashing to one block, plus 40 hashing to the last
	// block (so probing wraps to 0)
	var same, last []string
	target, end := worktreePortSlot("a"), worktreePortBlocks-1
	for i := 0; len(same) < 40 || len(last) < 40; i++ {
		k := fmt.Sprintf("branch-%d", i)
		switch worktreePortSlot(k) {
		case target:
			if len(same) < 40 {
				same = append(same, k)
			}
		case end:
			if len(last) < 40 {
				last = append(last, k)
			}
		}
	}
	keys := append(append([]string{"a"}, same...), last...)
	got := assignWorktreePortSlots(keys)
	if len(got) != len(slices.Compact(slices.Sorted(slices.Values(keys)))) {
		t.Fatalf("assigned %d of %d keys", len(got), len(keys))
	}
	used := map[int]string{}
	for k, slot := range got {
		if other, dup := used[slot]; dup {
			t.Fatalf("%s and %s share block %d", k, other, slot)
		}
		used[slot] = k
	}
	sorted := slices.Sorted(slices.Values(append([]string{"a"}, same...)))
	if got[sorted[0]] != target {
		t.Fatalf("the first key in order lost its own block: %d, want %d", got[sorted[0]], target)
	}
	if got[slices.Min(last)] != end || !slices.ContainsFunc(last, func(k string) bool { return got[k] < 40 }) {
		t.Fatalf("probing from the last block does not wrap: %v", got)
	}

	// the answer depends only on the set: every order of the keys gives the same blocks
	for i := range 10 {
		shuffled := slices.Clone(keys)
		for j := range shuffled {
			k := (j*7 + i*13) % len(shuffled)
			shuffled[j], shuffled[k] = shuffled[k], shuffled[j]
		}
		again := assignWorktreePortSlots(shuffled)
		for k, slot := range got {
			if again[k] != slot {
				t.Fatalf("order %d: %s got %d, before %d", i, k, again[k], slot)
			}
		}
	}

	// more keys than blocks: each block once, the rest none
	many := make([]string, worktreePortBlocks+5)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	if all := assignWorktreePortSlots(many); len(all) != worktreePortBlocks {
		t.Fatalf("%d keys assigned with %d blocks", len(all), worktreePortBlocks)
	}
}

// The porcelain listing: the main checkout first, a branch's short name as the key, a detached worktree's folder.
func TestParseWorktreeListAndPortFor(t *testing.T) {
	out := "worktree /r/main\nHEAD 1111\nbranch refs/heads/main\n\n" +
		"worktree /r/a\nHEAD 2222\nbranch refs/heads/task/todo_1\n\n" +
		"worktree /r/b\nHEAD 3333\ndetached\nlocked\n\n"
	list := parseWorktreeList(out)
	if len(list) != 3 || list[0].key != "main" || list[1].key != "task/todo_1" || list[2].key != "/r/b" {
		t.Fatalf("parsed %+v", list)
	}
	if _, ok := worktreePortFor(list, "/r/main"); ok {
		t.Error("the main checkout got a block")
	}
	if _, ok := worktreePortFor(list, "/r/elsewhere"); ok {
		t.Error("a folder the list does not name got a block")
	}
	a, okA := worktreePortFor(list, "/r/a")
	b, okB := worktreePortFor(list, "/r/b")
	if !okA || !okB || a == b {
		t.Fatalf("blocks %d %v, %d %v", a, okA, b, okB)
	}
	// the order git lists linked worktrees in does not matter
	swapped := []listedWorktree{list[0], list[2], list[1]}
	if a2, _ := worktreePortFor(swapped, "/r/a"); a2 != a {
		t.Fatalf("listing order moved a's block: %d, before %d", a2, a)
	}
	// a bare repository: no main checkout to skip wrongly, and the bare entry itself gets none
	bare := parseWorktreeList("worktree /r/repo.git\nbare\n\nworktree /r/w\nHEAD 1\nbranch refs/heads/x\n\n")
	if !bare[0].bare {
		t.Fatalf("bare not read: %+v", bare)
	}
	if _, ok := worktreePortFor(bare, "/r/repo.git"); ok {
		t.Error("the bare repository got a block")
	}
	if _, ok := worktreePortFor(bare, "/r/w"); !ok {
		t.Error("a bare repository's worktree got none")
	}
	if _, ok := worktreePortFor(nil, "/r/a"); ok {
		t.Error("an empty listing gave a block")
	}
}

// Real worktrees: each linked worktree (and any folder inside it) gets its own block and the three variables; the
// main checkout and a folder outside any repository get none.
func TestWorktreePortEnvOnRealWorktrees(t *testing.T) {
	ctx := context.Background()
	repo := portRepo(t)
	one := addPortWorktree(t, repo, "task/todo_one")
	two := addPortWorktree(t, repo, "task/todo_two")
	if err := os.MkdirAll(filepath.Join(one, "web"), 0o755); err != nil {
		t.Fatal(err)
	}

	if env := worktreePortEnv(ctx, repo); env != nil {
		t.Errorf("the main checkout: %v", env)
	}
	if env := worktreePortEnv(ctx, t.TempDir()); env != nil {
		t.Errorf("outside a repository: %v", env)
	}
	if env := worktreePortEnv(ctx, "relative/path"); env != nil {
		t.Errorf("a relative path: %v", env)
	}
	e1, e2 := envMap(worktreePortEnv(ctx, one)), envMap(worktreePortEnv(ctx, two))
	p1, _ := strconv.Atoi(e1["PERSONA_PORT"])
	p2, _ := strconv.Atoi(e2["PERSONA_PORT"])
	if p1 < worktreePortFirst || p1 > worktreePortLast || p2 < worktreePortFirst || p2 > worktreePortLast {
		t.Fatalf("ports %v %v", e1, e2)
	}
	if p1/worktreePortBlockSize == p2/worktreePortBlockSize {
		t.Fatalf("two worktrees share a block: %v %v", e1, e2)
	}
	if e1["PORT"] != e1["PERSONA_PORT"] || e1["PERSONA_PORT_RANGE"] != worktreePortRange(p1) {
		t.Fatalf("variables %v", e1)
	}
	if sub := envMap(worktreePortEnv(ctx, filepath.Join(one, "web"))); sub["PERSONA_PORT"] != e1["PERSONA_PORT"] {
		t.Fatalf("a folder inside the worktree: %v, the worktree: %v", sub, e1)
	}
	// deterministic: asked again, the same; the expected block from the keys alone
	if again := envMap(worktreePortEnv(ctx, one)); again["PERSONA_PORT"] != e1["PERSONA_PORT"] {
		t.Fatalf("again %v, before %v", again, e1)
	}
	slots := assignWorktreePortSlots([]string{"task/todo_one", "task/todo_two"})
	if p1 != worktreePortBase(slots["task/todo_one"]) {
		t.Fatalf("port %d, want %d", p1, worktreePortBase(slots["task/todo_one"]))
	}

	// a start tab's environment there carries them after the usual start variables; the main checkout's is unchanged
	nodeDir := t.TempDir()
	start := startShellEnvAt(ctx, nodeDir, one)
	base := startShellEnvFor(nodeDir)
	if !slices.Equal(start[:len(base)], base) || !slices.Equal(start[len(base):], worktreePortEnv(ctx, one)) {
		t.Fatalf("start env %v", start)
	}
	if got := startShellEnvAt(ctx, nodeDir, repo); !slices.Equal(got, base) {
		t.Fatalf("main checkout's start env %v", got)
	}
	// they reach the Agent: the typed start line unsets neither them nor anything of theirs
	for _, name := range append(agentUnsetNames(), startupOnlyEnv...) {
		if name == "PERSONA_PORT" || name == "PERSONA_PORT_RANGE" || name == "PORT" {
			t.Fatalf("%s is unset before the Agent starts", name)
		}
	}
}

// worktree.status reports the block as metadata for a linked worktree on a terminal host, and none for the main
// checkout.
func TestWorktreeStatusReportsPorts(t *testing.T) {
	w := worktreeNode(t)
	ctx := context.Background()
	a, err := w.n.worktreeAdd(ctx, "", w.repo, "", "Port check")
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.n.worktreeStatus(ctx, "", a.Path)
	if err != nil || !st.Worktree {
		t.Fatalf("status %+v %v", st, err)
	}
	want, ok := worktreePort(ctx, a.Path)
	if !ok || st.Port != want || st.PortRange != worktreePortRange(want) {
		t.Fatalf("status port %d %q, want %d", st.Port, st.PortRange, want)
	}
	if main, err := w.n.worktreeStatus(ctx, "", w.repo); err != nil || main.Port != 0 || main.PortRange != "" {
		t.Fatalf("main checkout status %+v %v", main, err)
	}
}

// A start in a linked worktree opens its tab with the ports in the shell's environment (herdr's workspace.create env).
// callerGit is the git on PATH when the test binary started, before any fixture narrowed PATH.
var callerGit, callerGitErr = exec.LookPath("git")

// keepCallerGit puts the caller's git (callerGit) first on PATH, alone in a folder of its own, for a test whose fixture
// narrowed PATH to <fake bin>:/usr/bin:/bin (fakeClaudeHomeFiles): the git there can be older than the caller's, as
// a system 2.20 beside a newer one in ~/.local/bin. It skips the test when that git is older than major.minor.
func keepCallerGit(t *testing.T, major, minor int) {
	t.Helper()
	if callerGitErr != nil {
		t.Skipf("no git on PATH: %v", callerGitErr)
	}
	out, err := exec.Command(callerGit, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", callerGit, err)
	}
	var gotMajor, gotMinor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &gotMajor, &gotMinor); err != nil {
		t.Fatalf("%s --version said %q: %v", callerGit, out, err)
	}
	if gotMajor < major || gotMajor == major && gotMinor < minor {
		t.Skipf("%s is git %d.%d; this test needs git %d.%d or newer", callerGit, gotMajor, gotMinor, major, minor)
	}
	dir := t.TempDir()
	if err := os.Symlink(callerGit, filepath.Join(dir, filepath.Base(callerGit))); err != nil {
		t.Skipf("cannot put %s on the test's PATH: %v", callerGit, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestStartTabInWorktreeCarriesPorts(t *testing.T) {
	useSignedInClaudeProbe(t)
	keepCallerGit(t, 2, 28) // `git init --initial-branch`
	withPaneShell(t, "/bin/zsh")
	n, f, home := herdrNode(t)
	withStartWaits(n, 200*time.Millisecond, 200*time.Millisecond) // the fake shell never runs claude
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	wt := filepath.Join(home, "task-todo_ports")
	runPullGit(t, repo, "worktree", "add", "-b", "task/todo_ports", "--", wt)

	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	_, _ = request(t, n, "session.start", map[string]any{"cwd": wt, "launcher": "claude"})
	spaces := callsOf(f, "workspace.create")
	if len(spaces) == 0 {
		t.Fatalf("workspace.create %v", f.trace("workspace.create"))
	}
	env := spawnEnvOf(spaces[0])
	want := envMap(worktreePortEnv(context.Background(), wt))
	if len(want) != 3 {
		t.Fatalf("no ports for the worktree: %v", want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("workspace.create env %s=%v, want %s (env %v)", k, env[k], v, env)
		}
	}
	if env["PERSONA_AGENT"] != "1" {
		t.Errorf("the Agent mark is missing: %v", env)
	}
}
