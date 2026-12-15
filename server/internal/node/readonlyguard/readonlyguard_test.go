package readonlyguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestShouldDenyMatrix(t *testing.T) {
	check := func(tool, command string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"command": command})
		if got := ShouldDeny(tool, raw, "/work/repo"); got != want {
			t.Fatalf("ShouldDeny(%q, %q) = %v, want %v", tool, command, got, want)
		}
	}
	check("Bash", "echo x > /work/repo/out.txt", true)
	check("Bash", "cat input.txt >> /work/repo/out.txt", true)
	check("Bash", "git status", false)
	for _, cmd := range []string{"python --help", "git --version", "git --help", "git version", "rg --help", "grep --version", "find . -type f -print", "git status --short", "git status 2>&1", "ls >/dev/null", `personad tool report_to_supervisor '{"kind":"done","text":"Audit complete"}'`, `personad tool a2a_report '{"text":"summary"}'`} {
		check("Bash", cmd, false)
	}
	for _, cmd := range []string{
		"ls > out", "cat < input", "ls 2>out", "touch out", "sed -i s/a/b/ input", "ls | tee out",
		`python -c 'open("out","w").write("x")'`, "git checkout main", "git --version && touch out", "git --help checkout",
		"git diff --output=out", "python help run", "find . -delete", "find . -exec touch out ';'", "find . -fprint out",
		"find . -ok touch out ';'", "find . -fls out", "find -L .", "rg --pre tool pattern .", "grep x $(touch out)",
		`personad tool task_plan '{"tasks":[]}'`, `personad tool --cli telegram send hi`,
	} {
		check("Bash", cmd, true)
	}
	check("Write", "", true)
	check("Edit", "", true)
	check("MultiEdit", "", true)
	check("NotebookEdit", "", true)
	check("PowerShell", "Get-ChildItem", true)
	check("ExitPlanMode", "", true)
	check("Read", "", false)
}

func TestProjectPlansSettingsMergesWithoutTouchingUserFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	original := []byte(`{"model":"keep","hooks":{"PreToolUse":[]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	merged := MergeProjectPlansSettings(path, nil)
	var got map[string]any
	if err := json.Unmarshal([]byte(merged), &got); err != nil {
		t.Fatalf("merged settings are not JSON: %v", err)
	}
	if got["plansDirectory"] != ".persona/plans" || got["model"] != "keep" {
		t.Fatalf("merged = %#v", got)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(original) {
		t.Fatalf("source settings file changed: %q %v", raw, err)
	}
	inline := MergeProjectPlansSettings(`{"model":"inline"}`, nil)
	if err := json.Unmarshal([]byte(inline), &got); err != nil || got["plansDirectory"] != ".persona/plans" || got["model"] != "inline" {
		t.Fatalf("inline merge = %q, %v", inline, err)
	}
}

func TestPrepareProjectPlansDirectoryIgnoresPlanFiles(t *testing.T) {
	cwd := t.TempDir()
	PrepareProjectPlansDirectory(cwd, nil)
	raw, err := os.ReadFile(filepath.Join(cwd, ".persona", "plans", ".gitignore"))
	if err != nil || string(raw) != "*\n" {
		t.Fatalf("plans .gitignore = %q, %v", raw, err)
	}
}

func TestCapabilityPlanThenIsANodePermissionMode(t *testing.T) {
	allowed := []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}
	for _, mode := range []string{"default", "acceptEdits", "auto"} {
		if got := PlanThenOf("plan", mode, allowed); got != mode {
			t.Fatalf("PlanThenOf(plan,%q) = %q", mode, got)
		}
	}
	if got := PlanThenOf("plan", "workspace", allowed); got != "" {
		t.Fatalf("workspace ladder word must not become a node mode: %q", got)
	}
	if got := PlanThenFlags("plan", "bypassPermissions", allowed); got != " --allow-dangerously-skip-permissions" {
		t.Fatalf("PlanThenFlags(plan, bypassPermissions) = %q", got)
	}
}
