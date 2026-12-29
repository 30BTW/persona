package machineops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// browserWhiteboxHost adapts a temporary real filesystem to filelocal.BrowserHost
// so *Node-free BrowserEngine read, write, rename, delete, tail, chunk and
// streaming-upload white-box tests run directly in machineops.
type browserWhiteboxHost struct {
	home              string
	logicalDriveRoots func() []string
	previewAfterRead  func()
	writeBeforeVerify func()
}

var _ filelocal.BrowserHost = (*browserWhiteboxHost)(nil)

func (h *browserWhiteboxHost) Home() string { return h.home }

func (h *browserWhiteboxHost) RealPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("path is not absolute: " + path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return localpath.LongPath(path), err
	}
	return filepath.Clean(localpath.LongPath(real)), nil
}

func (h *browserWhiteboxHost) IsPathGuardError(error) bool             { return false }
func (h *browserWhiteboxHost) IsLinkLoopError(error) bool              { return false }
func (h *browserWhiteboxHost) OffLimitsResolved(string) error          { return nil }
func (h *browserWhiteboxHost) ExplainDenied(_ string, err error) error { return err }

func (h *browserWhiteboxHost) StatSafe(path string) (string, os.FileInfo, error) {
	real, err := h.RealPath(path)
	if err != nil {
		return "", nil, err
	}
	st, err := os.Stat(real)
	return real, st, err
}

func (h *browserWhiteboxHost) IsHome(p string) bool {
	if h.home == "" {
		return false
	}
	return strings.EqualFold(p, filepath.ToSlash(filepath.Clean(h.home)))
}

func (h *browserWhiteboxHost) IsManagerDir(string) bool           { return false }
func (h *browserWhiteboxHost) HasProtectedDescendant(string) bool { return false }
func (h *browserWhiteboxHost) InDataDirs(string) []string         { return nil }
func (h *browserWhiteboxHost) SecretBehind(string) bool           { return false }
func (h *browserWhiteboxHost) RenameExclusive(from, to string) error {
	return workspace.RenameExclusive(from, to)
}
func (h *browserWhiteboxHost) PastRevision(string, os.FileInfo) {}

func (h *browserWhiteboxHost) LogicalDriveRoots() []string {
	if h.logicalDriveRoots != nil {
		return h.logicalDriveRoots()
	}
	return nil
}

func (h *browserWhiteboxHost) ListWorkspaces(context.Context) (proto.WorkspacesResponse, error) {
	return proto.WorkspacesResponse{}, nil
}

func (h *browserWhiteboxHost) RecentDirs() []proto.RecentDir { return nil }
func (h *browserWhiteboxHost) PreviewAfterRead() func()      { return h.previewAfterRead }
func (h *browserWhiteboxHost) WriteBeforeVerify() func()     { return h.writeBeforeVerify }

func assertBrowserRPCCode(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected rpc.Error %q, got nil", name, want)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != want {
		t.Fatalf("%s: got %v, want rpc.Error with code %q", name, err, want)
	}
}

func browserTempArtifacts(t *testing.T, dir string) []string {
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

func TestMachineFileRootsIncludeExistingDrivesOnly(t *testing.T) {
	existing := t.TempDir()
	missing := filepath.Join(t.TempDir(), "not-a-drive")
	h := &browserWhiteboxHost{
		home:              t.TempDir(),
		logicalDriveRoots: func() []string { return []string{missing, existing} },
	}
	roots := filelocal.NewBrowserEngine(h).Roots(context.Background())
	var drives []proto.MachineFileRoot
	for _, root := range roots.Roots {
		if root.Kind == "drive" {
			drives = append(drives, root)
		}
	}
	if len(drives) != 1 || filepath.Clean(drives[0].Path) != filepath.Clean(existing) || !drives[0].Exists {
		t.Fatalf("drive roots = %+v, want only existing %q", drives, existing)
	}
}

func TestMachineFilesSingleLevelReadDirAndLabels(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "project")
	nested := filepath.Join(ws, "nested")
	if err := os.MkdirAll(filepath.Join(nested, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "deep", "hidden.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env.example"), []byte("API_KEY=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "tls.key"), []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hub.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "archive.zip"), []byte("PK\x03\x04"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hasSymlinks := os.Symlink(filepath.Join(ws, "README.md"), filepath.Join(ws, "readme-link")) == nil
	if hasSymlinks {
		_ = os.Symlink(filepath.Join(ws, "missing-target"), filepath.Join(ws, "broken-link"))
	}

	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})
	list, err := eng.List(proto.MachineFileListRequest{Path: ws})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	// Strictly single-level: deep/hidden.txt must never appear in ws listing.
	byName := map[string]proto.MachineFileEntry{}
	for _, e := range list.Entries {
		if strings.Contains(e.Name, "deep") || strings.Contains(e.Name, "hidden.txt") {
			t.Fatalf("listing leaked nested entry %q", e.Name)
		}
		byName[e.Name] = e
	}

	// Directory sorted first.
	if len(list.Entries) == 0 || list.Entries[0].Name != "nested" || list.Entries[0].Kind != "dir" {
		t.Fatalf("expected directory 'nested' first, got %+v", list.Entries)
	}
	if !byName[".env"].Sensitive || byName[".env"].SensitiveReason != "env" {
		t.Errorf(".env should be labeled sensitive/env, got %+v", byName[".env"])
	}
	if byName[".env.example"].Sensitive {
		t.Errorf(".env.example should not be labeled sensitive, got %+v", byName[".env.example"])
	}
	if !byName["tls.key"].Sensitive || byName["tls.key"].SensitiveReason != "private_key" {
		t.Errorf("tls.key should be labeled sensitive/private_key, got %+v", byName["tls.key"])
	}
	if !byName["hub.json"].Sensitive || byName["hub.json"].SensitiveReason != "hub_config" {
		t.Errorf("hub.json should be labeled sensitive/hub_config, got %+v", byName["hub.json"])
	}
	if !byName["archive.zip"].Binary {
		t.Errorf("archive.zip should be hinted binary, got %+v", byName["archive.zip"])
	}
	if byName["README.md"].Mode == "" || byName["README.md"].ModTime.IsZero() {
		t.Errorf("README.md missing mode/mtime: %+v", byName["README.md"])
	}
	if hasSymlinks {
		if !byName["readme-link"].Symlink || byName["readme-link"].Kind != "symlink" || byName["readme-link"].TargetKind != "file" {
			t.Errorf("readme-link symlink metadata wrong: %+v", byName["readme-link"])
		}
		if !byName["broken-link"].Symlink || !byName["broken-link"].LinkBroken {
			t.Errorf("broken-link should be marked broken: %+v", byName["broken-link"])
		}
	}

	// Limit truncation check.
	limited, err := eng.List(proto.MachineFileListRequest{Path: ws, Limit: 2})
	if err != nil {
		t.Fatalf("limited list: %v", err)
	}
	if len(limited.Entries) != 2 || !limited.Truncated || limited.Total != len(list.Entries) {
		t.Fatalf("expected 2 truncated entries out of %d, got len=%d truncated=%v total=%d", len(list.Entries), len(limited.Entries), limited.Truncated, limited.Total)
	}
}

func TestMachineFilesPreviewBoundsAndBinaryRefusal(t *testing.T) {
	home := t.TempDir()
	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})

	// Large text file exceeding 2 MiB hard cap.
	line := strings.Repeat("a", 1023) + "\n"
	bigData := strings.Repeat(line, 2500) // ~2.5 MiB
	bigPath := filepath.Join(home, "big.log")
	if err := os.WriteFile(bigPath, []byte(bigData), 0o644); err != nil {
		t.Fatal(err)
	}

	// Requesting above 2 MiB is clamped to hard 2 MiB cap.
	preview, err := eng.Preview(proto.MachineFilePreviewRequest{
		Path:     bigPath,
		MaxBytes: 10 << 20,
	})
	if err != nil {
		t.Fatalf("preview big text: %v", err)
	}
	if preview.Binary {
		t.Fatalf("text file misclassified as binary")
	}
	if !preview.Truncated || preview.MaxBytes != proto.MachineFilePreviewMaxBytes {
		t.Fatalf("expected truncated preview capped at %d, got truncated=%v max=%d", proto.MachineFilePreviewMaxBytes, preview.Truncated, preview.MaxBytes)
	}
	if len(preview.Text) == 0 || len(preview.Text) > proto.MachineFilePreviewMaxBytes {
		t.Fatalf("preview text length out of bounds: %d", len(preview.Text))
	}
	if preview.Revision == "" {
		t.Fatalf("expected non-empty revision for Phase 2 CAS reuse")
	}

	// Binary file (NUL bytes / PNG header) refuses raw text render.
	binPath := filepath.Join(home, "blob.dat")
	binPayload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}, bytes.Repeat([]byte{0x00, 0xff, 0x01}, 64)...)
	if err := os.WriteFile(binPath, binPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	binPreview, err := eng.Preview(proto.MachineFilePreviewRequest{Path: binPath})
	if err != nil {
		t.Fatalf("preview binary: %v", err)
	}
	if !binPreview.Binary || binPreview.Text != "" {
		t.Fatalf("binary preview must refuse raw text render, got binary=%v textLen=%d", binPreview.Binary, len(binPreview.Text))
	}
}

func TestMachineFilesTailLargeLog(t *testing.T) {
	home := t.TempDir()
	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})

	var b strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&b, "line-%05d payload-中文-log-entry\n", i)
	}
	logPath := filepath.Join(home, "app.log")
	if err := os.WriteFile(logPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := eng.Tail(proto.MachineFileTailRequest{
		Path:  logPath,
		Lines: 10,
	})
	if err != nil {
		t.Fatalf("tail: %v", err)
	}
	if res.Binary {
		t.Fatalf("log misclassified as binary")
	}
	if res.Lines != 10 || !res.Truncated || res.Offset <= 0 {
		t.Fatalf("expected 10 truncated trailing lines, got lines=%d truncated=%v offset=%d", res.Lines, res.Truncated, res.Offset)
	}
	gotLines := strings.Split(strings.TrimSuffix(res.Text, "\n"), "\n")
	if len(gotLines) != 10 || !strings.HasPrefix(gotLines[0], "line-04991 ") || !strings.HasPrefix(gotLines[9], "line-05000 ") {
		t.Fatalf("unexpected tail lines: first=%q last=%q count=%d", gotLines[0], gotLines[len(gotLines)-1], len(gotLines))
	}

	// Byte-bounded tail must stay within MaxBytes and start cleanly on a valid UTF-8 line boundary.
	capped, err := eng.Tail(proto.MachineFileTailRequest{
		Path:     logPath,
		Lines:    500,
		MaxBytes: 512,
	})
	if err != nil {
		t.Fatalf("byte-capped tail: %v", err)
	}
	if capped.BytesRead > 512 || !capped.Truncated || !strings.HasPrefix(capped.Text, "line-") {
		t.Fatalf("byte-capped tail invalid: bytes=%d truncated=%v prefix=%q", capped.BytesRead, capped.Truncated, capped.Text[:min(20, len(capped.Text))])
	}

	// Binary file refused by tail too.
	binPath := filepath.Join(home, "dump.bin")
	if err := os.WriteFile(binPath, []byte{0x00, 0x01, 0x02, 'a', 'b', '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	binTail, err := eng.Tail(proto.MachineFileTailRequest{Path: binPath, Lines: 5})
	if err != nil {
		t.Fatalf("tail binary: %v", err)
	}
	if !binTail.Binary || binTail.Text != "" {
		t.Fatalf("tail must refuse raw text for binary file, got %+v", binTail)
	}
}

func TestMachineFilesRootsAndChunkedDownload(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1024) // 16 KiB
	filePath := filepath.Join(home, "artifact.txt")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})
	roots := eng.Roots(context.Background())
	if roots.Home != home || len(roots.Roots) < 2 {
		t.Fatalf("expected home and .config roots, got %+v", roots)
	}
	if roots.Roots[0].Kind != "home" || roots.Roots[0].Path != home {
		t.Fatalf("expected $HOME first, got %+v", roots.Roots[0])
	}

	// Chunk metadata call (Length=0) followed by streaming reads.
	head, err := eng.Chunk(proto.MachineFileChunkRequest{Path: filePath})
	if err != nil {
		t.Fatalf("chunk head: %v", err)
	}
	if head.Size != int64(len(payload)) || head.Revision == "" || len(head.Data) != 0 {
		t.Fatalf("unexpected chunk head: %+v", head)
	}
	var assembled []byte
	for off := int64(0); off < head.Size; off += 4096 {
		c, err := eng.Chunk(proto.MachineFileChunkRequest{
			Path:     head.Path,
			Offset:   off,
			Length:   4096,
			Revision: head.Revision,
		})
		if err != nil {
			t.Fatalf("chunk at %d: %v", off, err)
		}
		assembled = append(assembled, c.Data...)
	}
	if !bytes.Equal(assembled, payload) {
		t.Fatalf("reassembled chunk payload mismatch")
	}

	// Revision mismatch returns BrowserFileChangedMarker.
	_, err = eng.Chunk(proto.MachineFileChunkRequest{
		Path:     head.Path,
		Offset:   0,
		Length:   64,
		Revision: "stale-rev",
	})
	if !errors.Is(err, filelocal.BrowserFileChangedMarker) {
		t.Fatalf("expected BrowserFileChangedMarker on stale revision, got %v", err)
	}
}

func TestMachineFilesWritePreRenamePathSwapRefused(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	realTarget := filepath.Join(root, "real-target.txt")
	if err := os.WriteFile(realTarget, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	altHardLink := filepath.Join(root, "alt-hardlink.txt")
	if err := os.Link(realTarget, altHardLink); err != nil {
		t.Skipf("hard links unsupported on this platform/fs: %v", err)
	}
	displayLink := filepath.Join(root, "edit-link.txt")
	if err := os.Symlink(realTarget, displayLink); err != nil {
		t.Skipf("symlinks unsupported on this platform/fs: %v", err)
	}

	host := &browserWhiteboxHost{home: home}
	eng := filelocal.NewBrowserEngine(host)
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: displayLink, Root: root})
	if err != nil {
		t.Fatalf("preview displayLink: %v", err)
	}

	// Before pre-rename re-verification, replace realTarget with unrelated external content and
	// repoint displayLink to altHardLink (which still shares the original inode, size, mode, and mtime).
	// Without comparing rechecked == res.CanonicalPath, sameFileRead(st, now) would pass and rename
	// would clobber the unrelated file now sitting at res.CanonicalPath.
	unrelatedText := "unrelated-external-content\n"
	host.writeBeforeVerify = func() {
		replacement := filepath.Join(root, "unrelated-new.txt")
		if err := os.WriteFile(replacement, []byte(unrelatedText), 0o644); err != nil {
			t.Errorf("write replacement: %v", err)
			return
		}
		if err := os.Rename(replacement, realTarget); err != nil {
			t.Errorf("replace realTarget: %v", err)
			return
		}
		if err := os.Remove(displayLink); err != nil {
			t.Errorf("remove displayLink: %v", err)
			return
		}
		if err := os.Symlink(altHardLink, displayLink); err != nil {
			t.Errorf("repoint displayLink to altHardLink: %v", err)
		}
	}

	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             displayLink,
		Root:             root,
		Text:             "attacker-edit\n",
		ExpectedMtime:    prev.ModTime,
		ExpectedSHA256:   prev.SHA256,
		ExpectedRevision: prev.Revision,
	})
	assertBrowserRPCCode(t, "pre-rename display path swapped to alternate hard link", err, proto.CodeMachineFileBoundary)

	if got, err := os.ReadFile(realTarget); err != nil || string(got) != unrelatedText {
		t.Fatalf("unrelated file at original canonical path was clobbered: got=%q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(altHardLink); err != nil || string(got) != "original\n" {
		t.Fatalf("alternate hard link was modified: got=%q err=%v", string(got), err)
	}
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp file leaked after refused pre-rename path swap: %v", left)
	}

	// Second check: replacing a non-symlink file in place with a different inode that carries the
	// exact same size and mtime must also be refused by sameFileRead.
	plain := filepath.Join(root, "plain.txt")
	if err := os.WriteFile(plain, []byte("same-len!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plainPrev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: plain, Root: root})
	if err != nil {
		t.Fatalf("preview plain: %v", err)
	}
	host.writeBeforeVerify = func() {
		other := filepath.Join(root, "plain-other.txt")
		if err := os.WriteFile(other, []byte("DIFF-LEN!\n"), 0o644); err != nil {
			t.Errorf("write other: %v", err)
			return
		}
		if err := os.Chtimes(other, plainPrev.ModTime, plainPrev.ModTime); err != nil {
			t.Errorf("chtimes other: %v", err)
			return
		}
		if err := os.Rename(other, plain); err != nil {
			t.Errorf("swap plain: %v", err)
		}
	}

	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             plain,
		Root:             root,
		Text:             "edited-plain\n",
		ExpectedMtime:    plainPrev.ModTime,
		ExpectedSHA256:   plainPrev.SHA256,
		ExpectedRevision: plainPrev.Revision,
	})
	assertBrowserRPCCode(t, "pre-rename same-size/same-mtime inode swap", err, proto.CodeFileChanged)
	if got, err := os.ReadFile(plain); err != nil || string(got) != "DIFF-LEN!\n" {
		t.Fatalf("swapped file at plain path was clobbered: got=%q err=%v", string(got), err)
	}
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp file leaked after inode swap refusal: %v", left)
	}
}

func TestMachineFilesPreviewDetectsConcurrentModification(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "live.txt")
	if err := os.WriteFile(target, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(target, t0, t0); err != nil {
		t.Fatal(err)
	}

	host := &browserWhiteboxHost{home: home}
	eng := filelocal.NewBrowserEngine(host)

	// 1. Transient concurrent write during attempt 1 triggers a retry and returns consistent text/mtime/sha256.
	calls := 0
	host.previewAfterRead = func() {
		calls++
		if calls == 1 {
			if err := os.WriteFile(target, []byte("v2-updated\n"), 0o644); err != nil {
				t.Errorf("concurrent write: %v", err)
				return
			}
			t1 := t0.Add(2 * time.Second)
			if err := os.Chtimes(target, t1, t1); err != nil {
				t.Errorf("chtimes v2: %v", err)
			}
		}
	}
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: target, Root: root})
	if err != nil {
		t.Fatalf("preview with transient mutation: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 preview attempts after concurrent mutation, got %d", calls)
	}
	if prev.Text != "v2-updated\n" || prev.SHA256 != machinefile.SHA256HexBytes([]byte("v2-updated\n")) || !prev.Editable {
		t.Fatalf("preview returned inconsistent snapshot after retry: %+v", prev)
	}
	// Subsequent CAS write using the retried preview succeeds cleanly.
	host.previewAfterRead = nil
	if _, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:             target,
		Root:             root,
		Text:             "v3-saved\n",
		ExpectedMtime:    prev.ModTime,
		ExpectedSHA256:   prev.SHA256,
		ExpectedRevision: prev.Revision,
	}); err != nil {
		t.Fatalf("CAS write after retried preview failed: %v", err)
	}

	// 2. Persistent concurrent modification on every attempt returns CodeFileChanged instead of inconsistent CAS metadata.
	seq := 0
	host.previewAfterRead = func() {
		seq++
		content := "mutated-" + strings.Repeat("x", seq) + "\n"
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Errorf("persistent write %d: %v", seq, err)
			return
		}
		ts := time.Now().UTC().Add(time.Duration(seq) * 2 * time.Second)
		_ = os.Chtimes(target, ts, ts)
	}
	_, err = eng.Preview(proto.MachineFilePreviewRequest{Path: target, Root: root})
	assertBrowserRPCCode(t, "preview under continuous concurrent writes", err, proto.CodeFileChanged)
}

func TestMachineFilesCreateRenameDeleteAndGuards(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside, filepath.Join(home, ".persona")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hasSymlinks := os.Symlink(outside, filepath.Join(root, "escape-dir")) == nil
	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})

	// Create dir + file inside root.
	dirResp, err := eng.Create(proto.MachineFileCreateRequest{
		Dir:  root,
		Name: "docs",
		Kind: "dir",
		Root: root,
	})
	if err != nil || dirResp.Entry.Kind != "dir" {
		t.Fatalf("create dir: %v %+v", err, dirResp)
	}
	fileResp, err := eng.Create(proto.MachineFileCreateRequest{
		Dir:  dirResp.Entry.Path,
		Name: "readme.md",
		Kind: "file",
		Root: root,
		Text: "# Hello\n",
	})
	if err != nil || fileResp.Entry.Kind != "file" || fileResp.SHA256 == "" {
		t.Fatalf("create file: %v %+v", err, fileResp)
	}

	// Duplicate create refused with CodeExists.
	_, err = eng.Create(proto.MachineFileCreateRequest{
		Dir:  dirResp.Entry.Path,
		Name: "readme.md",
		Kind: "file",
		Root: root,
	})
	assertBrowserRPCCode(t, "duplicate create", err, proto.CodeExists)

	// Invalid names and escaping symlink parent refused.
	_, err = eng.Create(proto.MachineFileCreateRequest{Dir: root, Name: "../escape.txt", Kind: "file", Root: root})
	assertBrowserRPCCode(t, "dotdot create name", err, proto.CodeMachineFileBoundary)
	if hasSymlinks {
		_, err = eng.Create(proto.MachineFileCreateRequest{Dir: filepath.Join(root, "escape-dir"), Name: "x.txt", Kind: "file", Root: root})
		assertBrowserRPCCode(t, "create inside escaping symlink dir", err, proto.CodeMachineFileBoundary)
	}
	// Sensitive file creation requires ConfirmSensitive.
	_, err = eng.Create(proto.MachineFileCreateRequest{Dir: root, Name: ".env.local", Kind: "file", Root: root, Text: "K=1\n"})
	assertBrowserRPCCode(t, "create sensitive without confirm", err, proto.CodeMachineFileSensitiveConfirm)
	envCreated, err := eng.Create(proto.MachineFileCreateRequest{Dir: root, Name: ".env.local", Kind: "file", Root: root, Text: "K=1\n", ConfirmSensitive: true})
	if err != nil || !envCreated.Entry.Sensitive {
		t.Fatalf("create sensitive with confirm: %v %+v", err, envCreated)
	}

	// Rename & move within allowed root.
	moved, err := eng.Rename(proto.MachineFileRenameRequest{
		Path:     fileResp.Entry.Path,
		DestPath: filepath.Join(root, "README.md"),
		Root:     root,
	})
	if err != nil || moved.Name != "README.md" {
		t.Fatalf("rename/move file: %v %+v", err, moved)
	}
	// Refuse moving outside root or moving dir into itself.
	_, err = eng.Rename(proto.MachineFileRenameRequest{
		Path:     moved.Path,
		DestPath: filepath.Join(outside, "stolen.md"),
		Root:     root,
	})
	assertBrowserRPCCode(t, "move outside root", err, proto.CodeMachineFileBoundary)
	_, err = eng.Rename(proto.MachineFileRenameRequest{
		Path:     dirResp.Entry.Path,
		DestPath: filepath.Join(dirResp.Entry.Path, "nested"),
		Root:     root,
	})
	assertBrowserRPCCode(t, "move dir into itself", err, proto.CodeMachineFileBoundary)
	// Sensitive rename requires confirmation.
	_, err = eng.Rename(proto.MachineFileRenameRequest{
		Path:     envCreated.Entry.Path,
		DestPath: filepath.Join(root, ".env.prod"),
		Root:     root,
	})
	assertBrowserRPCCode(t, "rename sensitive without confirm", err, proto.CodeMachineFileSensitiveConfirm)

	// Non-recursive safe-delete guardrail: non-empty dir refused.
	if _, err := eng.Create(proto.MachineFileCreateRequest{Dir: dirResp.Entry.Path, Name: "child.txt", Kind: "file", Root: root}); err != nil {
		t.Fatal(err)
	}
	_, err = eng.Delete(proto.MachineFileDeleteRequest{Path: dirResp.Entry.Path, Root: root})
	assertBrowserRPCCode(t, "delete non-empty dir", err, proto.CodeMachineFileNotEmpty)

	// Delete child, then empty dir succeeds.
	if _, err := eng.Delete(proto.MachineFileDeleteRequest{Path: filepath.Join(dirResp.Entry.Path, "child.txt"), Root: root}); err != nil {
		t.Fatalf("delete child: %v", err)
	}
	if _, err := eng.Delete(proto.MachineFileDeleteRequest{Path: dirResp.Entry.Path, Root: root}); err != nil {
		t.Fatalf("delete empty dir: %v", err)
	}

	// Deleting a symlink removes ONLY the symlink, never the target.
	if hasSymlinks {
		keepTarget := filepath.Join(root, "keep.txt")
		if err := os.WriteFile(keepTarget, []byte("stay"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(root, "keep-link.txt")
		if err := os.Symlink(keepTarget, linkPath); err != nil {
			t.Fatal(err)
		}
		delLink, err := eng.Delete(proto.MachineFileDeleteRequest{Path: linkPath, Root: root})
		if err != nil || delLink.Kind != "symlink" {
			t.Fatalf("delete symlink: %v %+v", err, delLink)
		}
		if _, err := os.Stat(keepTarget); err != nil {
			t.Fatalf("deleting symlink removed its target: %v", err)
		}
	}

	// Renaming onto an existing hard link to the same inode must fail with CodeExists (not POSIX no-op).
	hlSrc := filepath.Join(root, "hardlink-a.txt")
	hlDst := filepath.Join(root, "hardlink-b.txt")
	if err := os.WriteFile(hlSrc, []byte("same-inode\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Link(hlSrc, hlDst) == nil {
		_, err = eng.Rename(proto.MachineFileRenameRequest{
			Path:     hlSrc,
			DestPath: hlDst,
			Root:     root,
		})
		assertBrowserRPCCode(t, "rename onto hard link in same dir", err, proto.CodeExists)
		if _, statErr := os.Lstat(hlSrc); statErr != nil {
			t.Fatalf("source hard link unexpectedly removed: %v", statErr)
		}
		subDir := filepath.Join(root, "hl-sub")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		hlSubDst := filepath.Join(subDir, "hardlink-c.txt")
		if err := os.Link(hlSrc, hlSubDst); err != nil {
			t.Fatal(err)
		}
		_, err = eng.Rename(proto.MachineFileRenameRequest{
			Path:     hlSrc,
			DestPath: hlSubDst,
			Root:     root,
		})
		assertBrowserRPCCode(t, "rename onto hard link in subdir", err, proto.CodeExists)
		if _, statErr := os.Lstat(hlSrc); statErr != nil {
			t.Fatalf("source hard link unexpectedly removed after cross-dir check: %v", statErr)
		}
	}

	// Refuse deleting root boundary itself and sensitive files without confirm.
	_, err = eng.Delete(proto.MachineFileDeleteRequest{Path: root, Root: root})
	assertBrowserRPCCode(t, "delete root boundary", err, proto.CodeMachineFileBoundary)
	_, err = eng.Delete(proto.MachineFileDeleteRequest{Path: envCreated.Entry.Path, Root: root})
	assertBrowserRPCCode(t, "delete sensitive without confirm", err, proto.CodeMachineFileSensitiveConfirm)
	if _, err := eng.Delete(proto.MachineFileDeleteRequest{Path: envCreated.Entry.Path, Root: root, ConfirmSensitive: true}); err != nil {
		t.Fatalf("delete sensitive with confirm: %v", err)
	}
}

func TestMachineFilesStreamingUploadSizeCapsAndAbortCleanup(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hasSymlinks := os.Symlink(outside, filepath.Join(root, "escape-dir")) == nil

	eng := filelocal.NewBrowserEngine(&browserWhiteboxHost{home: home})
	var reg filelocal.UploadRegistry
	t.Cleanup(reg.AbortAll)
	const maxBytes int64 = 4096

	// 1. Multi-chunk streaming upload commits atomically and cleans up temp files.
	payload := bytes.Repeat([]byte("upload-stream-data-"), 150) // 2850 bytes <= 4096
	begin, err := eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: "bundle.dat",
		Root: root,
		Size: int64(len(payload)),
	}, maxBytes)
	if err != nil {
		t.Fatalf("upload begin: %v", err)
	}
	for off := 0; off < len(payload); off += 700 {
		end := min(len(payload), off+700)
		if _, err := eng.UploadChunk(&reg, proto.MachineFileUploadChunkRequest{
			UploadID: begin.UploadID,
			Offset:   int64(off),
			Data:     payload[off:end],
		}); err != nil {
			t.Fatalf("upload chunk at %d: %v", off, err)
		}
	}
	done, err := eng.UploadEnd(&reg, proto.MachineFileUploadEndRequest{UploadID: begin.UploadID})
	if err != nil {
		t.Fatalf("upload end: %v", err)
	}
	if done.Size != int64(len(payload)) || done.SHA256 != machinefile.SHA256HexBytes(payload) {
		t.Fatalf("upload result mismatch: %+v", done)
	}
	if got, err := os.ReadFile(filepath.Join(root, "bundle.dat")); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("uploaded file mismatch: err=%v len=%d", err, len(got))
	}
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("leftover temp files after upload commit: %v", left)
	}

	// 2. Duplicate upload refused without overwrite; succeeds with overwrite=true.
	_, err = eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: "bundle.dat",
		Root: root,
		Size: 4,
	}, maxBytes)
	assertBrowserRPCCode(t, "duplicate upload without overwrite", err, proto.CodeExists)

	// 3. Announced size > hard cap rejected before creating temp file.
	_, err = eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: "too-big.bin",
		Root: root,
		Size: 5000,
	}, maxBytes)
	assertBrowserRPCCode(t, "upload exceeds announced cap", err, proto.CodeTooLarge)
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp file leaked on rejected begin: %v", left)
	}

	// 4. Unknown-size (chunked) upload exceeding cap mid-stream aborts and cleans up temp file.
	chunked, err := eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: "overflow.bin",
		Root: root,
		Size: -1,
	}, maxBytes)
	if err != nil {
		t.Fatalf("chunked begin: %v", err)
	}
	if _, err := eng.UploadChunk(&reg, proto.MachineFileUploadChunkRequest{
		UploadID: chunked.UploadID,
		Offset:   0,
		Data:     bytes.Repeat([]byte("a"), 3000),
	}); err != nil {
		t.Fatalf("chunk 1: %v", err)
	}
	_, err = eng.UploadChunk(&reg, proto.MachineFileUploadChunkRequest{
		UploadID: chunked.UploadID,
		Offset:   3000,
		Data:     bytes.Repeat([]byte("b"), 2000),
	})
	assertBrowserRPCCode(t, "mid-stream cap overflow", err, proto.CodeTooLarge)
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp file leaked after mid-stream overflow: %v", left)
	}

	// 5. Explicit abort cleans up partial temp file immediately.
	aborted, err := eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: "aborted.bin",
		Root: root,
		Size: 2048,
	}, maxBytes)
	if err != nil {
		t.Fatalf("abort begin: %v", err)
	}
	if _, err := eng.UploadChunk(&reg, proto.MachineFileUploadChunkRequest{
		UploadID: aborted.UploadID,
		Offset:   0,
		Data:     bytes.Repeat([]byte("x"), 512),
	}); err != nil {
		t.Fatalf("abort chunk: %v", err)
	}
	if left := browserTempArtifacts(t, root); len(left) != 1 {
		t.Fatalf("expected 1 active temp file before abort, got %v", left)
	}
	eng.UploadAbort(&reg, aborted.UploadID)
	if left := browserTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("partial temp file not cleaned on abort: %v", left)
	}
	if _, err := eng.UploadEnd(&reg, proto.MachineFileUploadEndRequest{UploadID: aborted.UploadID}); !errors.Is(err, filelocal.UploadRetired) {
		t.Fatalf("expected UploadRetired finalizing aborted upload, got %v", err)
	}

	// 6. Sensitive upload & escaping symlink dir refused.
	_, err = eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
		Dir:  root,
		Name: ".env",
		Root: root,
		Size: 10,
	}, maxBytes)
	assertBrowserRPCCode(t, "sensitive upload without confirm", err, proto.CodeMachineFileSensitiveConfirm)
	if hasSymlinks {
		_, err = eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
			Dir:  filepath.Join(root, "escape-dir"),
			Name: "pwn.txt",
			Root: root,
			Size: 10,
		}, maxBytes)
		assertBrowserRPCCode(t, "upload into escaping symlink dir", err, proto.CodeMachineFileBoundary)

		// 7. Uploading over an existing leaf symlink (even pointing inside root with overwrite=true) is refused
		// without modifying the symlink's target or leaking temp files.
		realTarget := filepath.Join(root, "real-target.txt")
		if err := os.WriteFile(realTarget, []byte("keep-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		leafLink := filepath.Join(root, "target-link.txt")
		if err := os.Symlink(realTarget, leafLink); err != nil {
			t.Fatal(err)
		}
		danglingLink := filepath.Join(root, "dangling-link.txt")
		if err := os.Symlink(filepath.Join(root, "does-not-exist.txt"), danglingLink); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			desc      string
			name      string
			overwrite bool
		}{
			{"leaf symlink without overwrite", "target-link.txt", false},
			{"leaf symlink with overwrite", "target-link.txt", true},
			{"dangling symlink with overwrite", "dangling-link.txt", true},
		} {
			_, err = eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
				Dir:       root,
				Name:      tc.name,
				Root:      root,
				Size:      7,
				Overwrite: tc.overwrite,
			}, maxBytes)
			assertBrowserRPCCode(t, tc.desc, err, proto.CodeMachineFileBoundary)
		}
		if got, err := os.ReadFile(realTarget); err != nil || string(got) != "keep-me" {
			t.Fatalf("symlink target modified by refused upload: %q err=%v", string(got), err)
		}
		if left := browserTempArtifacts(t, root); len(left) > 0 {
			t.Fatalf("temp file leaked on symlink upload refusal: %v", left)
		}

		// 8. TOCTOU: if a symlink is swapped in at the leaf before upload end, commit is refused and cleaned up.
		toctouBegin, err := eng.UploadBegin(&reg, proto.MachineFileUploadBeginRequest{
			Dir:       root,
			Name:      "toctou-link.txt",
			Root:      root,
			Size:      4,
			Overwrite: true,
		}, maxBytes)
		if err != nil {
			t.Fatalf("toctou begin: %v", err)
		}
		if _, err := eng.UploadChunk(&reg, proto.MachineFileUploadChunkRequest{
			UploadID: toctouBegin.UploadID,
			Offset:   0,
			Data:     []byte("evil"),
		}); err != nil {
			t.Fatalf("toctou chunk: %v", err)
		}
		if err := os.Symlink(realTarget, filepath.Join(root, "toctou-link.txt")); err != nil {
			t.Fatal(err)
		}
		_, err = eng.UploadEnd(&reg, proto.MachineFileUploadEndRequest{UploadID: toctouBegin.UploadID})
		assertBrowserRPCCode(t, "toctou leaf symlink on upload end", err, proto.CodeMachineFileBoundary)
		if got, err := os.ReadFile(realTarget); err != nil || string(got) != "keep-me" {
			t.Fatalf("symlink target modified by TOCTOU upload end: %q err=%v", string(got), err)
		}
		if left := browserTempArtifacts(t, root); len(left) > 0 {
			t.Fatalf("temp file leaked after TOCTOU upload end refusal: %v", left)
		}
	}
}
