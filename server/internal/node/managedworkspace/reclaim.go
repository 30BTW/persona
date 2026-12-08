package managedworkspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

// ReclaimProblem checks conditions that Git's non-forced removal does not
// fully cover. In particular, an ignored file can still be the user's work.
func ReclaimProblem(ctx context.Context, checkout, common string) string {
	admin, err := ReadGit(ctx, checkout, "rev-parse", "--absolute-git-dir")
	if err != nil || NoLinks(admin) != nil {
		return "inspection_failed"
	}
	for _, dir := range []string{admin, common} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "inspection_failed"
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == "locked" || strings.HasSuffix(name, ".lock") {
				return "worktree_locked"
			}
			switch name {
			case "MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_START", "BISECT_LOG", "sequencer", "gc.pid":
				return "git_operation_in_progress"
			}
		}
	}
	branch, err := ReadGit(ctx, checkout, "symbolic-ref", "HEAD")
	if err != nil {
		return "inspection_failed"
	}
	if _, err = os.Lstat(filepath.Join(common, branch+".lock")); !errors.Is(err, os.ErrNotExist) {
		return "worktree_locked"
	}
	status, err := ReadGit(ctx, checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored", "--ignore-submodules=none")
	if err != nil {
		return "inspection_failed"
	}
	if strings.HasPrefix(status, "!! ") {
		return "worktree_ignored_files"
	}
	if status != "" {
		return "worktree_dirty"
	}
	index, err := ReadGit(ctx, checkout, "ls-files", "-v", "-z")
	if err != nil {
		return "inspection_failed"
	}
	for line := range strings.SplitSeq(index, "\x00") {
		// Skip-worktree and assume-unchanged can make status hide local edits.
		if line != "" && line[0] != 'H' {
			return "worktree_index_unverified"
		}
	}
	return ""
}

// VerifyUpstreamHead intersects fresh remote tips with local Git ancestry.
// A managed store may fetch the advertised tips of the relevant branches
// when they are missing locally.
func VerifyUpstreamHead(ctx context.Context, common, head, listing string, fetch func(...string) (string, error), branches ...string) string {
	contains, err := ReadGit(ctx, common, "for-each-ref", "--format=%(objectname)", "--contains="+head)
	if err != nil {
		return "inspection_failed"
	}
	known := map[string]bool{head: true}
	for oid := range strings.SplitSeq(contains, "\n") {
		known[oid] = true
	}
	defaultRef, _ := ParseAdvertisement(listing, "HEAD")
	var candidates []string
	for line := range strings.SplitSeq(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[1], "refs/heads/") || !repositorywire.FullOID(fields[0]) {
			continue
		}
		if known[fields[0]] {
			return ""
		}
		if fields[1] == defaultRef || slices.Contains(branches, fields[1]) {
			candidates = append(candidates, fields[0])
		}
	}
	if len(candidates) != 0 && fetch != nil {
		// Fetch the advertised commits without changing branch or tracking refs.
		args := []string{"fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-maintenance", "--refmap=", "--", "origin"}
		if _, err := fetch(append(args, candidates...)...); err != nil {
			return "upstream_unavailable"
		}
		for _, oid := range candidates {
			if _, err := ReadGit(ctx, common, "merge-base", "--is-ancestor", head, oid); err == nil {
				return ""
			}
		}
	}
	return "worktree_unmerged"
}
