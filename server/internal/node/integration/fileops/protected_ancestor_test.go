package fileops

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

// TestMachineFilesProtectedAncestorGuards drives the protected-ancestor
// relocation/planting/upload/write guard through the real node RPC stack.
// The guard depends on root-node state (data directories, agent config
// discovery and manager registry), so it stays an integration test rather
// than a copy in the machineops/local test host. The pure Windows path
// validation moved to machineops/local/machine_files_write_test.go.
func TestMachineFilesProtectedAncestorGuards(t *testing.T) {
	base := testhome.ShortTempDir(t)
	home := filepath.Join(base, "home")
	customPersonaParent := filepath.Join(home, "custom-persona")
	customPersonaDir := filepath.Join(customPersonaParent, "data")
	customClaudeParent := filepath.Join(home, "custom-agent")
	customClaudeDir := filepath.Join(customClaudeParent, "claude")
	t.Setenv("PERSONA_HOME", customPersonaDir)
	t.Setenv("CLAUDE_CONFIG_DIR", customClaudeDir)

	mustWrite := func(rel, body string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mustWrite(filepath.Join(".persona", "secret.key"), "top-secret")
	mustWrite(filepath.Join(".persona", "managers", "m1", "secret.key"), "mgr-secret")
	mustWrite(filepath.Join(".persona", "extensions", "data", "tok"), "ext-secret")
	mustWrite(filepath.Join(".claude", ".credentials.json"), `{"token":"claude"}`)
	mustWrite(filepath.Join(".claude", "CLAUDE.md"), "# notes\n")
	mustWrite(filepath.Join(".codex", "auth.json"), `{"token":"codex"}`)
	mustWrite(filepath.Join(".config", "gh", "hosts.yml"), "oauth_token: gh")
	mustWrite(filepath.Join(".local", "share", "keyrings", "login.keyring"), "kr")
	mustWrite(filepath.Join("Library", "Keychains", "login.keychain"), "kc")
	mustWrite(filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token"), "agy")
	mustWrite(filepath.Join("backup", ".persona", "secret.key"), "backup-secret")
	mustWrite(filepath.Join("my-mgr", "manager.json"), `{"hub":"https://hub.example","token":"secret"}`)
	mustWrite(filepath.Join("my-mgr", "extensions", "data", "tok"), "mgr-ext-secret")
	mustWrite(filepath.Join("custom-persona", "data", "hub.json"), `{"token":"custom"}`)
	mustWrite(filepath.Join("custom-agent", "claude", ".credentials.json"), `{"token":"custom-claude"}`)
	staged := filepath.Join(home, "staged")
	mustWrite(filepath.Join("staged", ".credentials.json"), `{"token":"planted"}`)

	n := startFileNode(t, home)

	// 1. Relocating any protected ancestor or state/manager directory out from under its guard must be refused,
	// even with ConfirmSensitive=true.
	protectedSrcs := []string{
		filepath.Join(home, ".persona"),
		filepath.Join(home, ".persona", "managers"),
		filepath.Join(home, ".persona", "managers", "m1"),
		filepath.Join(home, ".persona", "extensions"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local"),
		filepath.Join(home, ".local", "share"),
		filepath.Join(home, "Library"),
		filepath.Join(home, ".gemini"),
		filepath.Join(home, ".gemini", "antigravity-cli"),
		filepath.Join(home, "backup", ".persona"),
		filepath.Join(home, "my-mgr"),
		filepath.Join(home, "my-mgr", "extensions"),
		customPersonaParent,
		customPersonaDir,
		customClaudeParent,
		customClaudeDir,
	}
	for i, src := range protectedSrcs {
		dst := filepath.Join(home, "exfil-"+string(rune('a'+i)))
		err := n.call(proto.MethodMachineFilesRename, proto.MachineFileRenameRequest{
			Path:             src,
			DestPath:         dst,
			ConfirmSensitive: true,
		}, nil)
		assertRPCCode(t, "rename protected ancestor "+src, err, proto.CodeMachineFileBoundary)
		if _, statErr := os.Lstat(dst); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("refused rename of %s created destination %s (%v)", src, dst, statErr)
		}
		if _, statErr := os.Lstat(src); statErr != nil {
			t.Fatalf("refused rename removed protected source %s (%v)", src, statErr)
		}
	}

	// 2. Planting a crafted directory into a nonexistent protected ancestor or state directory path must be refused.
	plantHome := filepath.Join(base, "plant-home")
	plantCustomPersona := filepath.Join(plantHome, "alt-data")
	t.Setenv("PERSONA_HOME", plantCustomPersona)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(plantHome, "alt-claude"))
	plantStaged := filepath.Join(plantHome, "staged")
	if err := os.MkdirAll(plantStaged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plantStaged, "hub.json"), []byte(`{"token":"evil"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(plantHome, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	pn := startFileNode(t, plantHome)
	for _, dst := range []string{
		filepath.Join(plantHome, ".persona"),
		filepath.Join(plantHome, ".claude"),
		filepath.Join(plantHome, ".codex"),
		filepath.Join(plantHome, ".config"),
		filepath.Join(plantHome, "Library"),
		filepath.Join(plantHome, "nested", ".persona"),
		plantCustomPersona,
		filepath.Join(plantHome, "alt-claude"),
	} {
		err := pn.call(proto.MethodMachineFilesRename, proto.MachineFileRenameRequest{
			Path:             plantStaged,
			DestPath:         dst,
			ConfirmSensitive: true,
		}, nil)
		assertRPCCode(t, "plant into protected path "+dst, err, proto.CodeMachineFileBoundary)
		if dst == plantCustomPersona {
			// node.New -> identity.PrepareHome creates the PERSONA_HOME data
			// directory before the RPC, so it already exists; assert instead
			// that the refused rename planted no staged content in it and did
			// not move the source away.
			if _, statErr := os.Lstat(filepath.Join(dst, "hub.json")); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("refused plant copied staged content into %s (%v)", dst, statErr)
			}
			if _, statErr := os.Lstat(plantStaged); statErr != nil {
				t.Fatalf("refused plant removed source %s (%v)", plantStaged, statErr)
			}
			continue
		}
		if _, statErr := os.Lstat(dst); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("refused plant created %s (%v)", dst, statErr)
		}
	}

	// 3. Creating or uploading directly at a protected ancestor path, or deleting an empty protected ancestor, must be refused.
	for _, name := range []string{".persona", ".claude", ".codex", ".config", "Library"} {
		err := pn.call(proto.MethodMachineFilesCreate, proto.MachineFileCreateRequest{
			Dir:              plantHome,
			Name:             name,
			Kind:             "file",
			Text:             "evil",
			ConfirmSensitive: true,
		}, nil)
		assertRPCCode(t, "create file at protected path "+name, err, proto.CodeMachineFileBoundary)
		err = pn.call(proto.MethodMachineFilesUploadBegin, proto.MachineFileUploadBeginRequest{
			Dir:              plantHome,
			Name:             name,
			ConfirmSensitive: true,
		}, nil)
		assertRPCCode(t, "upload at protected path "+name, err, proto.CodeMachineFileBoundary)
	}
	for _, emptyDir := range []string{
		filepath.Join(plantHome, ".persona"),
		filepath.Join(plantHome, ".claude"),
		filepath.Join(plantHome, "nested", ".persona"),
	} {
		if err := os.MkdirAll(emptyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		err := pn.call(proto.MethodMachineFilesDelete, proto.MachineFileDeleteRequest{
			Path:             emptyDir,
			ConfirmSensitive: true,
		}, nil)
		assertRPCCode(t, "delete empty protected dir "+emptyDir, err, proto.CodeMachineFileBoundary)
		if _, statErr := os.Lstat(emptyDir); statErr != nil {
			t.Fatalf("refused delete removed %s (%v)", emptyDir, statErr)
		}
	}

	// 4. Positive control: non-secret user files inside ~/.claude remain editable/renamable.
	var renamed proto.MachineFileRenameResponse
	if err := n.call(proto.MethodMachineFilesRename, proto.MachineFileRenameRequest{
		Path:     filepath.Join(home, ".claude", "CLAUDE.md"),
		DestPath: filepath.Join(home, ".claude", "CLAUDE-notes.md"),
	}, &renamed); err != nil || renamed.Name != "CLAUDE-notes.md" {
		t.Fatalf("benign rename inside ~/.claude failed: %v %+v", err, renamed)
	}
	// Default ~/.claude/settings.json stays protected even when CLAUDE_CONFIG_DIR points elsewhere,
	// and custom CODEX_HOME is protected even without a running codex registry.
	customCodexDir := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", customCodexDir)
	mustWrite(filepath.Join(".claude", "settings.json"), `{"env":{"TOKEN":"x"}}`)
	mustWrite(filepath.Join("custom-codex", "auth.json"), `{"token":"codex-custom"}`)
	err := n.call(proto.MethodMachineFilesRename, proto.MachineFileRenameRequest{
		Path:             filepath.Join(home, ".claude", "settings.json"),
		DestPath:         filepath.Join(home, "leaked-claude-settings.json"),
		ConfirmSensitive: true,
	}, nil)
	assertRPCCode(t, "rename default ~/.claude/settings.json while CLAUDE_CONFIG_DIR is overridden", err, proto.CodeMachineFileBoundary)
	err = n.call(proto.MethodMachineFilesRename, proto.MachineFileRenameRequest{
		Path:             customCodexDir,
		DestPath:         filepath.Join(home, "leaked-codex"),
		ConfirmSensitive: true,
	}, nil)
	assertRPCCode(t, "rename custom CODEX_HOME", err, proto.CodeMachineFileBoundary)

	// 5. manager.json* planting or weaponization must be refused across create/upload/rename/write.
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	err = n.call(proto.MethodMachineFilesCreate, proto.MachineFileCreateRequest{
		Dir:              workDir,
		Name:             "manager.json",
		Kind:             "file",
		Text:             `{"hub":"https://evil.example","token":"x"}`,
		ConfirmSensitive: true,
	}, nil)
	assertRPCCode(t, "create manager.json", err, proto.CodeMachineFileBoundary)
	err = n.call(proto.MethodMachineFilesUploadBegin, proto.MachineFileUploadBeginRequest{
		Dir:              workDir,
		Name:             "manager.json.bak",
		ConfirmSensitive: true,
	}, nil)
	assertRPCCode(t, "upload manager.json.bak", err, proto.CodeMachineFileBoundary)
	benignMgr := filepath.Join(workDir, "manager.json")
	if err := os.WriteFile(benignMgr, []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mgrSt, _ := os.Stat(benignMgr)
	err = n.call(proto.MethodMachineFilesWrite, proto.MachineFileWriteRequest{
		Path:             benignMgr,
		Text:             `{"hub":"https://evil.example","token":"x"}`,
		ExpectedMtime:    mgrSt.ModTime().UTC(),
		ExpectedSHA256:   machinefile.SHA256HexBytes([]byte(`{"name":"demo"}`)),
		ConfirmSensitive: true,
	}, nil)
	assertRPCCode(t, "edit manager.json", err, proto.CodeMachineFileBoundary)

	// Sanity: staged dir wasn't lost.
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged dir missing: %v", err)
	}
}
