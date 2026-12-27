package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newUploadTestClient(t *testing.T, h http.Handler) (*webClient, *httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "t.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "at", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c := newWebClient(store)
	c.apiBase = srv.URL
	c.userBase = srv.URL
	c.refreshURL = srv.URL + "/token/refresh"
	return c, srv, dir
}

func TestUploadFileRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("secret-host-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	var creates atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		_, _ = io.WriteString(w, `{"file_id":"f1"}`)
	})
	c, _, _ := newUploadTestClient(t, mux)
	if _, err := c.uploadFile(context.Background(), "d", "p", link, "link.txt"); err == nil {
		t.Fatal("uploadFile followed a symlink")
	}
	if creates.Load() != 0 {
		t.Fatalf("server received %d create requests for a symlink", creates.Load())
	}

	// A directory is not a regular file either.
	dir := filepath.Join(root, "adir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.uploadFile(context.Background(), "d", "p", dir, "adir"); err == nil {
		t.Fatal("uploadFile accepted a directory")
	}
}

func TestNativeUploadDirectorySymlinkIsRecordedAndNotUploaded(t *testing.T) {
	root := t.TempDir()
	local := filepath.Join(root, "tree")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "ok.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-secret.txt")
	if err := os.WriteFile(outside, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(local, "evil-link.txt")); err != nil {
		t.Fatal(err)
	}

	var puts atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"resource_drive_id":"driveR"}`)
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"items":[{"file_id":"rid","name":"remote","type":"folder"}]}`)
	})
	mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"file_id":"f1","upload_id":"u1","part_info_list":[{"part_number":1,"upload_url":"http://`+r.Host+`/put/1"}]}`)
	})
	mux.HandleFunc("/put/", func(w http.ResponseWriter, r *http.Request) {
		puts.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/v2/file/complete", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"file_id":"f1"}`)
	})

	a, _ := newNativeTestClient(t, mux)
	out, err := a.nativeUpload(context.Background(), toolArgs{LocalPath: local, RemoteDir: "/remote"})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["ok"] != false {
		t.Fatalf("upload reported ok despite a symlink failure: %+v", m)
	}
	failed, _ := m["failed"].([]string)
	if len(failed) == 0 || !strings.Contains(strings.Join(failed, "\n"), "evil-link.txt") {
		t.Fatalf("symlink was not recorded in failed: %v", failed)
	}
	if puts.Load() != 1 {
		t.Fatalf("PUT count=%d want exactly 1 (only the regular file)", puts.Load())
	}
}
