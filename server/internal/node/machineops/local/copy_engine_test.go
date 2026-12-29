package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type testCopyHost struct {
	home       string
	trashDir   string
	trashSeq   int
	trashed    map[string]string // trashID -> origPath
	beforeTree func()
	zipTemp    string
	trashCalls int
}

func newTestCopyHost(t *testing.T) (*testCopyHost, string) {
	t.Helper()
	home := t.TempDir()
	trash := filepath.Join(t.TempDir(), "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		t.Fatal(err)
	}
	return &testCopyHost{
		home:     home,
		trashDir: trash,
		trashed:  map[string]string{},
		zipTemp:  filepath.Join(t.TempDir(), "persona-zips"),
	}, home
}

func (h *testCopyHost) expand(p, cwd string) string {
	switch {
	case p == "~":
		return h.home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(h.home, strings.TrimPrefix(p, "~/"))
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	case cwd != "":
		return filepath.Clean(filepath.Join(cwd, p))
	default:
		return ""
	}
}

func (h *testCopyHost) WritableDir(dir, cwd string) (string, string, error) {
	shown := h.expand(dir, cwd)
	if shown == "" {
		return "", "", errors.New("empty path")
	}
	real, err := filepath.EvalSymlinks(shown)
	if err != nil {
		return "", "", err
	}
	return shown, real, nil
}

func (h *testCopyHost) ReadEntry(path, cwd string) (string, error) {
	shown := strings.TrimRight(path, "/")
	if shown == "" {
		shown = path
	}
	abs := h.expand(shown, cwd)
	if abs == "" {
		return "", errors.New("empty path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	real := filepath.Join(parent, filepath.Base(abs))
	if _, err := os.Lstat(real); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &rpc.Error{Code: proto.CodeNotFound, Message: fmt.Sprintf("%s is not there", shown)}
		}
		return "", err
	}
	return real, nil
}

func (h *testCopyHost) WritableTree(string) error      { return nil }
func (h *testCopyHost) OffLimitsResolved(string) error { return nil }
func (h *testCopyHost) Logger() *log.Logger            { return log.New(io.Discard, "", 0) }
func (h *testCopyHost) BeforeTree() func()             { return h.beforeTree }
func (h *testCopyHost) ZipTempBase() string {
	if h.zipTemp != "" {
		return h.zipTemp
	}
	return filepath.Join(os.TempDir(), "persona-zips")
}

func (h *testCopyHost) ToTrash(real, _ string) (string, error) {
	h.trashCalls++
	h.trashSeq++
	id := fmt.Sprintf("trash-%d", h.trashSeq)
	dst := filepath.Join(h.trashDir, id)
	if err := os.Rename(real, dst); err != nil {
		return "", err
	}
	h.trashed[id] = real
	return id, nil
}

func (h *testCopyHost) RestoreFiles(ids []string) (map[string]any, error) {
	for _, id := range ids {
		orig, ok := h.trashed[id]
		if !ok {
			return nil, errors.New("unknown trash id")
		}
		if _, err := os.Lstat(orig); err == nil {
			return nil, &rpc.Error{Code: proto.CodeExists, Message: "exists"}
		}
		if err := os.Rename(filepath.Join(h.trashDir, id), orig); err != nil {
			return nil, err
		}
		delete(h.trashed, id)
	}
	return map[string]any{"restored": ids}, nil
}

type testProgress struct {
	rep        *OperationReporter
	afterWrite func()
}

func (p testProgress) Totals(files int, bytes int64) {
	if p.rep != nil {
		p.rep.Totals(files, bytes)
	}
}

func (p testProgress) FileDone() {
	if p.rep != nil {
		p.rep.FileDone()
	}
}

func (p testProgress) Bytes(n int64) {
	if p.rep != nil {
		p.rep.Bytes(n)
	}
	if n > 0 && p.afterWrite != nil {
		p.afterWrite()
	}
}

func makeCopyTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantRPCCode(t *testing.T, err error, code string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

// TestCopyExistsErrorCarriesNameData pins the conflict contract the web FileOps
// UI reads: the error serializes with code "exists" and data.name set to the
// conflicting entry name.
func TestCopyExistsErrorCarriesNameData(t *testing.T) {
	err := copyExistsError("foo.txt")
	re, ok := err.(*rpc.Error)
	if !ok {
		t.Fatalf("want *rpc.Error, got %T", err)
	}
	if re.Code != proto.CodeExists {
		t.Fatalf("code=%q want %q", re.Code, proto.CodeExists)
	}
	if len(re.Data) == 0 {
		t.Fatal("copyExistsError dropped structured Data")
	}

	var wire struct {
		Code string `json:"code"`
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	raw, err := json.Marshal(err)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if wire.Code != "exists" {
		t.Fatalf("wire code=%q want %q (raw=%s)", wire.Code, proto.CodeExists, raw)
	}
	if wire.Data.Name != "foo.txt" {
		t.Fatalf("data.name=%q want %q (raw=%s)", wire.Data.Name, "foo.txt", raw)
	}
}

func TestCopyOneDoesNotDestroyPreExistingDestinationOnCollision(t *testing.T) {
	host, home := newTestCopyHost(t)
	eng := NewCopyEngine(host, host)
	makeCopyTestFile(t, filepath.Join(home, "proj", "a.txt"), "new-a")
	makeCopyTestFile(t, filepath.Join(home, "proj", "dir", "inside.txt"), "new-dir")
	if err := os.MkdirAll(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent file created at dest/a.txt before copyTree must survive intact and return CodeExists.
	destFile := filepath.Join(home, "dest", "a.txt")
	host.beforeTree = func() {
		makeCopyTestFile(t, destFile, "precious-existing-file")
	}
	_, err := eng.CopyFiles(context.Background(), []string{"~/proj/a.txt"}, "", "~/dest", "", testProgress{})
	wantRPCCode(t, err, proto.CodeExists)
	if got, rerr := os.ReadFile(destFile); rerr != nil || string(got) != "precious-existing-file" {
		t.Fatalf("colliding file was destroyed or altered: got=%q err=%v", string(got), rerr)
	}

	// 2. Concurrent directory tree created at dest/dir before copyTree must survive intact and return CodeExists.
	destDir := filepath.Join(home, "dest", "dir")
	host.beforeTree = func() {
		makeCopyTestFile(t, filepath.Join(destDir, "keep.txt"), "precious-existing-dir")
	}
	_, err = eng.CopyFiles(context.Background(), []string{"~/proj/dir"}, "", "~/dest", "", testProgress{})
	wantRPCCode(t, err, proto.CodeExists)
	if got, rerr := os.ReadFile(filepath.Join(destDir, "keep.txt")); rerr != nil || string(got) != "precious-existing-dir" {
		t.Fatalf("colliding directory tree was destroyed or altered: got=%q err=%v", string(got), rerr)
	}

	// 3. Symlink copy collision must preserve pre-existing destination and return CodeExists.
	if runtime.GOOS != "windows" {
		srcLink := filepath.Join(home, "proj", "slink")
		if err := os.Symlink("a.txt", srcLink); err != nil {
			t.Fatal(err)
		}
		destLink := filepath.Join(home, "dest", "slink")
		host.beforeTree = func() {
			makeCopyTestFile(t, destLink, "precious-before-symlink")
		}
		_, err = eng.CopyFiles(context.Background(), []string{"~/proj/slink"}, "", "~/dest", "", testProgress{})
		wantRPCCode(t, err, proto.CodeExists)
		if got, rerr := os.ReadFile(destLink); rerr != nil || string(got) != "precious-before-symlink" {
			t.Fatalf("colliding entry before symlink was destroyed: got=%q err=%v", string(got), rerr)
		}
	}

	// 4. conflict=keep retries onto the next free suffix when a concurrent writer takes the candidate name.
	keepTaken := filepath.Join(home, "dest", "a 2.txt")
	once := false
	host.beforeTree = func() {
		if !once {
			once = true
			makeCopyTestFile(t, keepTaken, "racer-took-2")
		}
	}
	out, err := eng.CopyFiles(context.Background(), []string{"~/proj/a.txt"}, "", "~/dest", proto.UploadConflictKeep, testProgress{})
	if err != nil {
		t.Fatalf("conflict=keep retry failed: %v", err)
	}
	if len(out.Copied) != 1 || out.Copied[0].To != "~/dest/a 3.txt" {
		t.Fatalf("conflict=keep did not advance past collision: %+v", out)
	}
	if got, rerr := os.ReadFile(keepTaken); rerr != nil || string(got) != "racer-took-2" {
		t.Fatalf("conflict=keep destroyed colliding a 2.txt: got=%q err=%v", string(got), rerr)
	}
	if got, rerr := os.ReadFile(filepath.Join(home, "dest", "a 3.txt")); rerr != nil || string(got) != "new-a" {
		t.Fatalf("conflict=keep a 3.txt content mismatch: got=%q err=%v", string(got), rerr)
	}

	// 5. conflict=replace concurrent collision after ToTrash preserves the racer's file and returns CodeExists + trash_id.
	if runtime.GOOS != "windows" {
		makeCopyTestFile(t, filepath.Join(home, "dest", "rep.txt"), "original-rep")
		makeCopyTestFile(t, filepath.Join(home, "proj", "rep.txt"), "new-rep")
		host.beforeTree = func() {
			makeCopyTestFile(t, filepath.Join(home, "dest", "rep.txt"), "racer-rep")
		}
		_, err = eng.CopyFiles(context.Background(), []string{"~/proj/rep.txt"}, "", "~/dest", proto.UploadConflictReplace, testProgress{})
		wantRPCCode(t, err, proto.CodeExists)
		var rerr *rpc.Error
		if !errors.As(err, &rerr) {
			t.Fatalf("expected *rpc.Error with trash metadata, got %T: %v", err, err)
		}
		var payload struct {
			Name    string `json:"name"`
			Trashed []struct {
				Path    string `json:"path"`
				TrashID string `json:"trash_id"`
			} `json:"trashed"`
		}
		if uerr := json.Unmarshal(rerr.Data, &payload); uerr != nil || len(payload.Trashed) != 1 || payload.Trashed[0].TrashID == "" {
			t.Fatalf("expected trashed[0].trash_id in CodeExists Data, got raw=%s err=%v", string(rerr.Data), uerr)
		}
		if got, rerr := os.ReadFile(filepath.Join(home, "dest", "rep.txt")); rerr != nil || string(got) != "racer-rep" {
			t.Fatalf("conflict=replace destroyed racer file: got=%q err=%v", string(got), rerr)
		}
	}

	// 6. A pre-creation error (e.g. context.Canceled) when destination concurrently appears must NOT be misclassified as CodeExists,
	// and must leave the concurrently created destination intact.
	cancelFile := filepath.Join(home, "proj", "cancel.txt")
	makeCopyTestFile(t, cancelFile, "src-cancel")
	cancelDest := filepath.Join(home, "dest", "cancel.txt")
	cancelCtx, cancel := context.WithCancel(context.Background())
	host.beforeTree = func() {
		makeCopyTestFile(t, cancelDest, "racer-cancel")
		cancel()
	}
	_, err = eng.CopyFiles(cancelCtx, []string{"~/proj/cancel.txt"}, "", "~/dest", "", testProgress{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-creation cancellation with concurrent dest, got: %v", err)
	}
	if got, rerr := os.ReadFile(cancelDest); rerr != nil || string(got) != "racer-cancel" {
		t.Fatalf("cancelled copy modified concurrent destination: got=%q err=%v", string(got), rerr)
	}

	// 7. Rollback of a partially copied directory containing a read-only (0555) subdirectory removes the entire created tree.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		host.beforeTree = nil
		roTree := filepath.Join(home, "proj", "rotree")
		roSub := filepath.Join(roTree, "01-ro")
		makeCopyTestFile(t, filepath.Join(roSub, "inner.txt"), "inner")
		makeCopyTestFile(t, filepath.Join(roTree, "99-big.txt"), strings.Repeat("z", 64*1024))
		if err := os.Chmod(roSub, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roSub, 0o755) })
		roCtx, roCancel := context.WithCancel(context.Background())
		writes := 0
		sawRODir := false
		prog := testProgress{
			afterWrite: func() {
				writes++
				if writes >= 2 {
					if st, serr := os.Stat(filepath.Join(home, "dest", "rotree", "01-ro")); serr == nil && st.Mode().Perm() == 0o555 {
						sawRODir = true
					}
					roCancel()
				}
			},
		}
		_, err = eng.CopyFiles(roCtx, []string{"~/proj/rotree"}, "", "~/dest", "", prog)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during rotree copy, got: %v", err)
		}
		if !sawRODir {
			t.Fatal("test setup: dest/rotree/01-ro was not created with mode 0555 before cancellation")
		}
		if _, serr := os.Lstat(filepath.Join(home, "dest", "rotree")); !os.IsNotExist(serr) {
			t.Fatalf("rollback left partially copied 0555 directory tree behind: %v", serr)
		}
	}
	host.beforeTree = nil

	// 8. Deeply nested directory tree copies in O(1) directory file descriptors without EMFILE.
	if runtime.GOOS != "windows" {
		deepRoot := filepath.Join(home, "proj", "deep")
		cur := deepRoot
		const depth = 150
		for range depth {
			cur = filepath.Join(cur, "d")
		}
		makeCopyTestFile(t, filepath.Join(cur, "leaf.txt"), "deep-leaf")
		if _, err := eng.CopyFiles(context.Background(), []string{"~/proj/deep"}, "", "~/dest", "", testProgress{}); err != nil {
			t.Fatalf("deep directory copy failed: %v", err)
		}
		dstLeaf := filepath.Join(home, "dest", "deep")
		for range depth {
			dstLeaf = filepath.Join(dstLeaf, "d")
		}
		if got, rerr := os.ReadFile(filepath.Join(dstLeaf, "leaf.txt")); rerr != nil || string(got) != "deep-leaf" {
			t.Fatalf("deep leaf content mismatch: got=%q err=%v", string(got), rerr)
		}
	}
}

func (h *testCopyHost) RestoreForCopy(ids []string) error {
	_, err := h.RestoreFiles(ids)
	return err
}
