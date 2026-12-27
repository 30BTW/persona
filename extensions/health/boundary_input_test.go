package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func compatPostRaw(t *testing.T, handler http.Handler, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestBoundaryRejectsDuplicateToolArgs ensures a duplicated argument key
// cannot let a null or alternate value silently win after map folding.
func TestBoundaryRejectsDuplicateToolArgs(t *testing.T) {
	env := newCompatTestEnv(t)
	// Enable the water item so the log action reaches argument parsing/writes.
	put := `{"items":["water"],"revision":0}`
	req := httptest.NewRequest(http.MethodPut, compatItemsPath, strings.NewReader(put))
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	env.svc.compatHTTP().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable water status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := `{"action":"log","locale":"en","args":{"kind":"water","amount":null,"amount":100}}`
	rec = compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatToolsIntakePath, body, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate args status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestBoundaryRejectsDuplicateOuterKeys keeps the outer action/identity
// envelope unambiguous across its two decodes.
func TestBoundaryRejectsDuplicateOuterKeys(t *testing.T) {
	env := newCompatTestEnv(t)
	body := `{"action":"list","action":"list","args":{"days":7}}`
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatToolsIntakePath, body, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate outer keys status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestBoundaryRejectsInvalidUTF8Tell verifies raw bytes are validated before
// encoding/json replaces invalid sequences with U+FFFD.
func TestBoundaryRejectsInvalidUTF8Tell(t *testing.T) {
	env := newCompatTestEnv(t)
	body := []byte("{\"client_id\":\"valid-client-1\",\"text\":\"bad\xffbytes\"}")
	rec := compatPostRaw(t, env.svc.compatHTTP(), compatTellPath, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 tell status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestBoundaryRejectsBidiInNote rejects bidirectional formatting marks in
// free-text intake notes.
func TestBoundaryRejectsBidiInNote(t *testing.T) {
	env := newCompatTestEnv(t)
	body := "{\"id\":\"00000000-0000-4000-8000-000000000001\",\"kind\":\"water\",\"amount\":100,\"note\":\"safe\u202ehidden\"}"
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatIntakePath, body, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("BiDi note status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestBoundaryRejectsCaseVariantKnownKey pins exact JSON spelling for the
// strict items endpoint (encoding/json otherwise matches keys case-insensitively).
func TestBoundaryRejectsCaseVariantKnownKey(t *testing.T) {
	env := newCompatTestEnv(t)
	body := `{"Items":[],"Revision":1}`
	req := httptest.NewRequest(http.MethodPut, compatItemsPath, strings.NewReader(body))
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	env.svc.compatHTTP().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("case-variant keys status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// TestBoundaryRejectsDeepNesting enforces an application recursion bound.
func TestBoundaryRejectsDeepNesting(t *testing.T) {
	env := newCompatTestEnv(t)
	var b strings.Builder
	b.WriteString(`{"client_id":"valid-client-1","text":"hi","extra":`)
	for i := 0; i < 200; i++ {
		b.WriteString(`{"a":`)
	}
	b.WriteString(`1`)
	for i := 0; i < 200; i++ {
		b.WriteString(`}`)
	}
	b.WriteString(`}`)
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatTellPath, b.String(), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("deep JSON status = %d, want 400", rec.Code)
	}
}
