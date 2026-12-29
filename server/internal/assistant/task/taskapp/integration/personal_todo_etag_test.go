package integration_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
)

func personalTodosGET(t *testing.T, s *assistant.Service, role, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, versionedItems, nil)
	if role != "" {
		req.Header.Set(assistant.RoleHeader, role)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func TestPersonalTodosItemsETag304WriteInvalidationAndScopeIsolation(t *testing.T) {
	s, item := versionedTodo(t, "Buy milk")

	// 1. Owner read returns a weak revision ETag; matching If-None-Match returns 304 Not Modified.
	w1 := personalTodosGET(t, s, "full", "")
	if w1.Code != http.StatusOK {
		t.Fatalf("owner first GET: %d %s", w1.Code, w1.Body.String())
	}
	ownerTag := w1.Header().Get("ETag")
	if !strings.HasPrefix(ownerTag, `W/"`) {
		t.Fatalf("owner ETag = %q, want weak ETag", ownerTag)
	}
	w2 := personalTodosGET(t, s, "full", ownerTag)
	if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
		t.Fatalf("owner 304 hit: %d len=%d", w2.Code, w2.Body.Len())
	}

	// 2. Extension scope never matches an owner ETag and always runs live HideFromExtensions / fail-closed checks
	// (MemStore has no verdict store, so extension reads fail closed with 503 instead of returning 304).
	wExt := personalTodosGET(t, s, "extension", ownerTag)
	if wExt.Code != http.StatusServiceUnavailable {
		t.Fatalf("extension GET with owner ETag: %d %s, want 503 fail-closed", wExt.Code, wExt.Body.String())
	}

	// 3. Editing the to-do invalidates the previous owner ETag.
	versionCall(t, s, http.MethodPatch, versionedItems+"/"+item.ID, map[string]any{"title": "Buy oat milk"}, http.StatusOK, nil)
	w3 := personalTodosGET(t, s, "full", ownerTag)
	if w3.Code != http.StatusOK || !strings.Contains(w3.Body.String(), "Buy oat milk") {
		t.Fatalf("post-write GET with stale ETag: %d %s", w3.Code, w3.Body.String())
	}
	newTag := w3.Header().Get("ETag")
	if newTag == "" || newTag == ownerTag {
		t.Fatalf("post-write ETag = %q, want new ETag distinct from %q", newTag, ownerTag)
	}
	w4 := personalTodosGET(t, s, "full", newTag)
	if w4.Code != http.StatusNotModified || w4.Body.Len() != 0 {
		t.Fatalf("post-write 304 hit: %d len=%d", w4.Code, w4.Body.Len())
	}
}
