package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The earlier login flow persisted the pds_login_result camelCase shape. It
// must still load through the current web-token reader without migration.
func TestLegacyOfficialTokenFormatLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "official-token.json")
	legacy := `{
		"accessToken":"legacy-at",
		"refreshToken":"legacy-rt",
		"userId":"u1",
		"nickName":"legacy",
		"defaultDriveId":"d1",
		"expiresIn":3600,
		"tokenType":"Bearer",
		"obtained_at":"2026-01-01T00:00:00Z"
	}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := (&tokenStore{path: path}).loadWeb()
	if err != nil {
		t.Fatalf("legacy token failed to load: %v", err)
	}
	if rec.AccessToken != "legacy-at" || rec.RefreshToken != "legacy-rt" || rec.DefaultDrive != "d1" {
		t.Fatalf("legacy mapping wrong: %+v", rec)
	}
	if !rec.valid() {
		t.Fatal("legacy token with future expiry must be valid")
	}
}

func TestEnvelopeAndArgsAcceptEmptyAndNull(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, []byte(""), []byte("null")} {
		in, err := decodeEnvelope(raw)
		if err != nil {
			t.Fatalf("envelope %q rejected: %v", raw, err)
		}
		if in.Name != "" {
			t.Fatalf("envelope %q decoded name=%q", raw, in.Name)
		}
		args, err := parseArgs(raw)
		if err != nil {
			t.Fatalf("args %q rejected: %v", raw, err)
		}
		_ = args
	}
}

func TestValidateRemotePathRejectsControlAndBiDi(t *testing.T) {
	for _, p := range []string{"/a/b", "/normal-path_1"} {
		if err := validateRemotePath(p); err != nil {
			t.Fatalf("valid path %q rejected: %v", p, err)
		}
	}
	for _, p := range []string{"/a\n/b", "/a\u202e/b", "/a\u061c/b", "/a\x00b"} {
		if err := validateRemotePath(p); err == nil {
			t.Fatalf("invalid path %q accepted", p)
		}
	}
}

func TestWebClientRejectsNullReadBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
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
	if _, _, err := c.do(context.Background(), srv.URL+"/v2/user/get", map[string]any{}); err == nil {
		t.Fatal("web read accepted a null body")
	} else {
		var ae *apiError
		if !errors.As(err, &ae) {
			t.Fatalf("null body error type=%T want *apiError", err)
		}
	}
}
