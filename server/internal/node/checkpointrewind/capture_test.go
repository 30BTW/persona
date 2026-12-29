package checkpointrewind

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func gitInTest(ctx context.Context, dir string, env []string, in io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = in
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
}

func TestMeasurePathBytesAndFormatSizeLimitReason(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []struct {
		name string
		size int
	}{{"a.bin", 100}, {"b.bin", 200}, {"c.bin", 5000}} {
		if err := os.WriteFile(filepath.Join(dir, f.name), make([]byte, f.size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Short-circuits after 2 of 3 files (100+200=300 > 150) without reading c.bin.
	total, scanned, totalFiles, truncated, err := MeasurePathBytes(context.Background(), dir, []string{"a.bin", "b.bin", "c.bin"}, 150)
	if err != nil || total != 300 || scanned != 2 || totalFiles != 3 || !truncated {
		t.Fatalf("MeasurePathBytes(short-circuit) = (%d, %d/%d, trunc=%v, %v), want (300, 2/3, true, nil)", total, scanned, totalFiles, truncated, err)
	}
	msg := FormatSizeLimitReason("snapshot", total, 150, scanned, totalFiles, truncated)
	for _, want := range []string{
		"snapshot is too large",
		">= 300 > 150 bytes",
		"stopped scanning early after 2/3 files",
		IgnoreFileName,
		MaxSnapshotBytesConfigKey,
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("FormatSizeLimitReason(truncated) = %q, missing %q", msg, want)
		}
	}

	// Exact count when the last file pushes total over limit (no remaining files skipped).
	total, scanned, totalFiles, truncated, err = MeasurePathBytes(context.Background(), dir, []string{"a.bin", "b.bin"}, 150)
	if err != nil || total != 300 || scanned != 2 || totalFiles != 2 || truncated {
		t.Fatalf("MeasurePathBytes(exact) = (%d, %d/%d, trunc=%v, %v), want (300, 2/2, false, nil)", total, scanned, totalFiles, truncated, err)
	}
	exactMsg := FormatSizeLimitReason("snapshot", total, 150, scanned, totalFiles, truncated)
	if !strings.Contains(exactMsg, "snapshot is too large (300 > 150 bytes") || strings.Contains(exactMsg, ">=") || strings.Contains(exactMsg, "stopped scanning early") {
		t.Fatalf("FormatSizeLimitReason(exact) = %q, want exact byte count without early-stop qualifier", exactMsg)
	}

	// Changed-content diagnostics preserve their contract prefix and mark early-stop too.
	changedTrunc := FormatSizeLimitReason("changed", 300, 150, 2, 5, true)
	if !strings.Contains(changedTrunc, "changed content is too large (>= 300 > 150 bytes, stopped scanning early after 2/5 files)") {
		t.Fatalf("FormatSizeLimitReason(changed, truncated) = %q", changedTrunc)
	}
	changedExact := FormatSizeLimitReason("changed", 300, 150, 2, 2, false)
	if changedExact != "changed content is too large (300 > 150 bytes)" {
		t.Fatalf("FormatSizeLimitReason(changed, exact) = %q", changedExact)
	}

	// Empty paths, missing files, and directories are ignored safely.
	total, scanned, totalFiles, truncated, err = MeasurePathBytes(context.Background(), dir, []string{"", "missing.bin", "subdir", "a.bin", ""}, 500)
	if err != nil || total != 100 || scanned != 3 || totalFiles != 3 || truncated {
		t.Fatalf("MeasurePathBytes(mixed) = (%d, %d/%d, trunc=%v, %v), want (100, 3/3, false, nil)", total, scanned, totalFiles, truncated, err)
	}
}

func TestParseByteSizeAndResolveMaxSnapshotBytes(t *testing.T) {
	valid := []struct {
		raw  string
		want int64
	}{
		{"1", 1},
		{"536870912", 536870912},
		{"512B", 512},
		{"64k", 64 << 10},
		{"64KiB", 64 << 10},
		{"64KB", 64000},
		{"512m", 512 << 20},
		{"512 MiB", 512 << 20},
		{"500MB", 500_000_000},
		{"1G", 1 << 30},
		{"2GiB", 2 << 30},
		{"1GB", 1_000_000_000},
	}
	for _, tc := range valid {
		got, err := ParseByteSize(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("ParseByteSize(%q) = (%d, %v), want (%d, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "   ", "0", "-10", "abc", "12.5M", "10TB", "9999999999999999999G"} {
		if got, err := ParseByteSize(bad); err == nil {
			t.Errorf("ParseByteSize(%q) = %d, want error", bad, got)
		}
	}

	dir, port := newRepo(t)
	ctx := context.Background()
	const fallback int64 = 250 << 20

	// Default fallback when nothing is configured.
	t.Setenv(MaxSnapshotBytesEnvVar, "")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != fallback || warn != "" {
		t.Fatalf("default = (%d, %q), want (%d, \"\")", got, warn, fallback)
	}

	// Environment variable overrides fallback.
	t.Setenv(MaxSnapshotBytesEnvVar, "400M")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != 400<<20 || warn != "" {
		t.Fatalf("env override = (%d, %q), want (%d, \"\")", got, warn, 400<<20)
	}

	// Per-repo git config overrides environment variable.
	mustGit(t, port, "config", MaxSnapshotBytesConfigKey, "512MiB")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != 512<<20 || warn != "" {
		t.Fatalf("git config override = (%d, %q), want (%d, \"\")", got, warn, 512<<20)
	}

	// Explicit limit (e.g. test injection) takes highest precedence.
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 1234, fallback); got != 1234 || warn != "" {
		t.Fatalf("explicit override = (%d, %q), want (1234, \"\")", got, warn)
	}

	// Values above MaxConfigurableSnapshotBytes (2 GiB) are clamped to prevent OOM.
	mustGit(t, port, "config", MaxSnapshotBytesConfigKey, "10G")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != MaxConfigurableSnapshotBytes || !strings.Contains(warn, "clamping") {
		t.Fatalf("clamped git config = (%d, %q), want (%d, clamping warning)", got, warn, MaxConfigurableSnapshotBytes)
	}

	// Invalid git config warns and falls back cleanly to valid env var.
	mustGit(t, port, "config", MaxSnapshotBytesConfigKey, "-50M")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != 400<<20 || !strings.Contains(warn, "ignoring invalid") {
		t.Fatalf("invalid git config fallback to env = (%d, %q), want (%d, warning)", got, warn, 400<<20)
	}

	// Invalid git config and invalid env fall back to default.
	t.Setenv(MaxSnapshotBytesEnvVar, "not-a-size")
	if got, warn := ResolveMaxSnapshotBytes(ctx, port.Git, dir, 0, fallback); got != fallback || !strings.Contains(warn, MaxSnapshotBytesConfigKey) || !strings.Contains(warn, MaxSnapshotBytesEnvVar) {
		t.Fatalf("both invalid = (%d, %q), want (%d, both warnings)", got, warn, fallback)
	}
}

func TestRepoIgnoreFileSafetyAndFiltering(t *testing.T) {
	dir := t.TempDir()
	if got := RepoIgnoreFile(dir); got != "" {
		t.Fatalf("absent ignore file = %q, want empty", got)
	}

	ignorePath := filepath.Join(dir, IgnoreFileName)
	if err := os.WriteFile(ignorePath, []byte("# comment only\n  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoIgnoreFile(dir); got != "" {
		t.Fatalf("comments-only ignore file = %q, want empty", got)
	}

	if err := os.WriteFile(ignorePath, make([]byte, maxIgnoreFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoIgnoreFile(dir); got != "" {
		t.Fatalf("oversized ignore file = %q, want empty", got)
	}

	if err := os.Remove(ignorePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ignorePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := RepoIgnoreFile(dir); got != "" {
		t.Fatalf("directory ignore path = %q, want empty", got)
	}
	if err := os.Remove(ignorePath); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("assets/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, ignorePath); err != nil {
			t.Fatal(err)
		}
		if got := RepoIgnoreFile(dir); got != "" {
			t.Fatalf("symlink ignore file = %q, want empty", got)
		}
		if err := os.Remove(ignorePath); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(ignorePath, []byte("# ignore media\nassets/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := RepoIgnoreFile(dir); got != ignorePath {
		t.Fatalf("valid ignore file = %q, want %q", got, ignorePath)
	}
}

func captureWithPlan(t *testing.T, port repoPort, dir string, maxSnapshot, maxChanged int64) (string, string) {
	t.Helper()
	ctx := context.Background()
	gitDir := filepath.Join(dir, ".git")
	headOut, _ := port.Git(ctx, dir, nil, "rev-parse", "--verify", "-q", "HEAD")
	head := strings.TrimSpace(headOut)
	plan, skipReason, err := PlanCapture(ctx, port.Git, gitInTest, dir, gitDir, head, 15000, 50000, maxSnapshot, maxChanged)
	if err != nil {
		t.Fatalf("PlanCapture: %v", err)
	}
	if skipReason != "" {
		return "", skipReason
	}
	idx, err := SeedIndex(gitDir)
	if err != nil {
		t.Fatalf("SeedIndex: %v", err)
	}
	defer func() { _ = os.Remove(idx); _ = os.Remove(idx + ".lock") }()
	env := []string{"GIT_INDEX_FILE=" + idx}
	if err := StageCapture(ctx, port.Git, gitInTest, dir, env, head, plan); err != nil {
		t.Fatalf("StageCapture: %v", err)
	}
	tree, err := port.Git(ctx, dir, env, "write-tree")
	if err != nil {
		t.Fatalf("write-tree: %v", err)
	}
	args := []string{"commit-tree", strings.TrimSpace(tree), "-m", "checkpoint"}
	if head != "" {
		args = append(args, "-p", head)
	}
	commit, err := port.Git(ctx, dir, nil, args...)
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	return strings.TrimSpace(commit), ""
}

func TestPlanAndStageCaptureWithPersonaIgnore(t *testing.T) {
	t.Run("excludes tracked and untracked large assets and keeps diff-tree clean against HEAD", func(t *testing.T) {
		dir, port := newRepo(t)
		if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "src", "[id]"), 0o755); err != nil {
			t.Fatal(err)
		}
		port.write(".gitignore", "ignored_tracked.txt\n")
		port.write("assets/img1.png", strings.Repeat("A", 400))
		port.write("assets/img2.png", strings.Repeat("B", 400))
		port.write("assets/removed.png", strings.Repeat("R", 400))
		port.write("assets/manifest.json", `{"v":1}`+"\n")
		port.write("src/[id]/page.tsx", "export const v = 1;\n")
		port.write("ignored_tracked.txt", "tracked-v1\n")
		mustGit(t, port, "add", "-A")
		mustGit(t, port, "add", "-f", "ignored_tracked.txt")
		mustGit(t, port, "commit", "-q", "-m", "init")

		// Without .personaignore, snapshot exceeds 500 bytes and short-circuits with an explicit lower-bound diagnostic.
		if commit, skip := captureWithPlan(t, port, dir, 500, 500); commit != "" || !strings.Contains(skip, "snapshot is too large (>= ") || !strings.Contains(skip, "stopped scanning early") {
			t.Fatalf("without ignore: commit=%q skip=%q, want short-circuit snapshot skip", commit, skip)
		}

		// Add .personaignore excluding assets/* except assets/manifest.json.
		port.write(IgnoreFileName, "# static media\nassets/*\n!assets/manifest.json\n")
		// Mutate excluded paths in every Git state: unstaged edit, staged edit, staged new, staged delete, untracked new, rm --cached + dirty disk.
		port.write("assets/img1.png", strings.Repeat("X", 900))
		port.write("assets/img2.png", strings.Repeat("Y", 900))
		mustGit(t, port, "add", "assets/img2.png")
		port.write("assets/staged_new.png", strings.Repeat("S", 900))
		mustGit(t, port, "add", "assets/staged_new.png")
		mustGit(t, port, "rm", "--cached", "-q", "assets/removed.png")
		port.write("assets/removed.png", strings.Repeat("D", 900))
		port.write("assets/untracked.png", strings.Repeat("U", 900))

		// Mutate non-excluded paths (including negated asset, [id] bracket path, and tracked-gitignored file).
		port.write("assets/manifest.json", `{"v":2}`+"\n")
		port.write("src/[id]/page.tsx", "export const v = 2;\n")
		port.write("ignored_tracked.txt", "tracked-v2\n")

		indexBefore, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}

		commit, skip := captureWithPlan(t, port, dir, 500, 500)
		if skip != "" || commit == "" {
			t.Fatalf("with .personaignore: commit=%q skip=%q, want captured commit", commit, skip)
		}

		// Real index must stay untouched.
		indexAfter, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(indexBefore, indexAfter) {
			t.Fatal("StageCapture modified the real repository index")
		}

		// diff-tree against HEAD must list only the non-excluded changes + .personaignore, zero excluded assets.
		diff := strings.TrimSpace(mustGit(t, port, "diff-tree", "--no-commit-id", "--name-status", "-r", commit))
		for _, want := range []string{
			"A\t.personaignore",
			"M\tassets/manifest.json",
			"M\tignored_tracked.txt",
			"M\tsrc/[id]/page.tsx",
		} {
			if !strings.Contains(diff, want) {
				t.Fatalf("diff-tree missing %q:\n%s", want, diff)
			}
		}
		for _, forbid := range []string{"assets/img1.png", "assets/img2.png", "assets/removed.png", "assets/staged_new.png", "assets/untracked.png"} {
			if strings.Contains(diff, forbid) {
				t.Fatalf("diff-tree unexpectedly included excluded path %q:\n%s", forbid, diff)
			}
		}

		// Tracked excluded paths retain HEAD's blob; staged-new/untracked excluded paths are absent from the snapshot tree.
		if got := mustGit(t, port, "show", commit+":assets/img1.png"); got != strings.Repeat("A", 400) {
			t.Fatalf("snapshot assets/img1.png len=%d, want HEAD's 400 A's", len(got))
		}
		if got := mustGit(t, port, "show", commit+":assets/img2.png"); got != strings.Repeat("B", 400) {
			t.Fatalf("snapshot assets/img2.png len=%d, want HEAD's 400 B's", len(got))
		}
		if got := mustGit(t, port, "show", commit+":assets/removed.png"); got != strings.Repeat("R", 400) {
			t.Fatalf("snapshot assets/removed.png len=%d, want HEAD's 400 R's", len(got))
		}
		tree := mustGit(t, port, "ls-tree", "-r", "--name-only", commit)
		if strings.Contains(tree, "assets/staged_new.png") || strings.Contains(tree, "assets/untracked.png") {
			t.Fatalf("untracked/staged-new excluded asset entered snapshot tree:\n%s", tree)
		}
	})

	t.Run("unborn HEAD excludes staged and untracked ignored paths cleanly", func(t *testing.T) {
		dir, port := newRepo(t)
		if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		port.write(IgnoreFileName, "assets/\n")
		port.write("assets/huge_staged.png", strings.Repeat("H", 1000))
		port.write("assets/huge_untracked.png", strings.Repeat("U", 1000))
		port.write("main.go", "package main\n")
		mustGit(t, port, "add", "assets/huge_staged.png", "main.go")

		commit, skip := captureWithPlan(t, port, dir, 300, 300)
		if skip != "" || commit == "" {
			t.Fatalf("unborn capture with .personaignore: commit=%q skip=%q, want success", commit, skip)
		}
		tree := mustGit(t, port, "ls-tree", "-r", "--name-only", commit)
		if !strings.Contains(tree, "main.go") || strings.Contains(tree, "assets/") {
			t.Fatalf("unborn snapshot tree = %q, want main.go without assets/", tree)
		}
	})
}

func TestSkipTrackerConcurrencyAndThrottling(t *testing.T) {
	var tracker SkipTracker
	tracker.maxKeep = 3
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// Log milestones: 1, 10, 50, 100, 200.
	var logged []int
	for i := 1; i <= 200; i++ {
		count, shouldLog := tracker.RecordSkip("sess-1", "snapshot is too large (>= 300 > 150 bytes)", base.Add(time.Duration(i)*time.Second))
		if count != i {
			t.Fatalf("iteration %d: count=%d", i, count)
		}
		if shouldLog {
			logged = append(logged, i)
		}
	}
	wantLogged := []int{1, 10, 50, 100, 200}
	if len(logged) != len(wantLogged) {
		t.Fatalf("logged iterations = %v, want %v", logged, wantLogged)
	}
	for i := range wantLogged {
		if logged[i] != wantLogged[i] {
			t.Fatalf("logged iterations = %v, want %v", logged, wantLogged)
		}
	}

	// Changing the skip reason logs immediately while continuing the consecutive count.
	count, shouldLog := tracker.RecordSkip("sess-1", "timed out", base.Add(201*time.Second))
	if count != 201 || !shouldLog {
		t.Fatalf("changed reason = (%d, %v), want (201, true)", count, shouldLog)
	}
	last, ok := tracker.Last("sess-1")
	if !ok || last.Count != 201 || last.Reason != "timed out" {
		t.Fatalf("Last(sess-1) = (%+v, %v)", last, ok)
	}

	// Eviction keeps the tracker bounded at maxKeep (3).
	tracker.RecordSkip("sess-2", "r2", base.Add(300*time.Second))
	tracker.RecordSkip("sess-3", "r3", base.Add(301*time.Second))
	tracker.RecordSkip("sess-4", "r4", base.Add(302*time.Second)) // evicts oldest (sess-1)
	if _, ok := tracker.Last("sess-1"); ok {
		t.Fatal("expected oldest session sess-1 to be evicted when capacity exceeded")
	}

	// Clear drops the record.
	tracker.Clear("sess-2")
	if _, ok := tracker.Last("sess-2"); ok {
		t.Fatal("expected cleared session sess-2 to be absent")
	}

	// Concurrent safety under -race.
	var conc SkipTracker
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := "s-" + itoa(int64(id%3))
			for i := range 40 {
				conc.RecordSkip(key, "snapshot is too large", base.Add(time.Duration(i)*time.Second))
				_, _ = conc.Last(key)
				if i%13 == 0 {
					conc.Clear(key)
				}
			}
		}(g)
	}
	wg.Wait()
}
