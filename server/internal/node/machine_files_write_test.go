package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// *Node-free BrowserEngine pre-rename path-swap, concurrent-preview,
// create/rename/delete and streaming-upload white-box tests live in
// server/internal/node/machineops/browser_whitebox_test.go. These tests pin
// *Node path-guard integration, off-limits protection and upload RPC wiring.

func assertRPCCode(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected rpc.Error %q, got nil", name, want)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != want {
		t.Fatalf("%s: got %v, want rpc.Error with code %q", name, err, want)
	}
}

func countTempArtifacts(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var leftover []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".persona-mf") {
			leftover = append(leftover, e.Name())
		}
	}
	return leftover
}

func TestMachineFilesWriteCASAtomicModeAndGuards(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside, filepath.Join(home, ".ssh"), filepath.Join(home, ".persona")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	notes := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(notes, []byte("line1\nline2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode passes through the umask (077 on some CI machines leaves 0600): set the mode the save must keep.
	if err := os.Chmod(notes, 0o640); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, ".env")
	if err := os.WriteFile(envFile, []byte("TOKEN=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(root, "blob.bin")
	if err := os.WriteFile(binFile, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(root, "oversized.txt")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("a"), proto.MachineFileEditMaxBytes+64), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "escape.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".persona", "hub.json"), []byte(`{"token":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hasSymlinks := os.Symlink(outsideFile, filepath.Join(root, "escape-link.txt")) == nil

	n := &Node{home: home}

	eng := filelocal.NewBrowserEngine(browserHost{n: n})

	// Preview supplies editable flag + SHA256 + mtime for CAS.
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: notes, Root: root})
	if err != nil {
		t.Fatalf("preview notes: %v", err)
	}
	if !prev.Editable || prev.SHA256 == "" || prev.ModTime.IsZero() {
		t.Fatalf("expected editable preview with sha256+mtime, got %+v", prev)
	}

	// Valid CAS save writes atomically, preserves mode, leaves no temp file, and advances CAS metadata.
	saved, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             notes,
		Root:             root,
		Text:             "line1\nline2-edited\n",
		ExpectedMtime:    prev.ModTime,
		ExpectedSHA256:   prev.SHA256,
		ExpectedRevision: prev.Revision,
	})
	if err != nil {
		t.Fatalf("CAS write: %v", err)
	}
	if saved.SHA256 == prev.SHA256 || saved.Revision == prev.Revision {
		t.Fatalf("expected updated sha256 and revision after save: prev=%+v saved=%+v", prev, saved)
	}
	got, err := os.ReadFile(notes)
	if err != nil || string(got) != "line1\nline2-edited\n" {
		t.Fatalf("saved content mismatch: %q err=%v", string(got), err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(notes)
		if err != nil || st.Mode().Perm() != 0o640 {
			t.Fatalf("expected preserved mode 0640, got %o (err=%v)", st.Mode().Perm(), err)
		}
	}
	if left := countTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("leftover temp files after atomic save: %v", left)
	}

	// Stale CAS (old mtime/sha256) rejected with CodeFileChanged and preserves current disk contents.
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           "stale overwrite\n",
		ExpectedMtime:  prev.ModTime,
		ExpectedSHA256: prev.SHA256,
	})
	assertRPCCode(t, "stale CAS write", err, proto.CodeFileChanged)
	got, _ = os.ReadFile(notes)
	if string(got) != "line1\nline2-edited\n" {
		t.Fatalf("stale write clobbered file: %q", string(got))
	}

	// External mtime-only touch also rejected by strict mtime + SHA-256 CAS.
	touchedTime := saved.ModTime.Add(5 * time.Second)
	if err := os.Chtimes(notes, touchedTime, touchedTime); err != nil {
		t.Fatal(err)
	}
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           "after external touch\n",
		ExpectedMtime:  saved.ModTime,
		ExpectedSHA256: saved.SHA256,
	})
	assertRPCCode(t, "mtime mismatch CAS write", err, proto.CodeFileChanged)

	// Sensitive file requires explicit ConfirmSensitive=true.
	envPrev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: envFile, Root: root})
	if err != nil || !envPrev.Sensitive || envPrev.SensitiveReason != "env" {
		t.Fatalf("expected sensitive .env preview, got %+v err=%v", envPrev, err)
	}
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           envFile,
		Root:           root,
		Text:           "TOKEN=new\n",
		ExpectedMtime:  envPrev.ModTime,
		ExpectedSHA256: envPrev.SHA256,
	})
	assertRPCCode(t, "sensitive write without confirm", err, proto.CodeMachineFileSensitiveConfirm)
	if _, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             envFile,
		Root:             root,
		Text:             "TOKEN=new\n",
		ExpectedMtime:    envPrev.ModTime,
		ExpectedSHA256:   envPrev.SHA256,
		ConfirmSensitive: true,
	}); err != nil {
		t.Fatalf("sensitive write with confirm: %v", err)
	}

	// Binary file & NUL byte payload refused.
	binSt, _ := os.Stat(binFile)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           binFile,
		Root:           root,
		Text:           "overwrite binary",
		ExpectedMtime:  binSt.ModTime().UTC(),
		ExpectedSHA256: machinefile.SHA256HexBytes([]byte{0x89, 'P', 'N', 'G', 0x00, 0x01}),
	})
	assertRPCCode(t, "edit binary file", err, proto.CodeMachineFileBinary)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           "bad\x00binary",
		ExpectedMtime:  touchedTime,
		ExpectedSHA256: saved.SHA256,
	})
	assertRPCCode(t, "write NUL payload", err, proto.CodeMachineFileBinary)

	// Oversized file and oversized text payload refused.
	bigSt, _ := os.Stat(bigFile)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           bigFile,
		Root:           root,
		Text:           "shrink",
		ExpectedMtime:  bigSt.ModTime().UTC(),
		ExpectedSHA256: "deadbeef",
	})
	assertRPCCode(t, "edit oversized file", err, proto.CodeTooLarge)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           strings.Repeat("x", proto.MachineFileEditMaxBytes+1),
		ExpectedMtime:  touchedTime,
		ExpectedSHA256: saved.SHA256,
	})
	assertRPCCode(t, "write oversized text", err, proto.CodeTooLarge)

	// Boundary guards: symlink escape and off-limits hub.json refused.
	if hasSymlinks {
		_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
			Path:           filepath.Join(root, "escape-link.txt"),
			Root:           root,
			Text:           "nope",
			ExpectedMtime:  time.Now().UTC(),
			ExpectedSHA256: "abc",
		})
		assertRPCCode(t, "write symlink escape", err, proto.CodeMachineFileBoundary)
	}
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             "~/.persona/hub.json",
		Text:             "{}",
		ExpectedMtime:    time.Now().UTC(),
		ExpectedSHA256:   "abc",
		ConfirmSensitive: true,
	})
	assertRPCCode(t, "write off-limits hub.json", err, proto.CodeMachineFileBoundary)
}

func TestMachineFilesRefusesProtectedAncestorRelocationAndPlanting(t *testing.T) {
	base := t.TempDir()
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

	n := &Node{home: home}

	eng := filelocal.NewBrowserEngine(browserHost{n: n})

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
		_, err := eng.Rename(proto.MachineFileRenameRequest{
			Path:             src,
			DestPath:         dst,
			ConfirmSensitive: true,
		})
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
	pn := &Node{home: plantHome}
	peng := filelocal.NewBrowserEngine(browserHost{n: pn})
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
		_, err := peng.Rename(proto.MachineFileRenameRequest{
			Path:             plantStaged,
			DestPath:         dst,
			ConfirmSensitive: true,
		})
		assertRPCCode(t, "plant into protected path "+dst, err, proto.CodeMachineFileBoundary)
		if _, statErr := os.Lstat(dst); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("refused plant created %s (%v)", dst, statErr)
		}
	}

	// 3. Creating or uploading directly at a protected ancestor path, or deleting an empty protected ancestor, must be refused.
	for _, name := range []string{".persona", ".claude", ".codex", ".config", "Library"} {
		_, err := peng.Create(proto.MachineFileCreateRequest{
			Dir:              plantHome,
			Name:             name,
			Kind:             "file",
			Text:             "evil",
			ConfirmSensitive: true,
		})
		assertRPCCode(t, "create file at protected path "+name, err, proto.CodeMachineFileBoundary)
		_, err = peng.UploadBegin(&pn.mfUps.reg, proto.MachineFileUploadBeginRequest{
			Dir:              plantHome,
			Name:             name,
			ConfirmSensitive: true,
		}, pn.machineUploadLimit())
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
		_, err := peng.Delete(proto.MachineFileDeleteRequest{
			Path:             emptyDir,
			ConfirmSensitive: true,
		})
		assertRPCCode(t, "delete empty protected dir "+emptyDir, err, proto.CodeMachineFileBoundary)
		if _, statErr := os.Lstat(emptyDir); statErr != nil {
			t.Fatalf("refused delete removed %s (%v)", emptyDir, statErr)
		}
	}

	// 4. Positive control: non-secret user files inside ~/.claude remain editable/renamable.
	renamedNote, err := eng.Rename(proto.MachineFileRenameRequest{
		Path:     filepath.Join(home, ".claude", "CLAUDE.md"),
		DestPath: filepath.Join(home, ".claude", "CLAUDE-notes.md"),
	})
	if err != nil || renamedNote.Name != "CLAUDE-notes.md" {
		t.Fatalf("benign rename inside ~/.claude failed: %v %+v", err, renamedNote)
	}
	// Default ~/.claude/settings.json stays protected even when CLAUDE_CONFIG_DIR points elsewhere,
	// and custom CODEX_HOME is protected even without a running codex registry.
	customCodexDir := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", customCodexDir)
	mustWrite(filepath.Join(".claude", "settings.json"), `{"env":{"TOKEN":"x"}}`)
	mustWrite(filepath.Join("custom-codex", "auth.json"), `{"token":"codex-custom"}`)
	_, err = eng.Rename(proto.MachineFileRenameRequest{
		Path:             filepath.Join(home, ".claude", "settings.json"),
		DestPath:         filepath.Join(home, "leaked-claude-settings.json"),
		ConfirmSensitive: true,
	})
	assertRPCCode(t, "rename default ~/.claude/settings.json while CLAUDE_CONFIG_DIR is overridden", err, proto.CodeMachineFileBoundary)
	_, err = eng.Rename(proto.MachineFileRenameRequest{
		Path:             customCodexDir,
		DestPath:         filepath.Join(home, "leaked-codex"),
		ConfirmSensitive: true,
	})
	assertRPCCode(t, "rename custom CODEX_HOME", err, proto.CodeMachineFileBoundary)

	// 5. manager.json* planting or weaponization must be refused across create/upload/rename/write.
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = eng.Create(proto.MachineFileCreateRequest{
		Dir:              workDir,
		Name:             "manager.json",
		Kind:             "file",
		Text:             `{"hub":"https://evil.example","token":"x"}`,
		ConfirmSensitive: true,
	})
	assertRPCCode(t, "create manager.json", err, proto.CodeMachineFileBoundary)
	_, err = eng.UploadBegin(&n.mfUps.reg, proto.MachineFileUploadBeginRequest{
		Dir:              workDir,
		Name:             "manager.json.bak",
		ConfirmSensitive: true,
	}, n.machineUploadLimit())
	assertRPCCode(t, "upload manager.json.bak", err, proto.CodeMachineFileBoundary)
	benignMgr := filepath.Join(workDir, "manager.json")
	if err := os.WriteFile(benignMgr, []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mgrSt, _ := os.Stat(benignMgr)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             benignMgr,
		Text:             `{"hub":"https://evil.example","token":"x"}`,
		ExpectedMtime:    mgrSt.ModTime().UTC(),
		ExpectedSHA256:   machinefile.SHA256HexBytes([]byte(`{"name":"demo"}`)),
		ConfirmSensitive: true,
	})
	assertRPCCode(t, "edit manager.json", err, proto.CodeMachineFileBoundary)

	// 6. Windows UNC/verbatim/device prefixes, drive-relative paths, ADS colons, reserved names,
	// and trailing dots/spaces are rejected deterministically.
	for _, badPath := range []string{
		`\\?\C:\Users\alice\.claude`,
		`\\.\C:\Users\alice\.claude`,
		`\??\C:\Users\alice\.claude`,
		`\??`,
		`\\?`,
		`//?/C:/Users/alice/.claude`,
		`\\127.0.0.1\C$\Users\alice\.claude`,
		`//localhost/C$/Users/alice/.ssh/config`,
		`C:foo\bar`,
		`a:stream`,
		`C:`,
		`C:\Users\alice\.persona.\managers`,
		`C:\Users\alice\.claude `,
		`C:\Users\alice\.claude\.credentials.json.`,
		`C:\Users\alice\.claude\.credentials.json::$DATA`,
		`C:\Users\alice\CLAUDE~1.`,
		`C:\Users\alice\CON`,
		`C:\Users\alice\NUL.json`,
	} {
		_, err := machinefile.ValidateRawPathForOS(badPath, true)
		assertRPCCode(t, "windows unsafe raw path "+badPath, err, proto.CodeMachineFileBoundary)
	}
	for _, badName := range []string{".credentials.json::$DATA", ".persona.", ".claude ", "secret.key:stream", "CON", "NUL.txt", "COM1"} {
		_, err := machinefile.ValidateEntryNameForOS(badName, true)
		assertRPCCode(t, "windows unsafe entry name "+badName, err, proto.CodeMachineFileBoundary)
	}
	if _, err := machinefile.ValidateRawPathForOS(`C:\Users\alice\work\readme.md`, true); err != nil {
		t.Fatalf("valid windows path rejected: %v", err)
	}
	if _, err := machinefile.ValidateRawPathForOS(`C:\`, true); err != nil {
		t.Fatalf("valid windows drive root rejected: %v", err)
	}
	if isHome(fold(workDir), "") {
		t.Fatal("isHome must return false when home is empty")
	}

	// Sanity: staged dir wasn't lost.
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged dir missing: %v", err)
	}
}

func TestMachineFilesUploadRetiredAndLimitTranslation(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, machineFileUploadMaxBytes: 128}
	ctx := context.Background()

	// Announced size above Node's override cap is rejected via handleMachineFiles.
	tooBig, _ := json.Marshal(proto.MachineFileUploadBeginRequest{Dir: root, Name: "big.bin", Root: root, Size: 256})
	_, err := n.handleMachineFiles(ctx, proto.MethodMachineFilesUploadBegin, tooBig)
	assertRPCCode(t, "handleMachineFiles upload limit", err, proto.CodeTooLarge)

	// Aborting through Node's registry retires the upload and translates UploadRetired -> filelocal.UploadRetired.
	beginRaw, _ := json.Marshal(proto.MachineFileUploadBeginRequest{Dir: root, Name: "ok.bin", Root: root, Size: 16})
	res, err := n.handleMachineFiles(ctx, proto.MethodMachineFilesUploadBegin, beginRaw)
	if err != nil {
		t.Fatalf("upload begin: %v", err)
	}
	upID := res.(*proto.MachineFileUploadBeginResponse).UploadID
	n.mfUps.reg.AbortAll()
	chunkRaw, _ := json.Marshal(proto.MachineFileUploadChunkRequest{UploadID: upID, Offset: 0, Data: []byte("abc")})
	if _, err := n.handleMachineFiles(ctx, proto.MethodMachineFilesUploadChunk, chunkRaw); !errors.Is(err, filelocal.UploadRetired) {
		t.Fatalf("upload chunk after abortAll: got %v, want filelocal.UploadRetired", err)
	}
	endRaw, _ := json.Marshal(proto.MachineFileUploadEndRequest{UploadID: upID})
	if _, err := n.handleMachineFiles(ctx, proto.MethodMachineFilesUploadEnd, endRaw); !errors.Is(err, filelocal.UploadRetired) {
		t.Fatalf("upload end after abortAll: got %v, want filelocal.UploadRetired", err)
	}
}
