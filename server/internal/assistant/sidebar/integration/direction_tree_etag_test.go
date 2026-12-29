package integration_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func directionTreeRawGET(t *testing.T, svc *assistant.Service, path, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	return w
}

func directionTreePostTodo(t *testing.T, svc *assistant.Service, title, dirID string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"title": title, "direction_id": dirID})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/todos", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/todos: %d %s", w.Code, w.Body.String())
	}
}

func TestDirectionTreeETag304AndGenerationInvalidation(t *testing.T) {
	store := &platformtest.MemStore{}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a"},
	}); err != nil {
		t.Fatal(err)
	}
	h := &hub{rows: []proto.Session{
		{SessionID: "main", Assistant: true, Title: "Main"},
		{SessionID: "dir-a", Assistant: true, Title: "Direction A"},
	}}
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
	directionTreePostTodo(t, svc, "Initial task", "dir-a")

	// 1. First read emits a deterministic weak ETag and private, no-cache header.
	w1 := directionTreeRawGET(t, svc, directionTreePath, "")
	if w1.Code != http.StatusOK {
		t.Fatalf("first legacy GET: %d %s", w1.Code, w1.Body.String())
	}
	legacyTag := w1.Header().Get("ETag")
	if !strings.HasPrefix(legacyTag, `W/"`) {
		t.Fatalf("legacy ETag = %q, want weak ETag", legacyTag)
	}
	if got := w1.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", got)
	}

	// 2. Conditional GET with matching ETag returns 304 Not Modified without a body.
	w2 := directionTreeRawGET(t, svc, directionTreePath, legacyTag)
	if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
		t.Fatalf("304 legacy hit: %d len=%d", w2.Code, w2.Body.Len())
	}
	if w2.Header().Get("ETag") != legacyTag {
		t.Fatalf("304 ETag = %q, want %q", w2.Header().Get("ETag"), legacyTag)
	}

	// 3. conversation_homes=1 has a distinct ETag and never matches the legacy ETag.
	w3 := directionTreeRawGET(t, svc, conversationTreePath, legacyTag)
	if w3.Code != http.StatusOK {
		t.Fatalf("conversation_homes with legacy ETag: %d %s", w3.Code, w3.Body.String())
	}
	convTag := w3.Header().Get("ETag")
	if convTag == "" || convTag == legacyTag {
		t.Fatalf("conversation_homes ETag = %q must differ from legacy ETag %q", convTag, legacyTag)
	}
	w4 := directionTreeRawGET(t, svc, conversationTreePath, convTag)
	if w4.Code != http.StatusNotModified || w4.Body.Len() != 0 {
		t.Fatalf("304 conversation_homes hit: %d len=%d", w4.Code, w4.Body.Len())
	}

	// 4. Mutating a todo advances the direction tree generation and invalidates the old ETag.
	directionTreePostTodo(t, svc, "Second task", "dir-a")

	w5 := directionTreeRawGET(t, svc, directionTreePath, legacyTag)
	if w5.Code != http.StatusOK {
		t.Fatalf("post-mutation GET with stale ETag: %d, want 200", w5.Code)
	}
	newTag := w5.Header().Get("ETag")
	if newTag == "" || newTag == legacyTag {
		t.Fatalf("post-mutation ETag = %q, want new ETag distinct from %q", newTag, legacyTag)
	}
	w6 := directionTreeRawGET(t, svc, directionTreePath, newTag)
	if w6.Code != http.StatusNotModified || w6.Body.Len() != 0 {
		t.Fatalf("304 after mutation: %d len=%d", w6.Code, w6.Body.Len())
	}
}
