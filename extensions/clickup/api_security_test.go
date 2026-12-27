package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTokenTrimmingCompatibility(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testToken {
			t.Errorf("trimmed Authorization = %q", r.Header.Get("Authorization"))
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, " \t\r\n"+testToken+"\n\t ")
	if err := c.do(t.Context(), http.MethodGet, "/user", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("trimmed valid token made %d requests", calls.Load())
	}
}

func TestCredentialRedirectIsRefused(t *testing.T) {
	var redirectedCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedCalls.Add(1)
	}))
	t.Cleanup(target.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)
	err := newClient(source.URL, testToken).do(t.Context(), http.MethodGet, "/user", nil, nil, nil)
	if !errors.Is(err, errRedirect) || redirectedCalls.Load() != 0 {
		t.Fatalf("redirect: err=%v target calls=%d", err, redirectedCalls.Load())
	}
}

func TestStrictJSONNestedDuplicatesAndForwardCompatibility(t *testing.T) {
	a := newFakeClickUp(t).app()
	for _, raw := range []string{
		`{"future":{"key":1,"Key":2}}`,
		`{"future":[{"key":1,"key":2}]}`,
		`{"future":{"ſame":1,"same":2}}`,
	} {
		if _, err := a.connector(t.Context(), "status", []byte(raw)); err == nil {
			t.Errorf("accepted nested duplicate keys: %s", raw)
		}
	}
	if _, err := a.connector(t.Context(), "status", []byte(`{"future":{"nested":[1,2]},"request_id":"CaseSensitive"}`)); err != nil {
		t.Fatalf("rejected additive unknown fields: %v", err)
	}
	for _, pair := range [][2]string{{"s", "ſ"}, {"S", "ſ"}, {"k", "K"}, {"K", "K"}} {
		if foldJSONKey(pair[0]) != foldJSONKey(pair[1]) {
			t.Errorf("SimpleFold orbit differs for %q and %q", pair[0], pair[1])
		}
	}
}

func TestBoundedResponseAndTaskLinkProtocols(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, maxResponseBody+1))
	}))
	t.Cleanup(srv.Close)
	if err := newClient(srv.URL, testToken).do(t.Context(), http.MethodGet, "/user", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized response returned %v", err)
	}
	for _, raw := range []string{
		"http://app.clickup.com/t/task-1",
		"https://app.clickup.com@evil.example/t/task-1",
		"https://app.clickup.com.evil.example/t/task-1",
		"javascript:alert(1)",
	} {
		if got := safeTaskLink(raw); got != "" {
			t.Errorf("unsafe task link %q became %q", raw, got)
		}
	}
	if got := safeTaskLink("https://app.clickup.com/t/task-1"); got == "" {
		t.Fatal("valid ClickUp HTTPS link was rejected")
	}
}
