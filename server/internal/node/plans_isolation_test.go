package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// X10: plan isolation writes a per-session plans directory under the cwd and a merged settings file whose
// plansDirectory is relative to the project root; an existing settings object is preserved.
func TestPrepareClaudePlansIsolation(t *testing.T) {
	cwd := t.TempDir()
	nodeDir := t.TempDir()
	const id = "session-abc123"

	// An existing launch settings file with env/hooks keys must be merged, not replaced.
	existing := filepath.Join(nodeDir, "existing-settings.json")
	if err := os.WriteFile(existing, []byte(`{"env":{"FOO":"bar"},"hooks":{"x":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	settingsPath, plansDir, err := prepareClaudePlansIsolation(nodeDir, cwd, id, existing)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if settingsPath != claudePlanSettingsPath(nodeDir, id) {
		t.Fatalf("settings path = %q", settingsPath)
	}
	wantPlansDir := filepath.Join(cwd, ".persona", "plans", id)
	if plansDir != wantPlansDir {
		t.Fatalf("plans dir = %q, want %q", plansDir, wantPlansDir)
	}
	if info, err := os.Stat(plansDir); err != nil || !info.IsDir() {
		t.Fatalf("plans dir not created: %v", err)
	}

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatalf("settings JSON invalid: %v (%s)", err, raw)
	}
	if got := merged["plansDirectory"]; got != ".persona/plans/"+id {
		t.Fatalf("plansDirectory = %v, want relative .persona/plans/%s", got, id)
	}
	env, _ := merged["env"].(map[string]any)
	if env["FOO"] != "bar" {
		t.Fatalf("existing settings were not merged: %s", raw)
	}
	// The original shared settings file is untouched.
	if rawExisting, _ := os.ReadFile(existing); !strings.Contains(string(rawExisting), `"FOO"`) {
		t.Fatal("the original settings file must not be modified")
	}

	// The settings value is a relative path with forward slashes even on a Windows-style join.
	if strings.Contains(merged["plansDirectory"].(string), string(filepath.Separator)) && filepath.Separator != '/' {
		t.Fatalf("plansDirectory must use slashes: %v", merged["plansDirectory"])
	}
}

// Cleanup removes only the closed session's plan directory and settings file; a sibling active session survives.
func TestRemoveClaudePlansIsolationPrecise(t *testing.T) {
	cwd := t.TempDir()
	nodeDir := t.TempDir()
	closedID, activeID := "closed-session", "active-session"

	closedSettings, closedPlans, err := prepareClaudePlansIsolation(nodeDir, cwd, closedID, "")
	if err != nil {
		t.Fatal(err)
	}
	activeSettings, activePlans, err := prepareClaudePlansIsolation(nodeDir, cwd, activeID, "")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate plan files left by Claude in each session directory.
	if err := os.WriteFile(filepath.Join(closedPlans, "plan-1.md"), []byte("closed plan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(activePlans, "plan-2.md"), []byte("active plan"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := removeClaudePlansIsolation(nodeDir, cwd, closedID); err != nil {
		t.Fatalf("remove closed: %v", err)
	}
	if _, err := os.Stat(closedPlans); !os.IsNotExist(err) {
		t.Fatalf("closed session plans dir still exists: %v", err)
	}
	if _, err := os.Stat(closedSettings); !os.IsNotExist(err) {
		t.Fatalf("closed settings file still exists: %v", err)
	}
	if _, err := os.Stat(activePlans); err != nil {
		t.Fatalf("active session plans dir must survive: %v", err)
	}
	if _, err := os.Stat(activeSettings); err != nil {
		t.Fatalf("active session settings must survive: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(activePlans, "plan-2.md")); err != nil || string(raw) != "active plan" {
		t.Fatalf("active session plan file lost: %s %v", raw, err)
	}
	// With a sibling session still isolated, the shared plans root and the .persona root stay (os.Remove is
	// non-recursive and fails on the remaining session directory).
	if _, err := os.Stat(filepath.Join(cwd, ".persona", "plans")); err != nil {
		t.Fatalf("the plans root must survive while a sibling session is active: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".persona")); err != nil {
		t.Fatalf("the .persona root must survive while a sibling session is active: %v", err)
	}

	// Removing again is idempotent.
	if err := removeClaudePlansIsolation(nodeDir, cwd, closedID); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

// When the closed session was the only plan-isolation user in the cwd, cleanup removes the session directory,
// the empty plans root and the empty .persona root so a clean user repository is left without an empty .persona/.
func TestRemoveClaudePlansIsolationRemovesEmptyPersonaRoot(t *testing.T) {
	cwd := t.TempDir()
	nodeDir := t.TempDir()
	const id = "only-session"

	settingsPath, plansDir, err := prepareClaudePlansIsolation(nodeDir, cwd, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "plan.md"), []byte("plan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeClaudePlansIsolation(nodeDir, cwd, id); err != nil {
		t.Fatalf("remove: %v", err)
	}
	for _, path := range []string{
		plansDir,
		filepath.Join(cwd, ".persona", "plans"),
		filepath.Join(cwd, ".persona"),
		settingsPath,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("path %q must be removed, stat err=%v", path, err)
		}
	}
}

// X10 retire wiring: when the Agent already exited by itself and session.retire runs with after_exit=true, the
// closeExited branch reclaims the kept shell and must run the same per-session plan-isolation cleanup as the
// still-running close path, reading the cwd from the durable session record.
func TestRetireAfterExitCleansClaudePlansIsolation(t *testing.T) {
	n, f, cwd := closeAfterExitFixture(t)
	const id = sidA

	settingsPath, plansDir, err := prepareClaudePlansIsolation(n.dir, cwd, id, "")
	if err != nil {
		t.Fatalf("prepare plans isolation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "plan.md"), []byte("closed session plan"), 0o600); err != nil {
		t.Fatal(err)
	}

	n.state.stopped(id, proto.StopExit)
	res, err := request(t, n, "session.retire", map[string]any{
		"session_id": id, "close_terminal": true, "after_exit": true, "stop_cause": proto.StopTaskCompleted,
	})
	if err != nil || res["closed"] != true {
		t.Fatalf("retire after exit = %v, %v; want closed=true", res, err)
	}
	if calls := f.trace("pane.close", "tab.close"); len(calls) != 1 || calls[0] != `pane.close {"pane_id":"w1:p1"}` {
		t.Fatalf("the kept shell must be closed exactly once via closeExited: %v", calls)
	}

	for _, path := range []string{
		plansDir,
		filepath.Join(cwd, ".persona", "plans"),
		filepath.Join(cwd, ".persona"),
		settingsPath,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("after after-exit retire, %q must be cleaned: stat err=%v", path, err)
		}
	}
}

func TestSafePlanID(t *testing.T) {
	cases := map[string]string{
		"abc123":               "abc123",
		"uuid-with-dashes":     "uuid-with-dashes",
		"weird/id with spaces": "weird_id_with_spaces",
		"":                     "session",
		"../../etc":            "______etc", // dots and separators are all neutralized
	}
	for in, want := range cases {
		if got := safePlanID(in); got != want {
			t.Errorf("safePlanID(%q) = %q, want %q", in, got, want)
		}
	}
}

// Empty inputs are a no-op rather than creating paths relative to the working directory.
func TestPrepareClaudePlansIsolationEmpty(t *testing.T) {
	if p, d, err := prepareClaudePlansIsolation(t.TempDir(), "", "id", ""); err != nil || p != "" || d != "" {
		t.Fatalf("empty cwd = (%q,%q,%v)", p, d, err)
	}
	if err := removeClaudePlansIsolation(t.TempDir(), "", "id"); err != nil {
		t.Fatalf("remove with empty cwd should only touch settings: %v", err)
	}
}
