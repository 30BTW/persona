package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readCheckpointTestFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCheckpointListAndRestore(t *testing.T) {
	r := newReviewRepo(t, map[string]string{
		"a.txt":      "one\n",
		".gitignore": "ignored.txt\n",
	})
	r.write("a.txt", "one\ntwo\n")
	r.write("new.txt", "new at turn one\n")
	r.write("ignored.txt", "ignored\n")
	first, err := r.node.captureCheckpoint(context.Background(), r.dir, "session-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	// The second turn changes both a tracked and a captured-untracked file.
	r.write("a.txt", "one\ntwo\nthree\n")
	r.write("new.txt", "new at turn two\n")
	second, err := r.node.captureCheckpoint(context.Background(), r.dir, "session-1", 2)
	if err != nil {
		t.Fatal(err)
	}

	points, err := r.node.listCheckpoints(context.Background(), "session-1", r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].Turn != 1 || points[1].Turn != 2 || points[0].Hash != first.Hash || points[1].Hash != second.Hash {
		t.Fatalf("checkpoints = %+v, want turns 1 and 2 with their hashes", points)
	}
	if points[0].Changed == 0 || points[0].CreatedAt.IsZero() {
		t.Fatalf("checkpoint one = %+v, want its changed count and time", points[0])
	}

	// What the user has now: one turn past the second, with edits, a new file and a deletion.
	gitDir := strings.TrimSpace(r.git("rev-parse", "--absolute-git-dir"))
	indexBefore, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	headBefore := r.git("rev-parse", "HEAD")
	refsBefore := r.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/stash")
	r.write("a.txt", "local edit\n")
	r.write("new.txt", "local untracked edit\n")
	r.write("later.txt", "created after the checkpoint\n")
	if err := os.Remove(filepath.Join(r.dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	r.write("new.txt", "recreated after removal\n")

	res, err := r.node.restoreCheckpoint(context.Background(), "session-1", 1, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored == 0 || res.BackupRef == "" || res.BackupHash == "" {
		t.Fatalf("restore = %+v, want restored files and a backup", res)
	}
	if got := readCheckpointTestFile(t, r.dir, "a.txt"); got != "one\ntwo\n" {
		t.Fatalf("a.txt after restore = %q, want turn one's", got)
	}
	if got := readCheckpointTestFile(t, r.dir, "new.txt"); got != "new at turn one\n" {
		t.Fatalf("new.txt after restore = %q, want turn one's untracked content", got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "later.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later.txt still exists: %v", err)
	}
	if got := readCheckpointTestFile(t, r.dir, "ignored.txt"); got != "ignored\n" {
		t.Fatalf("ignored.txt = %q, want the ignored file untouched", got)
	}

	// HEAD, branches and the real index are exactly what they were: only the working tree moved.
	if got := r.git("rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("HEAD moved to %s, want %s", got, headBefore)
	}
	if got := r.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/stash"); got != refsBefore {
		t.Fatalf("branches/tags/stash = %q, want %q", got, refsBefore)
	}
	indexAfter, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	if string(indexAfter) != string(indexBefore) {
		t.Fatal("the real index changed during restore")
	}

	// The safety snapshot is the before-state, so the restore can itself be undone.
	if got := strings.TrimSpace(r.git("show", res.BackupRef+":a.txt")); got != "local edit" {
		t.Fatalf("backup a.txt = %q, want the pre-restore edit", got)
	}
	if got := strings.TrimSpace(r.git("show", res.BackupRef+":later.txt")); got != "created after the checkpoint" {
		t.Fatalf("backup later.txt = %q, want the file created after the checkpoint", got)
	}

	// The safety ref is not a turn, so it is not offered as a rewind target.
	points, err = r.node.listCheckpoints(context.Background(), "session-1", r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 {
		t.Fatalf("checkpoints after restore = %+v, want the two turns only", points)
	}
}

func TestCheckpointRestoreMissingChangesNothing(t *testing.T) {
	r := newReviewRepo(t, map[string]string{"a.txt": "one\n"})
	r.write("a.txt", "local\n")
	before := worktreeDigest(t, r.dir)
	if _, err := r.node.restoreCheckpoint(context.Background(), "session-1", 7, r.dir); err == nil {
		t.Fatal("restoring a turn that was never captured succeeded")
	}
	if after := worktreeDigest(t, r.dir); after != before {
		t.Fatal("a refused restore changed the working tree")
	}
	if refs := checkpointRefsNow(t, r, "session-1"); len(refs) != 0 {
		t.Fatalf("a refused restore wrote refs: %+v", refs)
	}
}

func TestCheckpointRestoreIsAtomicForConversationOrder(t *testing.T) {
	// The hub rewinds the conversation first and only then asks for this. A restore that cannot start must say so
	// before writing a backup, which the missing-turn test above holds; here a live capture must restore the exact
	// turn even when another turn was captured since.
	r := newReviewRepo(t, map[string]string{"a.txt": "one\n"})
	r.write("a.txt", "turn one\n")
	if _, err := r.node.captureCheckpoint(context.Background(), r.dir, "session-1", 1); err != nil {
		t.Fatal(err)
	}
	r.write("a.txt", "turn two\n")
	if _, err := r.node.captureCheckpoint(context.Background(), r.dir, "session-1", 2); err != nil {
		t.Fatal(err)
	}
	r.write("a.txt", "turn three\n")
	res, err := r.node.restoreCheckpoint(context.Background(), "session-1", 1, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Turn != 1 || res.Restored != 1 {
		t.Fatalf("restore = %+v, want turn 1 with one restored file", res)
	}
	if got := readCheckpointTestFile(t, r.dir, "a.txt"); got != "turn one\n" {
		t.Fatalf("a.txt = %q, want turn one's content", got)
	}
}
