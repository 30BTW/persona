package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests pin the security boundaries found during the deep audit. They
// are written against the unmodified main branch first and must fail there.

func TestRedErrorBodyIsScrubbedFromResultAndAudit(t *testing.T) {
	const secretToken = "abcdef0123456789ABCDEF"
	const secretPass = "supersecretpass"
	const secretBearer = "zzzzzzzzzzzzzzzz"
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"Forbidden","message":"token=` + secretToken +
			` https://user:` + secretPass + `@host.example/x Authorization: Bearer ` + secretBearer + `"}`))
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	text, err := a.callTool(context.Background(), "personaalipan_ls",
		[]byte(`{"path":"/"}`), false)
	if err != nil {
		t.Fatalf("read tool returns a structured failure, not a Go error: %v", err)
	}
	for _, leak := range []string{secretToken, secretPass, secretBearer, "user:" + secretPass} {
		if strings.Contains(text, leak) {
			t.Fatalf("model-visible result leaked %q: %s", leak, text)
		}
	}

	recs := a.audit.tail(1)
	if len(recs) != 1 {
		t.Fatalf("audit records=%d want 1", len(recs))
	}
	for _, leak := range []string{secretToken, secretPass, secretBearer} {
		if strings.Contains(recs[0].Error, leak) {
			t.Fatalf("audit error leaked %q: %q", leak, recs[0].Error)
		}
	}
	raw, rerr := os.ReadFile(filepath.Join(a.dataDir, "audit", "persona-alipan.jsonl"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, leak := range []string{secretToken, secretPass, secretBearer} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("audit file leaked %q", leak)
		}
	}
}

func TestDoErrorWithResponseClosesBody(t *testing.T) {
	// CheckRedirect failing is the one Do error that returns a non-nil response
	// (the redirect response). The caller must close that body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.invalid/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "t.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "at", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c := newWebClient(store)
	c.apiBase = srv.URL
	c.http.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return errors.New("redirect blocked")
	}
	opened, closed := trackBodies(c.http)
	if _, err := c.postJSON(context.Background(), srv.URL+"/x", "at",
		map[string]any{"a": 1}, nil); err == nil {
		t.Fatal("expected redirect error")
	}
	if opened.Load() != 1 || closed.Load() < 1 {
		t.Fatalf("bodies opened=%d closed=%d; want at least one close (no leak)", opened.Load(), closed.Load())
	}
}

func TestOpenGetJSONRejectsEmptyNullAndNoContent(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "t.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "at", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/null":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("null"))
		case "/empty":
			w.Header().Set("Content-Type", "application/json")
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"WaitLogin"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c.base = srv.URL
	for _, p := range []string{"/null", "/empty", "/nocontent"} {
		if _, err := c.getJSON(context.Background(), p); err == nil {
			t.Fatalf("read endpoint %s accepted an empty/null/204 body", p)
		}
	}
	if raw, err := c.getJSON(context.Background(), "/ok"); err != nil || !strings.Contains(string(raw), "WaitLogin") {
		t.Fatalf("valid read body rejected: raw=%s err=%v", raw, err)
	}
}

func TestTokenStoreRejectsSymlinkAndOversizedFiles(t *testing.T) {
	root := t.TempDir()

	// A symlinked data directory must not be followed on write.
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "linkdir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	linkStore := &tokenStore{path: filepath.Join(linkDir, "official-token.json")}
	if err := linkStore.saveWeb(&webTokenRecord{
		AccessToken: "at", ExpireAt: time.Now().Add(time.Hour),
	}); err == nil {
		t.Fatal("save followed a symlinked data directory")
	}

	// A symlinked token file must not be read.
	dir := t.TempDir()
	target := filepath.Join(root, "target.json")
	if err := os.WriteFile(target, []byte(`{"access_token":"from-target"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "official-token.json")
	if err := os.Symlink(target, linkFile); err != nil {
		t.Fatal(err)
	}
	ls := &tokenStore{path: linkFile}
	if _, err := ls.loadWeb(); err == nil {
		t.Fatal("load followed a symlinked token file")
	}

	// An oversized valid JSON token file must be rejected with a bounded read.
	big := `{"access_token":"at","padding":"` + strings.Repeat("a", 2<<20) + `"}`
	bigPath := filepath.Join(dir, "big.json")
	if err := os.WriteFile(bigPath, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&tokenStore{path: bigPath}).loadWeb(); err == nil {
		t.Fatal("accepted oversized token file")
	}
}

func TestParseArgsRejectsDuplicateFoldAndMisspelledKeys(t *testing.T) {
	cases := []string{
		`{"path":"/a","path":"/b"}`,
		`{"path":"/a","Path":"/b"}`,
		`{"PATH":"/a"}`,
		"{\"path\":\"/a\xff\"}",
	}
	for _, raw := range cases {
		if _, err := parseArgs([]byte(raw)); err == nil {
			t.Fatalf("strict args accepted %s", raw)
		}
	}
	// Additive unknown fields from a newer hub stay allowed.
	if _, err := parseArgs([]byte(`{"path":"/a","future_field":1}`)); err != nil {
		t.Fatalf("additive field rejected: %v", err)
	}
}

func TestWriteToolRejectsEmptyAndNullArgs(t *testing.T) {
	a := newTestApp(t)
	for _, raw := range [][]byte{nil, []byte("null"), []byte(`{}`)} {
		_, err := a.callTool(context.Background(), "personaalipan_mkdir", raw, false)
		if err == nil {
			t.Fatalf("write tool accepted args %q", string(raw))
		}
	}
}

func TestActionsDoRejectsControlAndBiDiRequestID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"Forbidden","message":"denied"}`))
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	badIDs := []string{"bad\nid", "bad\u202eid", "a b"}
	for _, id := range badIDs {
		quoted, _ := json.Marshal(id)
		env := `{"request_id":` + string(quoted) +
			`,"name":"personaalipan_mkdir","args":{"path":"/x"}}`
		if _, err := a.handleConnector(context.Background(), "actions.do", []byte(env)); err == nil {
			t.Fatalf("actions.do accepted invalid request_id %q", id)
		}
	}
}

func TestListDirEmptyPageWithNewMarkerContinues(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "t.json")}
	if err := store.saveWeb(&webTokenRecord{
		AccessToken: "at", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	var calls int
	mux := http.NewServeMux()
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch calls {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"file_id": "1"}}, "next_marker": "m2"})
		case 2:
			// Empty page but a fresh cursor: must keep going, not report EOF.
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "next_marker": "m3"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"file_id": "2"}}})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newWebClient(store)
	c.apiBase = srv.URL
	c.userBase = srv.URL
	c.refreshURL = srv.URL + "/token/refresh"

	files, marker, truncated, err := c.listDir(context.Background(), "d", "root", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("files=%d want 2 across an empty middle page", len(files))
	}
	if marker != "" {
		t.Fatalf("marker=%q want empty at true EOF", marker)
	}
	if truncated {
		t.Fatal("truncated must be false at true EOF")
	}
	if calls != 3 {
		t.Fatalf("list calls=%d want 3", calls)
	}
}
