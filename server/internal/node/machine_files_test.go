package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// *Node-free BrowserEngine read, roots, preview, tail, chunk and label tests
// live in server/internal/node/machineops/browser_whitebox_test.go. These tests
// pin the *Node path-guard adapter and RPC error translation.

func TestMachineFilesPathAndSymlinkBoundarySafety(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "workspace")
	siblingPrefix := filepath.Join(home, "workspace2")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{
		filepath.Join(root, "sub"),
		siblingPrefix,
		outside,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".persona"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeFile := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(root, "sub", "hello.txt"), []byte("ok\n"))
	writeFile(filepath.Join(siblingPrefix, "secret.txt"), []byte("sibling\n"))
	writeFile(filepath.Join(outside, "escape.txt"), []byte("outside\n"))
	writeFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("PRIVATE KEY"))
	writeFile(filepath.Join(home, ".persona", "hub.json"), []byte(`{"token":"nope"}`))

	if err := os.Symlink(filepath.Join(outside, "escape.txt"), filepath.Join(root, "escape-link.txt")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "sub", "hello.txt"), filepath.Join(root, "inside-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "loop-b"), filepath.Join(root, "loop-a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "loop-a"), filepath.Join(root, "loop-b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh", "id_ed25519"), filepath.Join(root, "ssh-link")); err != nil {
		t.Fatal(err)
	}

	n := &Node{home: home}

	eng := filelocal.NewBrowserEngine(browserHost{n: n})

	assertBoundary := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected boundary refusal, got nil", name)
		}
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeMachineFileBoundary {
			t.Fatalf("%s: got %v, want rpc.Error with code %q", name, err, proto.CodeMachineFileBoundary)
		}
	}

	// Control characters & NUL byte rejection.
	_, err := eng.ResolvePath(filepath.Join(root, "bad\x00name"), root, filelocal.BrowserPathOptions{})
	assertBoundary("nul byte", err)
	_, err = eng.ResolvePath("relative/no-root.txt", "", filelocal.BrowserPathOptions{})
	assertBoundary("relative without root", err)

	// Path traversal out of root via .. and sibling prefix.
	_, err = eng.ResolvePath(filepath.Join(root, "..", "workspace2", "secret.txt"), root, filelocal.BrowserPathOptions{})
	assertBoundary("dotdot traversal to sibling", err)
	_, err = eng.ResolvePath(filepath.Join(siblingPrefix, "secret.txt"), root, filelocal.BrowserPathOptions{})
	assertBoundary("sibling prefix outside root", err)

	// Symlink pointing outside root (leaf and directory ancestor).
	_, err = eng.ResolvePath(filepath.Join(root, "escape-link.txt"), root, filelocal.BrowserPathOptions{})
	assertBoundary("leaf symlink escape", err)
	_, err = eng.ResolvePath(filepath.Join(root, "escape-dir", "escape.txt"), root, filelocal.BrowserPathOptions{})
	assertBoundary("ancestor symlink escape", err)

	// Symlink loop.
	_, err = eng.ResolvePath(filepath.Join(root, "loop-a"), root, filelocal.BrowserPathOptions{})
	assertBoundary("symlink loop", err)

	// Off-limits secrets refused even without a workspace boundary root.
	_, err = eng.ResolvePath("~/.ssh/id_ed25519", "", filelocal.BrowserPathOptions{})
	assertBoundary("direct ssh key", err)
	_, err = eng.ResolvePath("~/.persona/hub.json", "", filelocal.BrowserPathOptions{})
	assertBoundary("direct hub.json", err)
	_, err = eng.ResolvePath(filepath.Join(root, "ssh-link"), "", filelocal.BrowserPathOptions{})
	assertBoundary("symlink to ssh key", err)

	// Symlink inside root pointing inside root is allowed and recorded.
	res, err := eng.ResolvePath(filepath.Join(root, "inside-link.txt"), root, filelocal.BrowserPathOptions{})
	if err != nil {
		t.Fatalf("inside symlink should succeed: %v", err)
	}
	if !res.Symlink || res.LinkTarget == "" {
		t.Fatalf("expected symlink metadata on inside link, got %+v", res)
	}

	// Reusable Phase-2 write helper: AllowMissingLeaf resolves missing targets under existing ancestors
	// and rejects ancestor symlink escapes or off-limits targets.
	newTarget, err := eng.ResolvePath(filepath.Join(root, "sub", "new-dir", "created.txt"), root, filelocal.BrowserPathOptions{AllowMissingLeaf: true})
	if err != nil {
		t.Fatalf("missing leaf inside root should succeed: %v", err)
	}
	if !machinefile.WithinCanonicalRoot(newTarget.CanonicalPath, newTarget.RootPath) {
		t.Fatalf("resolved missing leaf %q outside root %q", newTarget.CanonicalPath, newTarget.RootPath)
	}
	_, err = eng.ResolvePath(filepath.Join(root, "escape-dir", "new-file.txt"), root, filelocal.BrowserPathOptions{AllowMissingLeaf: true})
	assertBoundary("missing leaf through escaping symlink dir", err)
	_, err = eng.ResolvePath("~/.persona/hub.json", "", filelocal.BrowserPathOptions{AllowMissingLeaf: true})
	assertBoundary("missing leaf targeting hub.json", err)
}

func TestMachineFilesChunkTranslatesChangedMarker(t *testing.T) {
	home := t.TempDir()
	filePath := filepath.Join(home, "artifact.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	raw, _ := json.Marshal(proto.MachineFileChunkRequest{
		Path:     filePath,
		Offset:   0,
		Length:   5,
		Revision: "stale-rev",
	})
	_, err := n.handleMachineFiles(context.Background(), proto.MethodMachineFilesChunk, raw)
	if !errors.Is(err, filesHost{}.FileChangedError()) {
		t.Fatalf("expected the file-changed sentinel on stale revision via handleMachineFiles, got %v", err)
	}
}
