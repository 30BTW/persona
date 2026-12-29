package sessionops_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/checkpointrewind"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeCheckpointSkipStatusIgnoreAndRepoLimitEndToEnd(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found in PATH: %v", err)
	}
	n := startNode(t, nil)
	// Restore git onto PATH because startNode isolates PATH to an empty temp dir.
	t.Setenv("PATH", filepath.Dir(gitBin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(checkpointrewind.MaxSnapshotBytesEnvVar, "500")

	repo := filepath.Join(os.Getenv("HOME"), "checkpoint-repo")
	if err := os.MkdirAll(filepath.Join(repo, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	readFile := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	writeFile("assets/a.png", strings.Repeat("A", 350))
	writeFile("assets/b.png", strings.Repeat("B", 350))
	writeFile("assets/c.png", strings.Repeat("C", 350))
	writeFile("app.go", "package app // base\n")
	runGit("add", "-A")
	runGit("commit", "-q", "-m", "init")

	h := n.listenTerminal()
	h.configureClaude(claudeID, proto.StatusWorking, repo)
	n.configure()

	listCheckpoints := func() assistantwire.CheckpointsResponse {
		t.Helper()
		got := n.ask(assistantwire.DeviceCheckpointList, claudeID, map[string]any{"cwd": repo})
		if got.result == "" {
			t.Fatalf("checkpoint.list failed: %+v", got)
		}
		var out assistantwire.CheckpointsResponse
		if err := json.Unmarshal([]byte(got.result), &out); err != nil {
			t.Fatalf("decode checkpoint.list: %v (%s)", err, got.result)
		}
		return out
	}

	finishTurn := func() {
		t.Helper()
		h.configureClaude(claudeID, proto.StatusWorking, repo)
		n.must("sessions.list", map[string]any{})
		h.configureClaude(claudeID, proto.StatusDone, repo)
		n.must("sessions.list", map[string]any{})
	}

	// 1. Two consecutive turns exceed the 500-byte env limit -> skipped with non-misleading short-circuit reason surfaced via checkpoint.list.
	finishTurn()
	n.until("first checkpoint skip recorded", func() bool {
		resp := listCheckpoints()
		return resp.LastSkip != nil && resp.LastSkip.Count >= 1
	})
	finishTurn()
	var afterTwo assistantwire.CheckpointsResponse
	n.until("second consecutive checkpoint skip recorded", func() bool {
		afterTwo = listCheckpoints()
		return afterTwo.LastSkip != nil && afterTwo.LastSkip.Count >= 2
	})
	if len(afterTwo.Checkpoints) != 0 {
		t.Fatalf("expected 0 checkpoints while over limit, got %+v", afterTwo.Checkpoints)
	}
	if !strings.Contains(afterTwo.LastSkip.Reason, "snapshot is too large (>= ") ||
		!strings.Contains(afterTwo.LastSkip.Reason, "stopped scanning early") {
		t.Fatalf("LastSkip.Reason = %q, want short-circuit lower-bound diagnostic", afterTwo.LastSkip.Reason)
	}

	// 2. Exclude assets/ via .personaignore -> capture succeeds and clears last_skip.
	writeFile(checkpointrewind.IgnoreFileName, "assets/\n")
	writeFile("app.go", "package app // turn1\n")
	finishTurn()
	var afterIgnore assistantwire.CheckpointsResponse
	n.until("checkpoint turn 1 captured and last_skip cleared", func() bool {
		afterIgnore = listCheckpoints()
		return len(afterIgnore.Checkpoints) == 1 && afterIgnore.LastSkip == nil
	})
	if afterIgnore.Checkpoints[0].Turn != 1 {
		t.Fatalf("turn 1 checkpoint = %+v", afterIgnore.Checkpoints[0])
	}

	// 3. Mutate both app.go and excluded assets, then preview + restore turn 1: excluded assets must stay untouched.
	writeFile("app.go", "package app // turn2\n")
	writeFile("extra.go", "package app // extra\n")
	writeFile("assets/a.png", strings.Repeat("Z", 900))
	writeFile("assets/untracked.png", "keep-untracked-asset\n")

	prevReply := n.ask(assistantwire.DeviceCheckpointPreview, claudeID, map[string]any{"cwd": repo, "turn": 1})
	if prevReply.result == "" {
		t.Fatalf("checkpoint.preview failed: %+v", prevReply)
	}
	var preview assistantwire.CheckpointPreviewResponse
	if err := json.Unmarshal([]byte(prevReply.result), &preview); err != nil {
		t.Fatalf("decode checkpoint.preview: %v", err)
	}
	if strings.Contains(strings.Join(preview.RestoreFiles, ","), "assets/") ||
		strings.Contains(strings.Join(preview.RemoveFiles, ","), "assets/") {
		t.Fatalf("checkpoint.preview included excluded assets: %+v", preview)
	}

	restReply := n.ask(assistantwire.DeviceCheckpointRestore, claudeID, map[string]any{"cwd": repo, "turn": 1})
	if restReply.result == "" {
		t.Fatalf("checkpoint.restore failed: %+v", restReply)
	}
	if got := readFile("app.go"); got != "package app // turn1\n" {
		t.Fatalf("app.go after restore = %q, want turn1", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "extra.go")); !os.IsNotExist(err) {
		t.Fatalf("extra.go still exists after restore: %v", err)
	}
	if got := readFile("assets/a.png"); got != strings.Repeat("Z", 900) {
		t.Fatalf("excluded assets/a.png was overwritten on restore (len=%d)", len(got))
	}
	if got := readFile("assets/untracked.png"); got != "keep-untracked-asset\n" {
		t.Fatalf("excluded assets/untracked.png was deleted or changed on restore: %q", got)
	}

	// 4. Remove .personaignore and raise per-repo git config above the 500-byte env limit -> turn 2 succeeds.
	if err := os.Remove(filepath.Join(repo, checkpointrewind.IgnoreFileName)); err != nil {
		t.Fatal(err)
	}
	runGit("config", checkpointrewind.MaxSnapshotBytesConfigKey, "4K")
	writeFile("app.go", "package app // turn2-config-override\n")
	finishTurn()
	n.until("checkpoint turn 2 captured via per-repo git config override", func() bool {
		resp := listCheckpoints()
		return len(resp.Checkpoints) == 2 && resp.LastSkip == nil
	})
}
