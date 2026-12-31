package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/checkpointrewind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Pure git.review scope, hunk, pathguard, budget, type-change, generated/conflict and branch-pair
// behavior lives in server/internal/node/workspace/gitops/gitreview_test.go. This file keeps the
// shared reviewRepo helper (also used by fswatch_test.go) plus the *Node
// RPC dispatch and live checkpoint-backed session review integration tests.

type reviewRepo struct {
	t    *testing.T
	node *Node
	dir  string
}

func reviewGitEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	return home
}

// newReviewRepo is a clone of a remote whose main has the files given, so origin/HEAD names origin/main.
func newReviewRepo(t *testing.T, files map[string]string) *reviewRepo {
	t.Helper()
	home := reviewGitEnv(t)
	remote, seed, local := filepath.Join(home, "remote.git"), filepath.Join(home, "seed"), filepath.Join(home, "code", "app")
	runPullGit(t, home, "init", "-q", "--bare", "--initial-branch=main", remote)
	runPullGit(t, home, "init", "-q", "--initial-branch=main", seed)
	s := &reviewRepo{t: t, node: &Node{home: home, state: newRecords()}, dir: seed}
	for name, body := range files {
		s.write(name, body)
	}
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "Start")
	s.git("remote", "add", "origin", remote)
	s.git("push", "-q", "-u", "origin", "main")
	runPullGit(t, home, "clone", "-q", remote, local)
	return &reviewRepo{t: t, node: s.node, dir: local}
}

func (r *reviewRepo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *reviewRepo) git(args ...string) string {
	r.t.Helper()
	return runPullGit(r.t, r.dir, args...)
}

func (r *reviewRepo) review(scope, base string, paths ...string) *proto.GitReview {
	r.t.Helper()
	res, err := gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: scope, Base: base, Paths: paths})
	if err != nil {
		r.t.Fatalf("git.review %s %s: %v", scope, base, err)
	}
	return res
}

// endTurn ends the session's next turn, waits for its checkpoint and returns the snapshot's commit.
func (r *reviewRepo) endTurn(session string, turn int64) string {
	r.t.Helper()
	port := checkpointPort{n: r.node}
	for _, status := range []string{proto.StatusWorking, proto.StatusDone} {
		r.node.checkpoints.NoteEnds(port, r.t.Logf, []proto.Session{{SessionID: session, Cwd: r.dir, Status: status}})
	}
	if err := r.node.checkpoints.Wait(context.Background(), session); err != nil {
		r.t.Fatal(err)
	}
	refs, err := checkpointrewind.Refs(context.Background(), port.Git, r.dir, session)
	if err != nil || len(refs) == 0 || refs[len(refs)-1].Turn != turn || refs[len(refs)-1].Hash == "" {
		r.t.Fatalf("checkpoint %d: %+v %v", turn, refs, err)
	}
	return refs[len(refs)-1].Hash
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

func TestGitReviewRPCFromSubdir(t *testing.T) {
	r := newReviewRepo(t, map[string]string{"docs/a b.md": "spaces\n", "app.go": "package app\n"})
	r.write("docs/a b.md", "spaces, edited\n")
	params, _ := json.Marshal(map[string]any{"cwd": filepath.Join(r.dir, "docs"), "scope": "uncommitted"})
	out, err := r.node.handle(context.Background(), "git.review", params)
	if err != nil {
		t.Fatal(err)
	}
	if got := pathsOf(out.(*proto.GitReview)); !slices.Equal(got, []string{"docs/a b.md"}) {
		t.Fatalf("from docs/: %q", got)
	}
}

func TestGitReviewWholeSession(t *testing.T) {
	r := newReviewRepo(t, map[string]string{"a.txt": "v0\n", "b.txt": "v0\n"})

	// Turn 1 edits a.txt
	r.write("a.txt", "v1\n")
	r.endTurn("sess-whole", 1)
	// Turn 2 edits b.txt
	r.write("b.txt", "v2\n")
	cp2 := r.endTurn("sess-whole", 2)

	// Whole session completed: includes both turn 1 (a.txt) and turn 2 (b.txt).
	res, err := gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:     r.dir,
		Scope:   proto.ReviewSession,
		Session: "sess-whole",
	})
	if err != nil {
		t.Fatalf("gitReview session: %v", err)
	}
	if res.Target == nil || res.Target.Hash != cp2 || res.Target.Working || res.Turn != 2 {
		t.Fatalf("session target = %+v turn=%d", res.Target, res.Turn)
	}
	if got := pathsOf(res); !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Fatalf("session paths = %v, want [a.txt b.txt]", got)
	}

	// Live whole session includes an additional working-tree edit on top of turn 1..2.
	r.write("c.txt", "live\n")
	liveRes, err := gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:     r.dir,
		Scope:   proto.ReviewSession,
		Session: "sess-whole",
		Live:    true,
	})
	if err != nil {
		t.Fatalf("gitReview live session: %v", err)
	}
	if liveRes.Target == nil || !liveRes.Target.Working {
		t.Fatalf("live session target = %+v", liveRes.Target)
	}
	if got := pathsOf(liveRes); !slices.Equal(got, []string{"a.txt", "b.txt", "c.txt"}) {
		t.Fatalf("live session paths = %v, want [a.txt b.txt c.txt]", got)
	}
}

func TestGitReviewSessionPinnedReloadAfterLaterCommit(t *testing.T) {
	r := newReviewRepo(t, map[string]string{"a.txt": "v0\n", "b.txt": "v0\n"})
	// Record an earlier unrelated commit so we can verify the base guard still rejects arbitrary commits.
	unrelated := strings.TrimSpace(r.git("rev-parse", "HEAD"))
	r.write("base.txt", "before-session\n")
	r.git("add", "base.txt")
	r.git("commit", "-q", "-m", "before session")
	sessionBase := strings.TrimSpace(r.git("rev-parse", "HEAD"))

	// Turn 1 edits a.txt and captures checkpoint 1 (parent = sessionBase).
	r.write("a.txt", "turn1\n")
	r.endTurn("sess-pin", 1)

	// A later commit lands on the branch, advancing HEAD past sessionBase.
	r.git("add", "a.txt")
	r.git("commit", "-q", "-m", "turn1 landed")
	// Turn 2 edits b.txt and captures checkpoint 2 (parent = new HEAD, not sessionBase).
	r.write("b.txt", "turn2\n")
	cp2 := r.endTurn("sess-pin", 2)

	// Initial whole-session review pins base=sessionBase and target=cp2.
	res, err := gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:     r.dir,
		Scope:   proto.ReviewSession,
		Session: "sess-pin",
	})
	if err != nil {
		t.Fatalf("initial session review: %v", err)
	}
	if res.Base.Hash != sessionBase || res.Target == nil || res.Target.Hash != cp2 {
		t.Fatalf("initial session review base=%q target=%+v, want base=%q target=%q", res.Base.Hash, res.Target, sessionBase, cp2)
	}

	// Pinned whole-session reload (e.g. reloading a big file or reopening a comment card) must accept sessionBase.
	pinned, err := gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:     r.dir,
		Scope:   proto.ReviewSession,
		Session: "sess-pin",
		Base:    res.Base.Hash,
		Target:  res.Target.Hash,
	})
	if err != nil {
		t.Fatalf("pinned session reload failed: %v", err)
	}
	if pinned.Base.Hash != sessionBase || pinned.Target == nil || pinned.Target.Hash != cp2 {
		t.Fatalf("pinned reload base=%q target=%+v", pinned.Base.Hash, pinned.Target)
	}
	if got := pathsOf(pinned); !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Fatalf("pinned reload paths = %v, want [a.txt b.txt]", got)
	}

	// Arbitrary unrelated commits must still be rejected with bad_base.
	_, err = gitopsService(r.node).GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:     r.dir,
		Scope:   proto.ReviewSession,
		Session: "sess-pin",
		Base:    unrelated,
		Target:  res.Target.Hash,
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeBadBase {
		t.Fatalf("unrelated base err = %v, want code %s", err, proto.CodeBadBase)
	}
}
