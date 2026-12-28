package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestGitQuote(t *testing.T) {
	if got := gitQuote("a\tb\"c\\d\x01é"); got != `a\tb\"c\\d\001é` {
		t.Fatalf("got %q", got)
	}
	for _, tc := range []struct{ old, path, want string }{
		{"", "x", "diff --git a/x b/x"},
		{"", "x\ty", `diff --git "a/x\ty" "b/x\ty"`},
		{"x\ty", "notes b/x", `diff --git "a/x\ty" b/notes b/x`},
		{"plain", `x"y`, `diff --git a/plain "b/x\"y"`},
	} {
		if got := diffHeaderLine(tc.old, tc.path); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestDiffHeaderLineUnique(t *testing.T) {
	special := rapid.SampledFrom([]string{"", " b/", " ", "\"", "\\", "\t", "\n", "\x01", "\x7f"})
	path := rapid.Custom(func(t *rapid.T) string {
		return rapid.String().Draw(t, "prefix") + special.Draw(t, "middle") + rapid.String().Draw(t, "suffix")
	}).Filter(func(p string) bool { return p != "" })
	rapid.Check(t, func(t *rapid.T) {
		a, b := path.Draw(t, "a"), path.Draw(t, "b")
		if diffHeaderLine("", a) != diffHeaderLine(a, a) {
			t.Fatalf("missing old path changed header for %q", a)
		}
		if a == b {
			return
		}
		if gitQuote(a) == gitQuote(b) || diffHeaderLine("", a) == diffHeaderLine("", b) {
			t.Fatalf("path collision for %q and %q", a, b)
		}
		// Git leaves spaces unquoted, so hold one side fixed when checking rename uniqueness.
		fixed := path.Draw(t, "fixed")
		if diffHeaderLine(fixed, a) == diffHeaderLine(fixed, b) || diffHeaderLine(a, fixed) == diffHeaderLine(b, fixed) {
			t.Fatalf("rename collision for %q and %q with %q", a, b, fixed)
		}
	})
}

// git.review against real repositories (docs/web/review.md, #151): each scope, renames, new files, binaries,
// deletions, odd names, generated files, a detached HEAD, no default branch, no commit yet, guarded files, and files
// too big for a page.

func TestGitReviewUncommitted(t *testing.T) {
	tab := map[bool]string{false: "tab\tx.txt", true: "tab x.txt"}[runtime.GOOS == "windows"] // Git quotes a tab C-style; Windows refuses one in a name (#33029)
	r := newTestReviewRepo(t, map[string]string{
		"app.go":      "package app\n\nfunc A() {}\n\nfunc B() {}\n",
		"old.txt":     reviewLines(12, "moved"),
		"gone.txt":    "bye\n",
		"logo.png":    "\x89PNG\r\n\x1a\n\x00\x00",
		"docs/a b.md": "spaces\n",
		"日本.txt":      "一\n",
		tab:           "tab\n",
	})
	r.write("app.go", "package app\n\nfunc A() { println() }\n\nfunc B() {}\n")
	r.git("add", "app.go")
	r.write("app.go", "package app\n\nfunc A() { println() }\n\nfunc B() {}\n\nfunc C() {}\n") // staged, then more
	r.git("mv", "old.txt", "new.txt")
	r.git("rm", "-q", "gone.txt")
	r.write("logo.png", "\x89PNG\r\n\x1a\n\x00\x01")
	r.write("docs/a b.md", "spaces, edited\n")
	r.write("日本.txt", "二\n")
	r.write(tab, "tab, edited\n")
	r.write("fresh/new.ts", "export const a = 1\nexport const b = 2") // untracked, no newline at the end
	r.write("fresh/empty.txt", "")

	res := r.review(proto.ReviewUncommitted, "")
	head := r.git("rev-parse", "HEAD")
	if res.Base.Hash != head || res.Head == nil || res.Head.Hash != head || res.Head.Branch != "main" || res.Scope != "uncommitted" {
		t.Fatalf("base %+v head %+v", res.Base, res.Head)
	}
	want := []string{"app.go", "docs/a b.md", "fresh/empty.txt", "fresh/new.ts", "gone.txt", "logo.png", "new.txt", tab, "日本.txt"}
	if got := pathsOf(res); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}

	app := fileOf(t, res, "app.go")
	if app.Status != "modified" || app.Added != 3 || app.Deleted != 1 || app.Revision == "" || len(app.Hunks) != 1 {
		t.Fatalf("app.go %+v", app)
	}
	if h := app.Hunks[0]; h.OldStart != 1 || h.NewStart != 1 || !slices.Contains(h.Lines, "+func A() { println() }") || !slices.Contains(h.Lines, "-func A() {}") || !slices.Contains(h.Lines, "+func C() {}") {
		t.Fatalf("app.go hunk %+v", h)
	}
	if f := fileOf(t, res, "new.txt"); f.Status != "renamed" || f.OldPath != "old.txt" || f.Added != 0 || f.Deleted != 0 || len(f.Hunks) != 0 || f.Big {
		t.Fatalf("rename %+v", f)
	}
	if f := fileOf(t, res, "gone.txt"); f.Status != "deleted" || f.Deleted != 1 || len(f.Hunks) != 1 || f.Hunks[0].Lines[0] != "-bye" || f.Hunks[0].NewStart != 1 {
		t.Fatalf("deleted %+v", f)
	}
	if f := fileOf(t, res, "logo.png"); !f.Binary || len(f.Hunks) != 0 || f.Big {
		t.Fatalf("binary %+v", f)
	}
	for _, p := range []string{"docs/a b.md", "日本.txt", tab} {
		if f := fileOf(t, res, p); len(f.Hunks) != 1 || f.Added != 1 || f.Deleted != 1 || f.Big {
			t.Fatalf("%q %+v", p, f)
		}
	}
	if nw := fileOf(t, res, "fresh/new.ts"); !nw.Untracked || nw.Status != "added" || nw.Added != 2 || len(nw.Hunks) != 1 ||
		!slices.Equal(nw.Hunks[0].Lines, []string{"+export const a = 1", "+export const b = 2", `\ No newline at end of file`}) {
		t.Fatalf("untracked %+v", nw)
	}
	if f := fileOf(t, res, "fresh/empty.txt"); !f.Untracked || f.Added != 0 || len(f.Hunks) != 0 {
		t.Fatalf("empty %+v", f)
	}

	// from a folder inside the repository
	if sub, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{Cwd: filepath.Join(r.dir, "docs"), Scope: proto.ReviewUncommitted}); err != nil {
		t.Fatal(err)
	} else if got := pathsOf(sub); !slices.Equal(got, want) {
		t.Fatalf("from docs/: %q", got)
	}
	// a clean tree has nothing to review
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "Save")
	if res := r.review(proto.ReviewUncommitted, ""); len(res.Files) != 0 {
		t.Fatalf("clean tree: %q", pathsOf(res))
	}
}

func TestGitReviewHunkNumbers(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"list.txt": reviewLines(40, "line")})
	lines := strings.Split(strings.TrimSuffix(reviewLines(40, "line"), "\n"), "\n")
	// line 5 deleted, line 30 changed: two hunks; the deletion's new side starts after line 4
	edited := append(append([]string{}, lines[:4]...), lines[5:]...)
	edited[28] = "changed"
	r.write("list.txt", strings.Join(edited, "\n")+"\n")
	f := fileOf(t, r.review(proto.ReviewUncommitted, ""), "list.txt")
	if len(f.Hunks) != 2 {
		t.Fatalf("hunks %+v", f.Hunks)
	}
	if h := f.Hunks[0]; h.OldStart != 2 || h.NewStart != 2 || !slices.Contains(h.Lines, "-"+lines[4]) {
		t.Fatalf("first %+v", h)
	}
	if h := f.Hunks[1]; h.OldStart != 27 || h.NewStart != 26 || !slices.Contains(h.Lines, "+changed") {
		t.Fatalf("second %+v", h)
	}
	// a hunk that only takes lines away at the very start: the new side starts at 1
	r.write("list.txt", strings.Join(lines[3:], "\n")+"\n")
	h := fileOf(t, r.review(proto.ReviewUncommitted, ""), "list.txt").Hunks[0]
	if h.OldStart != 1 || h.NewStart != 1 || h.Lines[0] != "-"+lines[0] {
		t.Fatalf("deleted at the start %+v", h)
	}
	if hunkStart("4", "0") != 5 || hunkStart("0", "0") != 1 || hunkStart("7", "") != 7 || hunkStart("7", "3") != 7 {
		t.Fatal("hunkStart")
	}
}

func TestGitReviewBranch(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"app.go": "package app\n", "README.md": "# App\n"})
	start := r.git("rev-parse", "HEAD")
	r.git("switch", "-q", "-c", "feat/x")
	r.write("feature.go", "package app\n\nfunc F() {}\n")
	r.git("add", "feature.go")
	r.git("commit", "-q", "-m", "Add F")
	r.write("app.go", "package app\n\n// edited, not committed\n")
	// main moves on meanwhile: its commit is not the branch's change
	other := filepath.Join(filepath.Dir(r.dir), "other")
	runTestGit(t, filepath.Dir(r.dir), "clone", "-q", r.git("remote", "get-url", "origin"), other)
	if err := os.WriteFile(filepath.Join(other, "main-only.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, other, "add", "-A")
	runTestGit(t, other, "commit", "-q", "-m", "Main moves on")
	runTestGit(t, other, "push", "-q")
	r.git("fetch", "-q")

	res := r.review(proto.ReviewBranch, "")
	if res.Base.Ref != "origin/main" || res.Base.Hash != start || res.Base.Subject != "Start" || res.Head.Branch != "feat/x" {
		t.Fatalf("base %+v head %+v", res.Base, res.Head)
	}
	if got := pathsOf(res); !slices.Equal(got, []string{"app.go", "feature.go"}) {
		t.Fatalf("branch files %q", got)
	}
	if f := fileOf(t, res, "feature.go"); f.Status != "added" || f.Untracked || f.Added != 3 {
		t.Fatalf("committed %+v", f)
	}
	// uncommitted alone is only the edit
	if got := pathsOf(r.review(proto.ReviewUncommitted, "")); !slices.Equal(got, []string{"app.go"}) {
		t.Fatalf("uncommitted %q", got)
	}
	// since a commit: the commit's own change is not in it
	since := r.review(proto.ReviewCommit, r.git("rev-parse", "--short", "HEAD"))
	if got := pathsOf(since); !slices.Equal(got, []string{"app.go"}) || since.Base.Hash != r.git("rev-parse", "HEAD") {
		t.Fatalf("since HEAD %q %+v", got, since.Base)
	}
	if got := pathsOf(r.review(proto.ReviewCommit, start)); !slices.Equal(got, []string{"app.go", "feature.go"}) {
		t.Fatalf("since start %q", got)
	}
	// against another branch named: where the branch left it
	if res := r.review(proto.ReviewBranch, "origin/main"); res.Base.Hash != start {
		t.Fatalf("named %+v", res.Base)
	}

	// detached: the same changes, no branch
	r.git("switch", "-q", "--detach")
	res = r.review(proto.ReviewBranch, "")
	if res.Head == nil || res.Head.Branch != "" || !slices.Equal(pathsOf(res), []string{"app.go", "feature.go"}) {
		t.Fatalf("detached %+v %q", res.Head, pathsOf(res))
	}
}

func TestGitReviewDefaultBranch(t *testing.T) {
	testGitEnv(t)
	dir := t.TempDir()
	svc := New(newTestDeps(dir))
	runTestGit(t, dir, "init", "-q", "--initial-branch=trunk")
	r := &testReviewRepo{t: t, svc: svc, home: dir, dir: dir}
	r.write("a.txt", "a\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "Start")
	r.git("switch", "-q", "-c", "work")
	r.write("a.txt", "b\n")
	ctx := context.Background()
	var re *rpc.Error
	_, err := svc.GitReview(ctx, proto.GitReviewRequest{Cwd: dir, Scope: proto.ReviewBranch})
	if !errors.As(err, &re) || re.Code != proto.CodeNoDefaultBranch {
		t.Fatalf("no default branch: %v", err)
	}
	if res := r.review(proto.ReviewBranch, "trunk"); res.Base.Ref != "trunk" || len(res.Files) != 1 {
		t.Fatalf("named trunk %+v", res)
	}
	// a local main counts when there is no remote
	r.git("branch", "main", "trunk")
	if res := r.review(proto.ReviewBranch, ""); res.Base.Ref != "main" {
		t.Fatalf("local main %+v", res.Base)
	}
	// histories with nothing in common
	r.git("commit", "-q", "-am", "Work")
	r.git("switch", "-q", "--orphan", "alone")
	r.write("b.txt", "b\n")
	r.git("add", "b.txt")
	r.git("commit", "-q", "-m", "Alone")
	if _, err := svc.GitReview(ctx, proto.GitReviewRequest{Cwd: dir, Scope: proto.ReviewBranch}); !errors.As(err, &re) || re.Code != proto.CodeNoMergeBase {
		t.Fatalf("unrelated: %v", err)
	}
}

func TestGitReviewRefusals(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	for _, c := range []struct {
		req  proto.GitReviewRequest
		code string
	}{
		{proto.GitReviewRequest{Cwd: r.dir, Scope: "everything"}, proto.CodeBadScope},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit}, proto.CodeBadScope},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "nope"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "--output=/tmp/x"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "HEAD:a.txt"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewBranch, Base: "no-such-branch"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: t.TempDir(), Scope: proto.ReviewUncommitted}, proto.CodeNotGit},
		{proto.GitReviewRequest{Cwd: filepath.Join(t.TempDir(), "removed-worktree"), Scope: proto.ReviewBranch}, proto.CodeNoFolder},
	} {
		_, err := r.svc.GitReview(ctx, c.req)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != c.code {
			t.Errorf("%+v: %v, want %s", c.req, err, c.code)
		}
	}
	if _, err := r.svc.GitReview(ctx, proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewUncommitted, Paths: []string{"../x"}}); err == nil {
		t.Error("a path outside the repository was taken")
	}
}

func TestGitReviewBeforeTheFirstCommit(t *testing.T) {
	testGitEnv(t)
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q", "--initial-branch=main")
	r := &testReviewRepo{t: t, svc: New(newTestDeps(dir)), home: dir, dir: dir}
	r.write("staged.txt", "s\n")
	r.git("add", "staged.txt")
	r.write("loose.txt", "l\n")
	for _, scope := range []string{proto.ReviewUncommitted, proto.ReviewBranch} {
		res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{Cwd: dir, Scope: scope, Base: map[string]string{"branch": "main"}[scope]})
		if scope == proto.ReviewBranch {
			// main has no commit yet: not a branch to compare with
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeBadBase {
				t.Fatalf("branch before the first commit: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !res.Base.Empty || res.Head != nil || !slices.Equal(pathsOf(res), []string{"loose.txt", "staged.txt"}) {
			t.Fatalf("%s: %+v %q", scope, res.Base, pathsOf(res))
		}
		if f := fileOf(t, res, "staged.txt"); f.Status != "added" || f.Untracked || f.Hunks[0].Lines[0] != "+s" {
			t.Fatalf("staged %+v", f)
		}
		if f := fileOf(t, res, "loose.txt"); !f.Untracked || f.Hunks[0].Lines[0] != "+l" {
			t.Fatalf("loose %+v", f)
		}
	}
}

func TestGitReviewLeavesOutGuardedFiles(t *testing.T) {
	// keys are refused wherever they are; a home's credentials folders where a home kept in Git has them
	r := newTestReviewRepo(t, map[string]string{"main.go": "package main\n", "deploy/id_ed25519": "SECRET-1\n", "keys/id_rsa": "SECRET-RSA\n"})
	r.write("main.go", "package main\n\n// edited\n")
	r.write("deploy/id_ed25519", "SECRET-2\n")
	r.git("mv", "keys/id_rsa", "keys/rsa.txt") // moved out from under its name: its diff is still the key
	r.write("new/id_ecdsa", "SECRET-NEW\n")
	res := r.review(proto.ReviewUncommitted, "")
	blob, _ := json.Marshal(res)
	if strings.Contains(string(blob), "SECRET") {
		t.Fatalf("a guarded file's content was sent: %s", blob)
	}
	for _, p := range []string{"deploy/id_ed25519", "new/id_ecdsa"} {
		if f := fileOf(t, res, p); !f.Refused || len(f.Hunks) != 0 || f.Added != 0 {
			t.Fatalf("%s %+v", p, f)
		}
	}
	if f := fileOf(t, res, "keys/rsa.txt"); !f.Refused || f.OldPath != "keys/id_rsa" {
		t.Fatalf("moved key %+v", f)
	}
	if f := fileOf(t, res, "main.go"); f.Refused || len(f.Hunks) != 1 {
		t.Fatalf("main.go %+v", f)
	}
	// asked for on its own, still refused
	alone := r.review(proto.ReviewUncommitted, "", "deploy/id_ed25519")
	if blob, _ := json.Marshal(alone); strings.Contains(string(blob), "SECRET") || len(alone.Files) != 1 || !alone.Files[0].Refused {
		t.Fatalf("alone: %s", blob)
	}

	// a home kept in Git (dotfiles)
	home := r.home
	h := &testReviewRepo{t: t, svc: r.svc, deps: r.deps, home: home, dir: home}
	h.git("init", "-q", "--initial-branch=main")
	h.write(".gitignore", "code/\nremote.git/\nseed/\n")
	h.write("notes.md", "plain\n")
	h.write(".netrc", "SECRET-NETRC\n")
	h.git("add", "-A")
	h.git("commit", "-q", "-m", "Dotfiles")
	h.write("notes.md", "plain, edited\n")
	h.write(".netrc", "SECRET-NETRC-2\n")
	h.write(".aws/credentials", "SECRET-AWS\n")
	res = h.review(proto.ReviewUncommitted, "")
	if blob, _ := json.Marshal(res); strings.Contains(string(blob), "SECRET") {
		t.Fatalf("a home's credentials were sent: %s", blob)
	}
	if !fileOf(t, res, ".netrc").Refused || !fileOf(t, res, ".aws/credentials").Refused || fileOf(t, res, "notes.md").Refused {
		t.Fatalf("home %+v", res.Files)
	}
}

func TestGitReviewBigFiles(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"big.txt": reviewLines(4000, "old"), "small.txt": "a\n", "z.txt": "z\n"})
	r.write("big.txt", reviewLines(4000, "new"))
	r.write("small.txt", "b\n")
	r.write("z.txt", "zz\n")
	r.write("huge-new.txt", reviewLines(5000, "fresh"))
	res := r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "big.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 4000 || f.Deleted != 4000 {
		t.Fatalf("big %+v", f)
	}
	if f := fileOf(t, res, "huge-new.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 5000 {
		t.Fatalf("big new %+v", f)
	}
	for _, p := range []string{"small.txt", "z.txt"} {
		if f := fileOf(t, res, p); f.Big || len(f.Hunks) != 1 {
			t.Fatalf("%s %+v", p, f)
		}
	}
	// asked for on its own, it comes
	alone := r.review(proto.ReviewCommit, res.Base.Hash, "big.txt")
	if len(alone.Files) != 1 || alone.Files[0].Big || len(alone.Files[0].Hunks) == 0 {
		t.Fatalf("alone %+v", alone.Files)
	}
	if alone := r.review(proto.ReviewUncommitted, "", "huge-new.txt"); alone.Files[0].Big || len(alone.Files[0].Hunks[0].Lines) != 5000 {
		t.Fatalf("new alone %+v", alone.Files[0].Big)
	}

	// a full page: the files after it come without their hunks, to be asked for
	saved := reviewPage
	t.Cleanup(func() { reviewPage = saved })
	reviewPage = reviewBudget{left: 8, fileBytes: 1 << 20, fileLines: 1 << 20}
	r.write("big.txt", reviewLines(4000, "old"))
	res = r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "small.txt"); f.Big || len(f.Hunks) != 1 {
		t.Fatalf("first on a small page %+v", f)
	}
	if f := fileOf(t, res, "z.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 1 {
		t.Fatalf("after a full page %+v", f)
	}
	if f := fileOf(t, res, "huge-new.txt"); !f.Big {
		t.Fatalf("untracked after a full page %+v", f)
	}
}

func TestGitReviewTypeChange(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"a.txt": "alpha\n", "link": "plain file\n", "z.txt": "zed\n"})
	// a file that became a symlink: the patch has two sections for it, the deletion and then the creation
	if err := os.Remove(filepath.Join(r.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(r.dir, "link")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	r.write("z.txt", "zed changed\n")
	wantLink := [][]string{{"-plain file"}, {"+a.txt", `\ No newline at end of file`}}
	linkHunks := func(f proto.GitReviewFile) [][]string {
		var out [][]string
		for _, h := range f.Hunks {
			out = append(out, h.Lines)
		}
		return out
	}
	res := r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "link"); f.Status != "type_changed" || f.Big || !slices.EqualFunc(linkHunks(f), wantLink, slices.Equal) {
		t.Fatalf("type change %+v", f)
	}
	// the file after it keeps its hunks
	if f := fileOf(t, res, "z.txt"); f.Big || len(f.Hunks) != 1 || !slices.Equal(f.Hunks[0].Lines, []string{"-zed", "+zed changed"}) {
		t.Fatalf("after a type change %+v", f)
	}
	// asked for on its own, it has both halves
	if alone := r.review(proto.ReviewUncommitted, "", "link"); len(alone.Files) != 1 || !slices.EqualFunc(linkHunks(alone.Files[0]), wantLink, slices.Equal) {
		t.Fatalf("alone %+v", alone.Files)
	}

	// both halves count against the one file's share: three lines over a share of two make it Big
	saved := reviewPage
	t.Cleanup(func() { reviewPage = saved })
	reviewPage = reviewBudget{left: 1 << 20, fileBytes: 1 << 20, fileLines: 2}
	res = r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "link"); !f.Big || len(f.Hunks) != 0 {
		t.Fatalf("type change over its share %+v", f)
	}
	if f := fileOf(t, res, "z.txt"); f.Big || len(f.Hunks) != 1 {
		t.Fatalf("after a big type change %+v", f)
	}
}

func TestGitReviewGeneratedAndConflicts(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{".gitattributes": "*.pb.go linguist-generated\n", "api.pb.go": "package api\n", "a.txt": "base\n"})
	r.write("api.pb.go", "package api\n\n// regenerated\n")
	r.write("hand.go", "package api\n")
	res := r.review(proto.ReviewUncommitted, "")
	if !fileOf(t, res, "api.pb.go").Generated || fileOf(t, res, "hand.go").Generated {
		t.Fatalf("generated %+v", res.Files)
	}

	// a conflict: the file with its markers, as modified
	r.git("checkout", "-q", "--", "api.pb.go")
	r.git("switch", "-q", "-c", "side")
	r.write("a.txt", "side\n")
	r.git("commit", "-q", "-am", "Side")
	r.git("switch", "-q", "main")
	r.write("a.txt", "main\n")
	r.git("commit", "-q", "-am", "Main")
	if _, err := git(context.Background(), r.dir, "merge", "-q", "side"); err == nil {
		t.Fatal("the merge did not conflict")
	}
	res = r.review(proto.ReviewUncommitted, "")
	f := fileOf(t, res, "a.txt")
	if f.Status != "modified" || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+<<<<<<< HEAD") {
		t.Fatalf("conflict %+v in %q", f, pathsOf(res))
	}
	if n := strings.Count(strings.Join(pathsOf(res), "\n"), "a.txt"); n != 1 {
		t.Fatalf("a.txt listed %d times", n)
	}
}

func TestGitReviewBranchPair(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"shared.txt": "base\n", "keep.txt": "keep\n"})
	r.git("switch", "-q", "-c", "release")
	r.write("release.txt", "from release\n")
	r.git("add", "release.txt")
	r.git("commit", "-q", "-m", "Release commit")

	r.git("switch", "-q", "-c", "feature")
	r.write("shared.txt", "feature change\n")
	r.write("feat.txt", "new feature\n")
	r.git("add", "shared.txt", "feat.txt")
	r.git("commit", "-q", "-m", "Feature commit")

	// Switch back to main and make an unrelated working-tree edit; branch pair must ignore it.
	r.git("switch", "-q", "main")
	r.write("dirty.txt", "uncommitted on main\n")

	res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:    r.dir,
		Scope:  proto.ReviewBranch,
		Base:   "release",
		Target: "feature",
	})
	if err != nil {
		t.Fatalf("gitReview branch pair: %v", err)
	}
	if res.Base.Ref != "release" {
		t.Fatalf("base ref = %q, want release", res.Base.Ref)
	}
	if res.Target == nil || res.Target.Ref != "feature" || res.Target.Working {
		t.Fatalf("target = %+v, want feature branch target", res.Target)
	}
	wantPaths := []string{"feat.txt", "shared.txt"}
	if got := pathsOf(res); !slices.Equal(got, wantPaths) {
		t.Fatalf("paths = %v, want %v", got, wantPaths)
	}

	if _, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:    r.dir,
		Scope:  proto.ReviewBranch,
		Base:   "release",
		Target: "no-such-branch",
	}); err == nil {
		t.Fatal("expected error for unknown target branch")
	}
}

func TestGitReviewLiveCarry(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"z-tracked.txt": "before\n"})
	r.write("a-carry.txt", "original\n")
	r.git("add", "a-carry.txt")
	base := r.git("commit-tree", r.git("write-tree"), "-p", "HEAD", "-m", "Checkpoint")
	r.git("reset", "-q", "HEAD", "--", "a-carry.txt")
	r.deps.checkpointRefs = func(context.Context, string, string) ([]CheckpointRef, error) {
		return []CheckpointRef{NewCheckpointRef("checkpoint", base, 1)}, nil
	}
	r.write("z-tracked.txt", "after\n")
	for _, body := range []string{"original", "edited"} {
		t.Run(body, func(t *testing.T) {
			r.write("a-carry.txt", body+"\n")
			res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
				Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session", Base: base, Live: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if body == "original" {
				if slices.Contains(pathsOf(res), "a-carry.txt") {
					t.Fatal("unchanged checkpoint file included")
				}
			} else if f := fileOf(t, res, "a-carry.txt"); !f.Untracked || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+edited") {
				t.Fatalf("carry %+v", f)
			}
			if z := fileOf(t, res, "z-tracked.txt"); z.Big || len(z.Hunks) != 1 || !slices.Contains(z.Hunks[0].Lines, "+after") {
				t.Fatalf("tracked %+v", z)
			}
		})
	}
}

func TestGitReviewPatchOrder(t *testing.T) {
	files := map[string]string{"notes b/x.txt": "old\n", "x.txt": "old\n", "z.txt": "old\n"}
	r := newTestReviewRepo(t, files)
	for path := range files {
		r.write(path, path+"\n")
	}
	r.write(".git/order", "z.txt\nx.txt\n")
	r.git("config", "diff.orderFile", ".git/order")
	res := r.review(proto.ReviewUncommitted, "")
	for path := range files {
		if f := fileOf(t, res, path); f.Big || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+"+path) {
			t.Errorf("%s %+v", path, f)
		}
	}
	defer func(saved reviewBudget) { reviewPage = saved }(reviewPage)
	reviewPage.left = len("-old\n+z.txt\n-old\n")
	res = r.review(proto.ReviewUncommitted, "")
	if z := fileOf(t, res, "z.txt"); z.Big || len(z.Hunks) != 1 {
		t.Errorf("first section %+v", z)
	}
	for _, path := range []string{"x.txt", "notes b/x.txt"} {
		if f := fileOf(t, res, path); !f.Big || len(f.Hunks) != 0 {
			t.Errorf("partial or unread section %+v", f)
		}
	}
}

func TestGitReviewUnexpectedSection(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"notes b/x.txt": "old\n", "x.txt": "old\n"})
	r.write("notes b/x.txt", "unexpected\n")
	r.write("x.txt", "expected\n")
	files := []proto.GitReviewFile{{Path: "x.txt", Added: 1, Deleted: 1}}
	page := reviewPage
	if err := r.svc.reviewHunks(context.Background(), r.dir, "HEAD", "", nil, nil, files, &page); err != nil {
		t.Fatal(err)
	}
	if f := files[0]; f.Big || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+expected") {
		t.Fatalf("wrong section %+v", f)
	}
}
