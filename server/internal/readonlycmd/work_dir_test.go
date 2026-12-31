package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return real
}

func TestLocalScopeAndOSSandboxHonorWorkDir(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
	scratchTodo := filepath.Join(work, "scratch", "todo_alpha1")
	reposDir := filepath.Join(work, "repos", "r1")
	twDir := filepath.Join(work, "task-workspaces", "w1")
	for _, d := range []string{state, scratchTodo, reposDir, twDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	payload := filepath.Join(scratchTodo, "payload.json")
	if err := os.WriteFile(payload, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(identity.WorkDirEnv, work)

	// Valid scratch cwd under PERSONA_WORK_DIR is accepted.
	policy, ok := localScope(scratchTodo, state)
	if !ok {
		t.Fatalf("localScope rejected valid PERSONA_WORK_DIR scratch cwd %q", scratchTodo)
	}
	payloadArg := filepath.ToSlash(payload)
	if !policy.safePersonaScratchJSONFile(payloadArg, scratchTodo) {
		t.Fatalf("safePersonaScratchJSONFile rejected %q", payloadArg)
	}
	// Protected paths inside workDir stay denied.
	for _, bad := range []string{
		filepath.Join(reposDir, "config"),
		filepath.Join(twDir, "receipt.json"),
		filepath.Join(scratchTodo, "manager.json"),
		filepath.Join(scratchTodo, "id_ed25519"),
	} {
		if policy.safePersonaScratchJSONFile(filepath.ToSlash(bad), scratchTodo) {
			t.Errorf("safePersonaScratchJSONFile accepted protected path %q", bad)
		}
	}
	for _, badCwd := range []string{work, reposDir, twDir} {
		if _, ok := localScope(badCwd, state); ok {
			t.Errorf("localScope accepted non-scratch workDir path %q", badCwd)
		}
	}

	// OS-sandbox check allows reading own scratch dir and blocks workDir/repos and workDir/task-workspaces.
	inOwn, _ := json.Marshal(map[string]string{"command": "cat " + payloadArg})
	if v := EvaluateOSSandboxBash(inOwn, scratchTodo, state); !v.Allowed {
		t.Errorf("EvaluateOSSandboxBash denied reading own scratch file: %+v", v)
	}
	inRepos, _ := json.Marshal(map[string]string{"command": "cat " + filepath.ToSlash(filepath.Join(reposDir, "config"))})
	if v := EvaluateOSSandboxBash(inRepos, scratchTodo, state); v.Allowed {
		t.Errorf("EvaluateOSSandboxBash allowed reading workDir/repos")
	}

	// Invalid PERSONA_WORK_DIR fails closed.
	t.Setenv(identity.WorkDirEnv, "relative/bad")
	if _, ok := localScope(scratchTodo, state); ok {
		t.Error("localScope must fail closed for invalid PERSONA_WORK_DIR")
	}
	if v := EvaluateOSSandboxBash(inOwn, scratchTodo, state); v.Allowed {
		t.Error("EvaluateOSSandboxBash must fail closed for invalid PERSONA_WORK_DIR")
	}
}
