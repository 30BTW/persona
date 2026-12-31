package checkpointrewind

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// checkpointRepo is one repository, the node's port to it and a review of its checkpoints.
type checkpointRepo struct {
	localws.EnvGit
	t       *testing.T
	home    string
	dir     string
	reviews *gitops.Service
	tracker Tracker
	known   map[string]string // the folder the node last knew of a session
	hold    func(cwd string)  // set, a capture calls it and is then skipped
}

func (r *checkpointRepo) GitDir(cwd string) (string, error) {
	if r.hold != nil {
		r.hold(cwd)
		return "", errors.New("held")
	}
	return r.reviews.GitDir(cwd)
}
func (r *checkpointRepo) SessionCwd(session string) string { return r.known[session] }
func (r *checkpointRepo) WorktreeBase(string) string       { return filepath.Join(r.home, "forks") }

func (r *checkpointRepo) capture(s snapshot) (ref, error) {
	return take(context.Background(), r, r.t.Logf, s)
}

// reviewDeps is what a review of a turn asks of the node.
type reviewDeps struct {
	gitops.Deps
	home string
}

func (d reviewDeps) Home() string                       { return d.home }
func (d reviewDeps) GuardRepoPath(string, string) error { return nil }
func (d reviewDeps) CheckpointRefs(ctx context.Context, root, session string) ([]gitops.CheckpointRef, error) {
	refs, err := Refs(ctx, localws.EnvGit{}.Git, root, session)
	out := make([]gitops.CheckpointRef, len(refs))
	for i, r := range refs {
		out[i] = gitops.NewCheckpointRef(r.Ref, r.Hash, r.Turn)
	}
	return out, err
}

func gitEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "USERPROFILE": home, "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Sample Dev", "GIT_AUTHOR_EMAIL": "dev@example.com",
		"GIT_COMMITTER_NAME": "Sample Dev", "GIT_COMMITTER_EMAIL": "dev@example.com",
	} {
		t.Setenv(name, value)
	}
	return home
}

func checkpointRepoAt(t *testing.T, home, dir string) *checkpointRepo {
	return &checkpointRepo{t: t, home: home, dir: dir, reviews: gitops.New(reviewDeps{home: home})}
}

// newCheckpointRepo is a clone of a remote whose main has the files given.
func newCheckpointRepo(t *testing.T, files map[string]string) *checkpointRepo {
	t.Helper()
	home := gitEnv(t)
	remote, seed, local := filepath.Join(home, "remote.git"), filepath.Join(home, "seed"), filepath.Join(home, "code", "app")
	runGit(t, home, "init", "-q", "--bare", "--initial-branch=main", remote)
	runGit(t, home, "init", "-q", "--initial-branch=main", seed)
	s := checkpointRepoAt(t, home, seed)
	for name, body := range files {
		s.write(name, body)
	}
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "Start")
	s.git("remote", "add", "origin", remote)
	s.git("push", "-q", "-u", "origin", "main")
	runGit(t, home, "clone", "-q", remote, local)
	return checkpointRepoAt(t, home, local)
}

func (r *checkpointRepo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *checkpointRepo) git(args ...string) string {
	r.t.Helper()
	return runGit(r.t, r.dir, args...)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := localws.Git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func fileOf(t *testing.T, res *proto.GitReview, path string) proto.GitReviewFile {
	t.Helper()
	for _, f := range res.Files {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("%s is not among %v", path, pathsOf(res))
	return proto.GitReviewFile{}
}

func pathsOf(res *proto.GitReview) []string {
	var out []string
	for _, f := range res.Files {
		out = append(out, f.Path)
	}
	return out
}

// waitFor looks for ok every few milliseconds, for what another process does.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick, late := time.NewTicker(10*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer late.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-late.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func refsNow(t *testing.T, r *checkpointRepo, session string) []ref {
	t.Helper()
	refs, err := Refs(context.Background(), r.Git, r.dir, session)
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func tempNames(t *testing.T, r *checkpointRepo) []string {
	t.Helper()
	dir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "persona-checkpoint-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func waitForRefs(t *testing.T, r *checkpointRepo, session string, want int) []ref {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		refs := refsNow(t, r, session)
		if len(refs) >= want {
			return refs
		}
		select {
		case <-deadline.C:
			return refs
		case <-ticker.C:
		}
	}
}

func worktreeDigest(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\\x00%s\\x00%d\\x00", filepath.ToSlash(rel), info.Mode(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestCheckpointCaptureIsReadOnlyAndSnapshotsTheWorkingTree(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{
		"a.txt":      "one\n",
		".gitignore": "ignored.txt\n",
	})
	r.write("a.txt", "one\ntwo\n")
	r.git("add", "a.txt")
	r.write("a.txt", "one\ntwo\nthree\n")
	r.write("new.txt", "new\n")
	r.write("ignored.txt", "ignored\n")

	gitDir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	indexPath := filepath.Join(gitDir, "index")
	beforeIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeIndexInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeHead := r.git("rev-parse", "HEAD")
	beforeRefs := r.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/remotes", "refs/stash")
	beforeStash := r.git("stash", "list")
	beforeStatus := r.git("status", "--porcelain=v2", "-z", "--untracked-files=all")
	beforeWorktree := worktreeDigest(t, r.dir)

	res, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Turn != 1 || res.Hash == "" {
		t.Fatalf("capture: %+v", res)
	}
	afterIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	afterIndexInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeIndex, afterIndex) || !beforeIndexInfo.ModTime().Equal(afterIndexInfo.ModTime()) {
		t.Fatal("the capture changed the user's index")
	}
	if got := r.git("rev-parse", "HEAD"); got != beforeHead {
		t.Fatalf("HEAD changed: %s -> %s", beforeHead, got)
	}
	if got := r.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/remotes", "refs/stash"); got != beforeRefs {
		t.Fatalf("user refs changed:\n%s\n---\n%s", beforeRefs, got)
	}
	if got := r.git("stash", "list"); got != beforeStash {
		t.Fatalf("stash changed: %q -> %q", beforeStash, got)
	}
	if got := r.git("status", "--porcelain=v2", "-z", "--untracked-files=all"); got != beforeStatus {
		t.Fatal("the capture changed the working-tree status")
	}
	if got := worktreeDigest(t, r.dir); got != beforeWorktree {
		t.Fatal("the capture changed the working tree")
	}
	if got := r.git("show", res.Ref+":a.txt"); got != "one\ntwo\nthree" {
		t.Fatalf("snapshot a.txt = %q", got)
	}
	if got := r.git("show", res.Ref+":new.txt"); got != "new" {
		t.Fatalf("snapshot new.txt = %q", got)
	}
	if tree := r.git("ls-tree", "-r", "--name-only", res.Ref); strings.Contains(tree, "ignored.txt") {
		t.Fatalf("ignored file was captured:\n%s", tree)
	}
	if temps := tempNames(t, r); len(temps) != 0 {
		t.Fatalf("temporary checkpoint files were left: %v", temps)
	}
}

func TestCheckpointTurnReviewFindsShellChangesAndLiveWork(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	r.write("carry.txt", "carry\n")
	first, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "printf 'shell\\n' > shell.txt; printf 'two\\n' >> a.txt")
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell edit: %v: %s", err, out)
	}
	second, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 2})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Turn != 2 || res.Base.Hash != first.Hash || res.Target == nil || res.Target.Hash != second.Hash {
		t.Fatalf("turn review chose %+v", res)
	}
	fileOf(t, res, "a.txt")
	fileOf(t, res, "shell.txt")

	r.write("live.txt", "live\n")
	live, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if live.Target == nil || !live.Target.Working || live.Base.Hash != second.Hash {
		t.Fatalf("live turn review chose %+v", live)
	}
	for _, f := range live.Files {
		if f.Path == "carry.txt" {
			t.Fatalf("live review reported the previous checkpoint's untracked file: %+v", f)
		}
	}
	fileOf(t, live, "live.txt")
	r.write("carry.txt", "changed carry\n")
	changed, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	carry := fileOf(t, changed, "carry.txt")
	if carry.Status != "added" || !carry.Untracked {
		t.Fatalf("changed untracked checkpoint file = %+v, want added/untracked", carry)
	}

	pinned, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
		Base: res.Base.Hash, Target: res.Target.Hash, Paths: []string{"shell.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pinned.Files) != 1 || pinned.Files[0].Path != "shell.txt" {
		t.Fatalf("pinned turn review: %+v", pathsOf(pinned))
	}
	targetOnly, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Target: second.Hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if targetOnly.Base.Hash != first.Hash {
		t.Fatalf("target-only base = %s, want previous checkpoint %s", targetOnly.Base.Hash, first.Hash)
	}
	legacy, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Base: r.git("rev-parse", "--short", first.Hash), Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Base.Hash != first.Hash || legacy.Target == nil || !legacy.Target.Working {
		t.Fatalf("legacy turn short base: %+v", legacy)
	}
	legacyCompleted, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Base: r.git("rev-parse", "--short", first.Hash),
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacyCompleted.Base.Hash != first.Hash || legacyCompleted.Target == nil || legacyCompleted.Target.Hash != second.Hash {
		t.Fatalf("legacy completed turn short base: %+v", legacyCompleted)
	}
	_, err = r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Base: r.git("rev-parse", "--short", second.Hash),
	})
	if e, ok := err.(*rpc.Error); !ok || e.Code != proto.CodeNoCheckpoint {
		t.Fatalf("legacy short base without a following turn: %v", err)
	}
}

func TestCheckpointFirstTurnComparesWithHead(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	parent := r.git("rev-parse", "HEAD")
	r.write("a.txt", "turn change\n")
	res, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	r.write("a.txt", "a later user commit\n")
	r.git("add", "a.txt")
	r.git("commit", "-q", "-m", "later")
	got, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Turn != 1 || got.Base.Hash != parent || got.Target == nil || got.Target.Hash != res.Hash {
		t.Fatalf("first turn review chose %+v", got)
	}
	pinned, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
		Base: got.Base.Hash, Target: got.Target.Hash, Paths: []string{"a.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pinned.Files) != 1 || pinned.Files[0].Path != "a.txt" {
		t.Fatalf("pinned first turn review: %+v", pathsOf(pinned))
	}
	shortBase, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
		Base: r.git("rev-parse", "--short", got.Base.Hash), Target: got.Target.Hash, Paths: []string{"a.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if shortBase.Base.Hash != got.Base.Hash || len(shortBase.Files) != 1 || shortBase.Files[0].Path != "a.txt" {
		t.Fatalf("pinned first turn review with an abbreviated base: %+v %+v", shortBase, pathsOf(shortBase))
	}
}

func TestCheckpointFirstTurnBeforeAnyCommit(t *testing.T) {
	home := gitEnv(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "--initial-branch=main")
	r := checkpointRepoAt(t, home, dir)
	r.write("new.txt", "new\n")
	res, err := r.capture(snapshot{cwd: dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: dir, Scope: proto.ReviewTurn, Session: "session-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Base.Empty || got.Target == nil || got.Target.Hash != res.Hash || got.Head != nil {
		t.Fatalf("unborn turn review: %+v", got)
	}
	fileOf(t, got, "new.txt")
	pinned, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: dir, Scope: proto.ReviewTurn, Session: "session-1", Target: res.Hash, Paths: []string{"new.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pinned.Files) != 1 || pinned.Files[0].Path != "new.txt" {
		t.Fatalf("pinned unborn turn review: %+v", pathsOf(pinned))
	}
}

func TestCheckpointReviewRefusals(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	_, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1"})
	if e, ok := err.(*rpc.Error); !ok || e.Code != proto.CodeNoCheckpoint {
		t.Fatalf("no checkpoint: %v", err)
	}
	_, err = r.reviews.GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Live: true})
	if e, ok := err.(*rpc.Error); !ok || e.Code != proto.CodeNoCheckpoint {
		t.Fatalf("live without a checkpoint: %v", err)
	}
	if _, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewTurn}); err == nil {
		t.Fatal("turn without a session was accepted")
	}
	one, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	r.write("b.txt", "other\n")
	two, err := r.capture(snapshot{cwd: r.dir, session: "session-2", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1", Base: one.Hash, Target: two.Hash,
	})
	if e, ok := err.(*rpc.Error); !ok || e.Code != proto.CodeBadBase {
		t.Fatalf("another session's checkpoint: %v", err)
	}
}

func TestCheckpointLimitsSkipAndLeaveNothing(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*checkpointRepo)
		limit limits
		want  string
	}{
		{
			name:  "tracked files",
			setup: func(r *checkpointRepo) { r.write("b.txt", "b\n"); r.git("add", "b.txt") },
			limit: limits{maxTracked: 1},
			want:  "too many tracked files",
		},
		{
			name:  "repository too large",
			setup: func(r *checkpointRepo) { r.write("b.txt", "b\n"); r.git("add", "b.txt") },
			limit: limits{disableAbove: 1, maxTracked: 100},
			want:  "repository too large",
		},
		{
			name:  "snapshot bytes",
			setup: func(r *checkpointRepo) { r.write("a.txt", "0123456789\n") },
			limit: limits{maxSnapshotBytes: 1},
			want:  "snapshot is too large",
		},
		{
			name:  "changed bytes",
			setup: func(r *checkpointRepo) { r.write("a.txt", "0123456789\n") },
			limit: limits{maxChangedBytes: 1},
			want:  "changed content is too large",
		},
		{
			name:  "timeout",
			setup: func(r *checkpointRepo) { r.write("a.txt", "changed\n") },
			limit: limits{timeout: time.Nanosecond},
			want:  "timed out",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
			tc.setup(r)
			if _, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1, limits: tc.limit}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("capture error = %v, want %q", err, tc.want)
			}
			if refs := refsNow(t, r, "session-1"); len(refs) != 0 {
				t.Fatalf("a skipped capture left refs: %+v", refs)
			}
			if temps := tempNames(t, r); len(temps) != 0 {
				t.Fatalf("a skipped capture left temporary files: %v", temps)
			}
		})
	}
}

func TestCheckpointPruneKeepsRefsReachableAcrossGC(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "start\n"})
	var refs []ref
	for turn := int64(1); turn <= 4; turn++ {
		r.write("a.txt", fmt.Sprintf("turn %d\n", turn))
		if _, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: turn, limits: limits{keep: 3}}); err != nil {
			t.Fatal(err)
		}
	}
	refs = refsNow(t, r, "session-1")
	if len(refs) != 3 || refs[0].Turn != 2 || refs[2].Turn != 4 {
		t.Fatalf("refs after prune: %+v", refs)
	}
	r.git("gc", "--prune=now", "-q")
	if got := r.git("rev-parse", refs[2].Ref); got != refs[2].Hash {
		t.Fatalf("kept ref after gc: %s, want %s", got, refs[2].Hash)
	}
}

// A git stopped by its deadline leaves no lock in the user's repository: a killed one kept its .lock files, and a
// stale packed-refs.lock failed every later ref update there. Here a ref transaction holds its lock when canceled.
func TestCanceledGitLeavesNoLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("git is killed on Windows")
	}
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	head := r.git("rev-parse", "HEAD")
	in, feed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer feed.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := r.GitInput(ctx, r.dir, nil, in, "update-ref", "--stdin")
		done <- err
	}()
	fmt.Fprintf(feed, "start\nupdate refs/persona/checkpoints/s/1 %s\nprepare\n", head)
	lock := filepath.Join(r.dir, ".git", "refs", "persona", "checkpoints", "s", "1.lock")
	waitFor(t, "the prepared transaction's ref lock", func() bool {
		_, err := os.Stat(lock)
		return err == nil
	})
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a canceled git reported success")
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled git left %s (stat: %v)", lock, err)
	}
}

func TestCheckpointRefsSurviveANewNode(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	first, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	restarted := checkpointRepoAt(t, r.home, r.dir)
	r.write("a.txt", "after restart\n")
	second, err := restarted.capture(snapshot{cwd: r.dir, session: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Turn != 2 {
		t.Fatalf("turn after restart = %d, want 2", second.Turn)
	}
	got, err := restarted.reviews.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Base.Hash != first.Hash || got.Target == nil || got.Target.Hash != second.Hash {
		t.Fatalf("restarted turn review: %+v", got)
	}
}

func TestCheckpointCleansCrashedTempFiles(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	gitDir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	oldPID := os.Getpid() + 100000
	staleIndex := filepath.Join(gitDir, fmt.Sprintf("persona-checkpoint-index-%d-dead", oldPID))
	staleObjects := filepath.Join(gitDir, fmt.Sprintf("persona-checkpoint-objects-%d-dead", oldPID))
	currentIndex := filepath.Join(gitDir, fmt.Sprintf("persona-checkpoint-index-%d-live", os.Getpid()))
	if err := os.WriteFile(staleIndex, []byte("dead"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(staleObjects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(currentIndex, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupTemps(gitDir)
	if _, err := os.Stat(staleIndex); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale index remains: %v", err)
	}
	if _, err := os.Stat(staleObjects); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale objects remain: %v", err)
	}
	if _, err := os.Stat(currentIndex); err != nil {
		t.Fatalf("current process temp was removed: %v", err)
	}
}

// #32447: a locked ref fails the capture and takes its pack away; an update-ref stopped by its deadline after it wrote
// the ref (a hook holds it there) keeps the pack and the turn. Refs to missing commits go, so every ref reads again.
func TestCheckpointPackStaysWhileItsRefNeedsIt(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	packs, marks := filepath.Join(r.dir, ".git", "objects", "pack"), filepath.ToSlash(t.TempDir())
	r.write(".git/refs/persona/checkpoints/session-1/1.lock", "")
	before, _ := os.ReadDir(packs)
	_, err := r.capture(snapshot{cwd: r.dir, session: "session-1", turn: 1})
	if after, _ := os.ReadDir(packs); err == nil || len(after) != len(before) || len(refsNow(t, r, "session-1")) != 0 {
		t.Fatalf("capture onto a locked ref = %v; it left packs (%d, then %d) or refs", err, len(before), len(after))
	}
	r.write(".git/refs/persona/checkpoints/old/9", "0e4ad7347448970d5631bc6287ac76c8f7572454\n")
	hook := fmt.Sprintf(`#!/bin/sh
[ "$1" = committed ] && [ ! -f '%[1]s/held' ] && grep -q ' refs/persona/checkpoints/' || exit 0
: > '%[1]s/held'; while [ ! -f '%[1]s/go' ]; do sleep 0.05; done; : > '%[1]s/left'
`, marks)
	if err := os.WriteFile(filepath.Join(r.dir, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := r.capture(snapshot{cwd: r.dir, session: "session-2", turn: 1, limits: limits{timeout: time.Minute, refTimeout: 3 * time.Second}})
	if err := os.WriteFile(filepath.Join(marks, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the held update-ref's hook to leave", func() bool {
		_, err := os.Stat(filepath.Join(marks, "left"))
		return err == nil
	})
	if err != nil {
		t.Fatalf("capture whose ref update-ref wrote before it was stopped: %v", err)
	}
	r.git("rev-list", "--all") // fails, as fetch and gc do, on a ref to a missing commit
	if got := r.git("for-each-ref", "--format=%(refname)", "refs/persona/"); got != res.Ref {
		t.Fatalf("refs after the capture: %q, want only %s", got, res.Ref)
	}
}

func TestCheckpointSameRepoTwoSessionsConcurrent(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	r.write("a.txt", "changed\n")
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, session := range []string{"session-1", "session-2"} {
		wg.Add(1)
		go func(session string) {
			defer wg.Done()
			_, err := r.capture(snapshot{cwd: r.dir, session: session, turn: 1})
			errs <- err
		}(session)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent capture: %v", err)
		}
	}
	for _, session := range []string{"session-1", "session-2"} {
		if refs := refsNow(t, r, session); len(refs) != 1 {
			t.Fatalf("%s refs: %+v", session, refs)
		}
	}
}

func TestCheckpointGCLockBlocksConcurrentGC(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	gitDir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	release, err := acquireGCLock(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", r.dir, "gc", "--prune=now")
	if err := cmd.Run(); err == nil {
		t.Fatal("git gc ran while the checkpoint lock was held")
	}
	release()
	if err := exec.Command("git", "-C", r.dir, "gc", "--prune=now").Run(); err != nil {
		t.Fatalf("git gc did not run after the lock was released: %v", err)
	}
}

func TestCheckpointCleanupKeepsALiveProcessTemp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not a portable test helper here")
	}
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	}()
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	gitDir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	live := filepath.Join(gitDir, fmt.Sprintf("persona-checkpoint-index-%d-live", child.Process.Pid))
	if err := os.WriteFile(live, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupTemps(gitDir)
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("live process temp was removed: %v", err)
	}
}

func TestCheckpointLargeWorkingBlobIsCompared(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"a.txt": "one\n"})
	big := strings.Repeat("x", 33<<20)
	r.write("big.bin", big)
	r.git("add", "big.bin")
	r.git("commit", "-q", "-m", "add big")
	base := r.git("rev-parse", "HEAD")
	r.git("rm", "--cached", "-q", "big.bin")
	st, err := os.Lstat(filepath.Join(r.dir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	want, ok := gitops.CheckpointBlob(context.Background(), r.dir, base, "big.bin")
	if !ok {
		t.Fatal("base blob not found")
	}
	got, err := gitops.WorkingBlob(context.Background(), r.dir, "big.bin", st)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("large working blob = %s, want %s", got, want)
	}
}

func TestGitReviewUncommittedKeepsCachedRemoval(t *testing.T) {
	r := newCheckpointRepo(t, map[string]string{"tracked.txt": "same\n"})
	r.git("rm", "--cached", "-q", "tracked.txt")
	status := r.git("status", "--porcelain")
	if !strings.Contains(status, "D  tracked.txt") || !strings.Contains(status, "?? tracked.txt") {
		t.Fatalf("git status = %q", status)
	}
	res, err := r.reviews.GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewUncommitted})
	if err != nil {
		t.Fatal(err)
	}
	f := fileOf(t, res, "tracked.txt")
	if f.Status != "deleted" {
		t.Fatalf("uncommitted cached removal = %+v, want deleted", f)
	}
}
