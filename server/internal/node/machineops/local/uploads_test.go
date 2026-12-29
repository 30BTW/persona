package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

var uploadNow = time.Date(2026, 10, 29, 15, 30, 12, 0, time.Local)

type testUploadFS struct{}

func (testUploadFS) RenamePart(from, to string, noReplace bool) error {
	if noReplace {
		return os.Link(from, to)
	}
	return os.Rename(from, to)
}
func (testUploadFS) UnpackStaging(_, _ string) (string, int, int, error) {
	return "", 0, 0, errors.New("unpack not used by basic upload tests")
}
func (testUploadFS) PlaceUnpacked(_, _, _, _ string, _ func(string) error) (string, error) {
	return "", errors.New("place not used by basic upload tests")
}

func newTestUploads(t *testing.T) (*Uploads, string) {
	t.Helper()
	dir := t.TempDir()
	return NewUploads(testUploadFS{}), dir
}

func beginTemp(t *testing.T, u *Uploads, dir, name string, size int64) string {
	t.Helper()
	id, err := u.BeginIn(dir, name, size, proto.MaxUploadBytes, false)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func sendFile(t *testing.T, u *Uploads, dir, name string, data []byte, chunk int) (string, error) {
	t.Helper()
	id := beginTemp(t, u, dir, name, int64(len(data)))
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		if _, err := u.Chunk(id, int64(off), data[off:end]); err != nil {
			return "", err
		}
	}
	f, err := u.EndFile(id, uploadNow)
	if err != nil {
		return "", err
	}
	return f.Path, nil
}

func awaitUpload[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("upload operation did not settle")
		var zero T
		return zero
	}
}

type gatedUploadFile struct {
	UploadFile
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	onClose bool
	closes  atomic.Int32
}

func (f *gatedUploadFile) wait() {
	f.once.Do(func() { close(f.entered) })
	<-f.release
}
func (f *gatedUploadFile) Write(p []byte) (int, error) {
	if !f.onClose {
		f.wait()
	}
	return f.UploadFile.Write(p)
}
func (f *gatedUploadFile) Close() error {
	if f.onClose {
		f.wait()
	}
	f.closes.Add(1)
	return f.UploadFile.Close()
}

func gateUpload(t *testing.T, u *Uploads, id string, onClose bool) (*gatedUploadFile, string) {
	t.Helper()
	up := u.lookup(id)
	up.mu.Lock()
	defer up.mu.Unlock()
	g := &gatedUploadFile{UploadFile: up.f, entered: make(chan struct{}), release: make(chan struct{}), onClose: onClose}
	up.f = g
	t.Cleanup(func() {
		select {
		case <-g.release:
		default:
			close(g.release)
		}
	})
	return g, g.Name()
}

func assertRetired(t *testing.T, u *Uploads, id, part string) {
	t.Helper()
	if u.lookup(id) != nil {
		t.Error("retired upload returned to the registry")
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf("part file remains: %v", err)
	}
	if _, err := u.Chunk(id, 0, []byte("x")); !errors.Is(err, UploadRetired) {
		t.Errorf("retired upload accepted a chunk: %v", err)
	}
	if _, err := u.EndFile(id, time.Now()); !errors.Is(err, UploadRetired) {
		t.Errorf("retired upload accepted end: %v", err)
	}
}

func TestUploadInChunks(t *testing.T) {
	u, dir := newTestUploads(t)
	data := bytes.Repeat([]byte("0123456789"), 1000)
	path, err := sendFile(t, u, dir, "report.pdf", data, 777)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "report-20261029-153012.pdf") || !filepath.IsAbs(path) {
		t.Fatalf("path %s", path)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("left %v", ents)
	}

	again, err := sendFile(t, u, dir, "report.pdf", data[:10], 4)
	if err != nil {
		t.Fatal(err)
	}
	b := filepath.Base(again)
	if again == path || !bytes.HasPrefix([]byte(b), []byte("report-20261029-153012-")) || !bytes.HasSuffix([]byte(b), []byte(".pdf")) || len(b) != len("report-20261029-153012-abcd.pdf") {
		t.Fatalf("second: %s", again)
	}
	if p, err := sendFile(t, u, dir, "empty.txt", nil, 1); err != nil || filepath.Base(p) != "empty-20261029-153012.txt" {
		t.Fatalf("empty: %s %v", p, err)
	}
}

func TestUploadRefusals(t *testing.T) {
	u, dir := newTestUploads(t)
	if _, err := u.BeginIn(dir, "big.bin", proto.MaxUploadBytes+1, proto.MaxUploadBytes, false); err == nil {
		t.Fatal("too large")
	}
	if _, err := u.BeginIn(dir, "x", -1, proto.MaxUploadBytes, false); err == nil {
		t.Fatal("no size")
	}

	id := beginTemp(t, u, dir, "a.txt", 4)
	if _, err := u.Chunk(id, 2, []byte("ab")); err == nil {
		t.Fatal("offset")
	}
	if _, err := u.Chunk(id, 0, []byte("ab")); err == nil {
		t.Fatal("the upload is gone after a bad chunk")
	}
	id = beginTemp(t, u, dir, "a.txt", 4)
	if _, err := u.Chunk(id, 0, []byte("abcde")); err == nil {
		t.Fatal("overflow")
	}
	id = beginTemp(t, u, dir, "a.txt", 4)
	_, _ = u.Chunk(id, 0, []byte("ab"))
	if _, err := u.EndFile(id, uploadNow); err == nil {
		t.Fatal("short")
	}
	id = beginTemp(t, u, dir, "a.txt", 4)
	_, _ = u.Chunk(id, 0, []byte("ab"))
	u.Abort(id)
	if _, err := u.Chunk(id, 2, []byte("cd")); err == nil {
		t.Fatal("aborted")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}

func TestUploadNames(t *testing.T) {
	cases := map[string]string{
		"report.pdf":         "report-20261029-153012.pdf",
		"backup.tar.gz":      "backup-20261029-153012.tar.gz",
		"Makefile":           "Makefile-20261029-153012",
		".env":               ".env-20261029-153012",
		"会议纪要 v2.docx":       "会议纪要 v2-20261029-153012.docx",
		"../../etc/passwd":   ".._.._etc_passwd-20261029-153012",
		"a\\b\nc.txt":        "a_b_c-20261029-153012.txt",
		"..":                 "file-20261029-153012",
		"  ":                 "file-20261029-153012",
		"notes. final draft": "notes. final draft-20261029-153012",
	}
	for in, want := range cases {
		dir := t.TempDir()
		p, err := reserveName(dir, in, uploadNow)
		if err != nil || filepath.Dir(p) != dir || filepath.Base(p) != want {
			t.Errorf("%q -> %q %v, want %q", in, filepath.Base(p), err, want)
		}
	}
	long := repeatRune('长', 200) + ".txt"
	p, err := reserveName(t.TempDir(), long, uploadNow)
	if err != nil || len(filepath.Base(p)) > 255 || !bytes.HasSuffix([]byte(filepath.Base(p)), []byte(".txt")) {
		t.Fatalf("long: %d %v", len(filepath.Base(p)), err)
	}
}

func repeatRune(r rune, n int) string {
	b := make([]rune, n)
	for i := range b {
		b[i] = r
	}
	return string(b)
}

func TestUploadIdleRemovesPart(t *testing.T) {
	dir := t.TempDir()
	u := NewUploads(testUploadFS{})
	synctest.Test(t, func(t *testing.T) {
		id, err := u.BeginIn(dir, "a.txt", 4, proto.MaxUploadBytes, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(UploadIdle) // sleep-ok: synctest virtual clock advance for the idle timer
		synctest.Wait()
		if u.lookup(id) != nil {
			t.Fatal("expired upload remains in registry")
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("left %v", ents)
		}
	})
}
