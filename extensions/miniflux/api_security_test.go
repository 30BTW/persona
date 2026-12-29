package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReadFailsClosedOnEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := newClient(srv.URL, "tok")
	if _, err := c.entries(context.Background(), "unread", "", 0, 0); err == nil {
		t.Fatal("empty 200 read body accepted")
	}
}

func TestWriteAcceptsEmpty200AndNoContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/entries" && r.Method == http.MethodPut {
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/bookmark") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := newClient(srv.URL, "tok")
	if err := c.markRead(context.Background(), 42); err != nil {
		t.Fatalf("empty 200 write rejected: %v", err)
	}
	if err := c.toggleBookmark(context.Background(), 42); err != nil {
		t.Fatalf("204 write rejected: %v", err)
	}
}

func TestRedirectIsRefusedAndTargetNotCalled(t *testing.T) {
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	c := newClient(source.URL, "tok")
	if _, err := c.entries(context.Background(), "unread", "", 0, 0); err == nil {
		t.Fatal("redirect response accepted")
	}
	if targetCalls.Load() != 0 {
		t.Fatalf("redirect target called %d times", targetCalls.Load())
	}
}

func TestResponseBodyIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 4<<20+1))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "tok")
	_, err := c.entries(context.Background(), "unread", "", 0, 0)
	if err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized body error = %v", err)
	}
}

func TestTransportErrorDoesNotLeakProxyCredentials(t *testing.T) {
	secret := "miniflux-token-xyz987"
	proxyUser := "alice"
	proxyPass := "proxy-super-secret-pass"
	// U+023A (Ⱥ) lowercases to a longer byte sequence; a lowercased-offset
	// scanner would slice out of bounds or leak the userinfo after it.
	prefix := "Ⱥ prefix "
	proxyErr := fmt.Errorf(
		`%sproxyconnect tcp: HTTP://%s:%s@proxy.example:8080/api?token=%s failed`,
		prefix, proxyUser, proxyPass, secret,
	)
	c := newClient("https://miniflux.example.com", secret)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, proxyErr
	})
	_, err := c.entries(context.Background(), "unread", "", 0, 0)
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	for _, leaked := range []string{secret, proxyPass, proxyUser} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("transport error leaked %q: %v", leaked, msg)
		}
	}

	// The direct redactor must also be safe on an uppercase scheme and the
	// length-changing prefix without panicking.
	clean := redactSecrets(proxyErr.Error(), secret)
	for _, leaked := range []string{secret, proxyPass, proxyUser} {
		if strings.Contains(clean, leaked) {
			t.Fatalf("redactor leaked %q: %s", leaked, clean)
		}
	}
	if !strings.Contains(clean, "proxy.example") {
		t.Fatalf("host should remain for diagnostics: %s", clean)
	}

	// A URL without userinfo keeps its trailing punctuation exactly once and
	// multiple embedded URLs are all handled.
	plain := redactSecrets("see http://host.example/x) and HTTPS://u:p@other.example:9/y", "")
	if strings.Count(plain, ")") != 1 || !strings.Contains(plain, "http://host.example/x)") {
		t.Fatalf("punctuation duplicated or lost: %q", plain)
	}
	if strings.Contains(plain, "u:p") || strings.Contains(plain, "other.example") == false {
		t.Fatalf("second URL not redacted/preserved correctly: %q", plain)
	}
}
