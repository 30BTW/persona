package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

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

	eng := NewBrowserEngine(newGuardedBrowserTestHost(home))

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

func TestMachineFilesUploadRetiredAndLimitTranslation(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	host := newGuardedBrowserTestHost(home)
	reg := &UploadRegistry{}
	ctx := context.Background()

	// Announced size above the explicit 128-byte override cap is rejected by HandleMachineFiles.
	tooBig, _ := json.Marshal(proto.MachineFileUploadBeginRequest{Dir: root, Name: "big.bin", Root: root, Size: 256})
	_, err := HandleMachineFiles(ctx, host, reg, 128, proto.MethodMachineFilesUploadBegin, tooBig)
	assertRPCCode(t, "handleMachineFiles upload limit", err, proto.CodeTooLarge)

	// Aborting through the registry retires the upload and translates UploadRetired -> filelocal.UploadRetired.
	beginRaw, _ := json.Marshal(proto.MachineFileUploadBeginRequest{Dir: root, Name: "ok.bin", Root: root, Size: 16})
	res, err := HandleMachineFiles(ctx, host, reg, 128, proto.MethodMachineFilesUploadBegin, beginRaw)
	if err != nil {
		t.Fatalf("upload begin: %v", err)
	}
	upID := res.(*proto.MachineFileUploadBeginResponse).UploadID
	reg.AbortAll()
	chunkRaw, _ := json.Marshal(proto.MachineFileUploadChunkRequest{UploadID: upID, Offset: 0, Data: []byte("abc")})
	if _, err := HandleMachineFiles(ctx, host, reg, 128, proto.MethodMachineFilesUploadChunk, chunkRaw); !errors.Is(err, UploadRetired) {
		t.Fatalf("upload chunk after abortAll: got %v, want filelocal.UploadRetired", err)
	}
	endRaw, _ := json.Marshal(proto.MachineFileUploadEndRequest{UploadID: upID})
	if _, err := HandleMachineFiles(ctx, host, reg, 128, proto.MethodMachineFilesUploadEnd, endRaw); !errors.Is(err, UploadRetired) {
		t.Fatalf("upload end after abortAll: got %v, want filelocal.UploadRetired", err)
	}
}

// TestMachineFilesWindowsUnsafePathValidation pins the pure Windows path/name
// validation and the empty-home comparison that used to live in the node
// package's protected-ancestor test. The node-level protected ancestor
// relocation/planting guard itself is covered over real Node RPC in
// internal/node/integration/fileops.
func TestMachineFilesWindowsUnsafePathValidation(t *testing.T) {
	workDir := t.TempDir()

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
	// The node assertion was isHome(fold(workDir), ""), which the owner host
	// maps to its own empty-home predicate.
	if newBrowserTestHost("").IsHome(machinefile.Fold(workDir)) {
		t.Fatal("IsHome must return false when home is empty")
	}
}
