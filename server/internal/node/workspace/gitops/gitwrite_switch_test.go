package gitops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestGitSwitchRemoteExactMatchingAndHeadRejection(t *testing.T) {
	f := newTestPullFixture(t)
	ctx := context.Background()

	runTestGit(t, f.seed, "switch", "-q", "-c", "feature/sub")
	f.commit(t, f.seed, "app.txt", "sub branch\n")
	runTestGit(t, f.seed, "push", "-q", "origin", "feature/sub")
	runTestGit(t, f.local, "fetch", "-q")

	// Switching to a nonexistent prefix ("feature" or "feature/") must not match origin/feature/sub.
	for _, missing := range []string{"feature", "feature/", "sub"} {
		if _, err := f.svc.GitSwitch(ctx, f.local, missing, false, ""); err == nil {
			t.Fatalf("GitSwitch(%q) unexpectedly succeeded; branch=%q", missing, runTestGit(t, f.local, "branch", "--show-current"))
		} else if code, _ := gitCodeOf(t, err); code != GitCodeNoBranch {
			t.Fatalf("GitSwitch(%q) code = %q, want %q (err=%v)", missing, code, GitCodeNoBranch, err)
		}
	}

	// Switching to "HEAD" must not resolve origin/HEAD and fail with git_failed.
	if _, err := f.svc.GitSwitch(ctx, f.local, "HEAD", false, ""); err == nil {
		t.Fatalf("GitSwitch(\"HEAD\") unexpectedly succeeded")
	} else if code, _ := gitCodeOf(t, err); code != GitCodeNoBranch {
		t.Fatalf("HEAD switch code = %q, want %q (err=%v)", code, GitCodeNoBranch, err)
	}

	// Exact remote branch name must still switch and track origin/feature/sub.
	res, err := f.svc.GitSwitch(ctx, f.local, "feature/sub", false, "")
	if err != nil {
		t.Fatalf("GitSwitch(\"feature/sub\") failed: %v", err)
	}
	if res.Status.Branch != "feature/sub" || res.Status.Upstream != "origin/feature/sub" {
		t.Fatalf("branch=%q upstream=%q, want feature/sub tracking origin/feature/sub", res.Status.Branch, res.Status.Upstream)
	}
}

func TestGitSwitchResolvesLocalBranchOverSameNamedTag(t *testing.T) {
	f := newTestPullFixture(t)
	ctx := context.Background()

	// Tag "release" points at an older commit with different app.txt, while local branch "release"
	// points at the same commit as main (so switching with a dirty app.txt has no conflict).
	runTestGit(t, f.local, "tag", "release")
	f.commit(t, f.local, "app.txt", "second\n")
	runTestGit(t, f.local, "branch", "release")

	if err := os.WriteFile(filepath.Join(f.local, "app.txt"), []byte("uncommitted edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.GitSwitch(ctx, f.local, "release", false, "")
	if err != nil {
		t.Fatalf("GitSwitch(\"release\") falsely conflicted against same-named tag: %v", err)
	}
	if res.Status.Branch != "release" {
		t.Fatalf("branch = %q, want release", res.Status.Branch)
	}
	if got, _ := os.ReadFile(filepath.Join(f.local, "app.txt")); string(got) != "uncommitted edit\n" {
		t.Fatalf("dirty file lost: %q", string(got))
	}
}

func TestGitSwitchRejectsRangeInFrom(t *testing.T) {
	f := newTestPullFixture(t)
	ctx := context.Background()

	_, err := f.svc.GitSwitch(ctx, f.local, "topic", true, "main..HEAD")
	if err == nil {
		t.Fatal("GitSwitch accepted revision range in from")
	}
	if code, _ := gitCodeOf(t, err); code != GitCodeNoBranch {
		t.Fatalf("code = %q, want %q", code, GitCodeNoBranch)
	}
	if !strings.Contains(err.Error(), "not a valid branch") {
		t.Fatalf("err = %q, want validation error for range in from", err.Error())
	}
}

func TestRapidMatchRemoteBranchRefExactOnly(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		remote := rapid.SampledFrom([]string{"origin", "upstream", "team/origin"}).Draw(t, "remote")
		prefix := rapid.SampledFrom([]string{"feat", "fix", "release", "topic"}).Draw(t, "prefix")
		child := rapid.SampledFrom([]string{"sub", "v1", "api"}).Draw(t, "child")
		nestedRef := "refs/remotes/" + remote + "/" + prefix + "/" + child
		headRef := "refs/remotes/" + remote + "/HEAD"

		// Prefix and suffix names must never match a nested remote ref.
		if got := matchRemoteBranchRef([]string{nestedRef, headRef}, []string{remote}, prefix); got != "" {
			t.Fatalf("prefix %q falsely matched %q", prefix, got)
		}
		if got := matchRemoteBranchRef([]string{nestedRef, headRef}, []string{remote}, child); got != "" {
			t.Fatalf("suffix %q falsely matched %q", child, got)
		}
		if got := matchRemoteBranchRef([]string{nestedRef, headRef}, []string{remote}, "HEAD"); got != "" {
			t.Fatalf("HEAD falsely matched %q", got)
		}
		// Exact full branch name matches exactly.
		if got := matchRemoteBranchRef([]string{headRef, nestedRef}, []string{remote}, prefix+"/"+child); got != nestedRef {
			t.Fatalf("exact match = %q, want %q", got, nestedRef)
		}
	})
}
