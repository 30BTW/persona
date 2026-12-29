package local

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type unpackFS struct {
	mu           sync.Mutex
	staging      string
	placed       int
	placeErr     error
	stageEntered chan struct{}
	releaseStage chan struct{}
}

func (u *unpackFS) RenamePart(from, to string, noReplace bool) error {
	if noReplace {
		return os.Link(from, to)
	}
	return os.Rename(from, to)
}

func (u *unpackFS) UnpackStaging(_, dir string) (string, int, int, error) {
	if u.stageEntered != nil {
		close(u.stageEntered)
		<-u.releaseStage
	}
	staging, err := os.MkdirTemp(dir, "stage-*")
	if err != nil {
		return "", 0, 0, err
	}
	if err := os.WriteFile(filepath.Join(staging, "a.txt"), []byte("x"), 0o600); err != nil {
		return "", 0, 0, err
	}
	u.mu.Lock()
	u.staging = staging
	u.mu.Unlock()
	return staging, 1, 0, nil
}

func (u *unpackFS) PlaceUnpacked(staging, dir, name, conflict string, check func(string) error) (string, error) {
	u.mu.Lock()
	u.placed++
	err := u.placeErr
	u.mu.Unlock()
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, name)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(staging, filepath.Join(dest, "folder")); err != nil {
		return "", err
	}
	return dest, nil
}

func (u *unpackFS) placedCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.placed
}

func unpackUpload(t *testing.T, fs UploadFS, dir string) *Uploads {
	t.Helper()
	u := NewUploads(fs)
	id, err := u.BeginIn(dir, "folder.zip", 0, proto.MaxUploadBytes, false)
	if err != nil {
		t.Fatal(err)
	}
	u.Configure(id, true, dir, proto.UploadConflictKeep, true, nil, false)
	return u
}

func TestUploadUnpackCancelDoesNotPlaceAndCleansStaging(t *testing.T) {
	dir := t.TempDir()
	fs := &unpackFS{stageEntered: make(chan struct{}), releaseStage: make(chan struct{})}
	u := unpackUpload(t, fs, dir)
	id := ""
	for k := range u.open {
		id = k
	}
	done := make(chan error, 1)
	go func() { _, e := u.EndFile(id, time.Now()); done <- e }()
	<-fs.stageEntered
	u.Abort(id)
	close(fs.releaseStage)
	if err := awaitUpload(t, done); !errors.Is(err, UploadRetired) {
		t.Fatalf("end after abort = %v, want retired", err)
	}
	if fs.placedCount() != 0 {
		t.Fatalf("placed %d times after retirement", fs.placedCount())
	}
	if _, err := os.Stat(fs.staging); !os.IsNotExist(err) {
		t.Fatalf("staging directory left: %v", err)
	}
}

func TestUploadUnpackSuccessPlacesAndCleans(t *testing.T) {
	dir := t.TempDir()
	fs := &unpackFS{}
	u := unpackUpload(t, fs, dir)
	id := ""
	for k := range u.open {
		id = k
	}
	out, err := u.EndFile(id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if fs.placedCount() != 1 {
		t.Fatalf("placed %d times, want 1", fs.placedCount())
	}
	if _, err := os.Stat(out.Path); err != nil {
		t.Fatalf("placed result missing: %v", err)
	}
	if _, err := os.Stat(fs.staging); !os.IsNotExist(err) {
		t.Fatalf("staging directory left: %v", err)
	}
}

func TestUploadUnpackPlaceErrorCleansStaging(t *testing.T) {
	dir := t.TempDir()
	fs := &unpackFS{placeErr: errors.New("place failed")}
	u := unpackUpload(t, fs, dir)
	id := ""
	for k := range u.open {
		id = k
	}
	if _, err := u.EndFile(id, time.Now()); err == nil || err.Error() != "place failed" {
		t.Fatalf("place error not preserved: %v", err)
	}
	if _, err := os.Stat(fs.staging); !os.IsNotExist(err) {
		t.Fatalf("staging directory left after failure: %v", err)
	}
}
