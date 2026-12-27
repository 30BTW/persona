package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadRejectsEmpty200WriteAcceptsEmptyAndNoContent(t *testing.T) {
	var favoriteStatus int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/albums":
			// Empty 200 body is invalid for a read endpoint.
			w.WriteHeader(http.StatusOK)
		case "/api/assets/" + assetID:
			if r.Method == http.MethodPut {
				w.WriteHeader(favoriteStatus)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"` + assetID + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL, testToken)
	if _, err := c.albums(context.Background()); err == nil {
		t.Fatal("read endpoint accepted an empty 200 body")
	}

	for _, code := range []int{http.StatusNoContent, http.StatusOK, http.StatusCreated} {
		favoriteStatus = code
		if err := c.favorite(context.Background(), assetID, true); err != nil {
			t.Fatalf("favorite write accepted HTTP %d: %v", code, err)
		}
	}
}

func TestRedirectIsNotFollowedAndTargetIsNotCalled(t *testing.T) {
	targetHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/target", http.StatusFound)
	}))
	defer redirector.Close()

	c := newClient(redirector.URL, testToken)
	err := c.do(context.Background(), http.MethodGet, "/redir", nil, nil)
	if err == nil {
		t.Fatal("redirect response was followed or accepted")
	}
	if !strings.Contains(err.Error(), "302") {
		t.Fatalf("err = %v, want HTTP 302", err)
	}
	if targetHits != 0 {
		t.Fatal("redirect target received the request")
	}
}

func TestTransportHasHandshakeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport", c.http.Transport)
	}
	if tr.TLSHandshakeTimeout <= 0 {
		t.Fatal("TLSHandshakeTimeout must be positive")
	}
}

func TestInstanceURLValidation(t *testing.T) {
	valid := []string{
		"https://immich.example.com",
		"http://127.0.0.1:2283/",
		"https://[::1]:2283",
		"https://immich.example.com/photos",
	}
	for _, raw := range valid {
		if _, err := instanceURL(raw); err != nil {
			t.Errorf("valid URL %q rejected: %v", raw, err)
		}
	}
	invalid := []string{
		"http://immich.example.com",
		"https://me@example.com",
		"not-a-url",
		"https://immich.example.com/a/../b",
		"https://immich.example.com/a%2Fb",
		"https://immich.example.com/a\\b",
		"https://immich.example.com/x y",
		"https://immich.example.com\x00x",
		"https://169.254.169.254/latest",
		"http://0.0.0.0:2283",
		"https://immich.example.com:bad",
	}
	for _, raw := range invalid {
		if _, err := instanceURL(raw); err == nil {
			t.Errorf("invalid URL accepted: %q", raw)
		}
	}
}

func TestRedactSecretsHidesProxyUserInfoWithoutToLowerOffsetBug(t *testing.T) {
	// U+023A (Ⱥ) lowercases to a rune with a different byte length; the scanner
	// must operate on original byte offsets and never panic or leak the secret.
	leak := "Ⱥ Get \"https://immich.example/api/albums\": proxyconnect tcp: " +
		"http://alice:supersecret@proxy.example:8080/ Ⱥ"
	got := redactSecrets(leak, "tok-abc-123")
	if strings.Contains(got, "supersecret") {
		t.Fatalf("proxy password leaked: %q", got)
	}
	if strings.Contains(got, "alice") {
		t.Fatalf("proxy username leaked: %q", got)
	}
	if strings.Contains(got, "tok-abc-123") {
		t.Fatalf("API token leaked: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", got)
	}

	headerLeak := "x-api-key: tok-abc-123 rejected"
	if got := redactSecrets(headerLeak, "tok-abc-123"); strings.Contains(got, "tok-abc-123") {
		t.Fatalf("header token leaked: %q", got)
	}
}

func TestSanitizeTransportErrorKeepsTimeoutSemantics(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	err := sanitizeTransportError(ctx, context.DeadlineExceeded, "tok")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error not preserved: %v", err)
	}
}
