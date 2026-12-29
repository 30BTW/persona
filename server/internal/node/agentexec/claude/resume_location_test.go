package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func testProjectName(dir string) string {
	return strings.NewReplacer("/", "-", "\\", "-", ":", "-", "_", "-", ".", "-").Replace(filepath.Clean(dir))
}

func testSamePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, ea := filepath.EvalSymlinks(a)
	rb, eb := filepath.EvalSymlinks(b)
	if ea == nil && eb == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func writeTestTranscript(t *testing.T, profile, cwd, id string) string {
	t.Helper()
	dir := filepath.Join(profile, "projects", testProjectName(cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveResumeDriftedCwdAndNonDefaultProfile(t *testing.T) {
	home := t.TempDir()
	startDir := filepath.Join(home, "start-proj")
	driftedDir := filepath.Join(home, "drifted-proj")
	for _, d := range []string{startDir, driftedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	customProfile := filepath.Join(home, ".claude-qwen4")
	otherProfile := filepath.Join(home, ".claude-other")
	defaultProfile := filepath.Join(home, ".claude")

	launchers := []proto.Launcher{
		{Name: "claude"},
		{Name: "claude-other", ConfigDir: otherProfile},
		{Name: "codex-other", Agent: "codex", ConfigDir: otherProfile},
	}
	pinsOther := func(launcher, profile string) bool {
		return LauncherPinsOtherProfile(launcher, profile, home, "", false, false, launchers, testSamePath)
	}
	readMeta := func(string) (string, string, string, bool) {
		return startDir, driftedDir, "title", true
	}

	// Non-default profile + drifted cwd resolves both original project dir and profile.
	pCustom := writeTestTranscript(t, customProfile, startDir, "sess-1")
	cwd, cfgDir := ResolveResume(pCustom, pCustom, home, "claude", driftedDir, "", false, readMeta, pinsOther, testProjectName, testSamePath)
	if cwd != startDir {
		t.Errorf("cwd = %q, want %q", cwd, startDir)
	}
	if cfgDir != customProfile {
		t.Errorf("configDir = %q, want %q", cfgDir, customProfile)
	}

	// Default ~/.claude resolves drifted cwd, but leaves configDir empty.
	pDefault := writeTestTranscript(t, defaultProfile, startDir, "sess-2")
	cwd, cfgDir = ResolveResume(pDefault, pDefault, home, "claude", driftedDir, "", false, readMeta, pinsOther, testProjectName, testSamePath)
	if cwd != startDir {
		t.Errorf("default profile cwd = %q, want %q", cwd, startDir)
	}
	if cfgDir != "" {
		t.Errorf("default profile configDir = %q, want empty", cfgDir)
	}

	// Assistant sessions never adopt non-default profile from transcript.
	_, cfgDir = ResolveResume(pCustom, pCustom, home, "claude", driftedDir, "", true, readMeta, pinsOther, testProjectName, testSamePath)
	if cfgDir != "" {
		t.Errorf("assistant configDir = %q, want empty", cfgDir)
	}

	// Switching launcher in fillResume keeps customProfile unless the new launcher pins a different profile.
	if got := agentexec.KeepConfigDirOnSwitch("local-qwen4", "claude", "", customProfile, pinsOther); got != customProfile {
		t.Errorf("KeepConfigDirOnSwitch(local-qwen4) = %q, want %q", got, customProfile)
	}
	if got := agentexec.KeepConfigDirOnSwitch("claude-other", "claude", "", customProfile, pinsOther); got != "" {
		t.Errorf("KeepConfigDirOnSwitch(claude-other) = %q, want empty", got)
	}
	// A managed launcher pinning a different CLAUDE_CONFIG_DIR counts as conflicting.
	if !LauncherPinsOtherProfile("managed-other", customProfile, home, otherProfile, true, true, nil, testSamePath) {
		t.Errorf("managed launcher with conflicting CLAUDE_CONFIG_DIR should pin other profile")
	}
	if LauncherPinsOtherProfile("managed-same", customProfile, home, customProfile, true, true, nil, testSamePath) {
		t.Errorf("managed launcher with same CLAUDE_CONFIG_DIR should not conflict")
	}
	if LauncherPinsOtherProfile("managed-none", customProfile, home, "", true, false, nil, testSamePath) {
		t.Errorf("managed launcher without CLAUDE_CONFIG_DIR should not conflict")
	}
}

func TestDriftResumeInfo(t *testing.T) {
	home := t.TempDir()
	startDir := filepath.Join(home, "start-proj")
	driftedDir := filepath.Join(home, "drifted-proj")
	for _, d := range []string{startDir, driftedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	customProfile := filepath.Join(home, ".claude-qwen4")
	p := writeTestTranscript(t, customProfile, startDir, "sess-drift")
	readMeta := func(string) (string, string, string, bool) {
		return startDir, driftedDir, "", true
	}

	// Matching paneCwd needs profile but no cd target.
	cfgDir, resumeCwd := DriftResumeInfo(p, home, "claude", startDir, startDir, false, readMeta, nil, testProjectName, testSamePath)
	if cfgDir != customProfile || resumeCwd != "" {
		t.Errorf("non-drifted = (%q, %q), want (%q, empty)", cfgDir, resumeCwd, customProfile)
	}

	// Drifted paneCwd returns both profile and cd target.
	cfgDir, resumeCwd = DriftResumeInfo(p, home, "claude", startDir, driftedDir, false, readMeta, nil, testProjectName, testSamePath)
	if cfgDir != customProfile || resumeCwd != startDir {
		t.Errorf("drifted = (%q, %q), want (%q, %q)", cfgDir, resumeCwd, customProfile, startDir)
	}

	// Symlink to startDir is treated as the same directory (no unnecessary cd prefix).
	linkDir := filepath.Join(home, "start-link")
	if err := os.Symlink(startDir, linkDir); err == nil {
		_, resumeCwd = DriftResumeInfo(p, home, "claude", startDir, linkDir, false, readMeta, nil, testProjectName, testSamePath)
		if resumeCwd != "" {
			t.Errorf("symlinked paneCwd returned resumeCwd = %q, want empty", resumeCwd)
		}
	}
}
