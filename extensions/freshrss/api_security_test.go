package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRedirectIsRefusedAndNotFollowed(t *testing.T) {
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
	}))
	t.Cleanup(target.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	c := newClient(source.URL, "reader", "pass")
	_, err := c.actionToken(context.Background())
	if !errors.Is(err, errRedirect) {
		t.Fatalf("redirect error = %v, want errRedirect", err)
	}
	if targetCalls.Load() != 0 {
		t.Fatalf("redirect target was called %d times", targetCalls.Load())
	}
}

func TestWriteRejectsJSONErrorBodyOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
		case "/reader/api/0/token":
			_, _ = w.Write([]byte("abcdef0123456789abcdef0123456789\n"))
		case "/reader/api/0/edit-tag":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"error":"denied by upstream"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, "reader", "pass")
	err := c.markRead(context.Background(), itemID)
	if err == nil {
		t.Fatal("a JSON error body on the write endpoint was treated as success")
	}
}

func TestWriteAcceptsOKBody(t *testing.T) {
	f := newFakeFreshRSS(t)
	if err := f.app().client.markRead(context.Background(), itemID); err != nil {
		t.Fatalf("OK write rejected: %v", err)
	}
}

func TestReadFailsClosedOnEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "reader", "pass")
	if _, err := c.articles(context.Background(), "unread", ""); err == nil {
		t.Fatal("empty 200 read body accepted")
	}
}

func TestResponseBodyIsBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=reader/0123456789abcdef0123456789abcdef\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(make([]byte, maxResponseBody+1))
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "reader", "pass")
	_, err := c.actionToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized body error = %v", err)
	}
}

func TestInstanceURLRejectsControlAndWhitespacePath(t *testing.T) {
	for _, raw := range []string{
		"https://good.example.com/a b",
		"https://good.example.com/%0d%0a",
		"https://good.example.com/a\tb",
	} {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("accepted URL with control/whitespace path: %q", raw)
		}
	}
}
