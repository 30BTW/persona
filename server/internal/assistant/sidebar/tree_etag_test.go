package sidebar_test

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
)

func TestDirectionTreeETagSeparatesInstanceGenerationDigestAndLayout(t *testing.T) {
	d1 := sha256.Sum256([]byte("tree-v1"))
	d2 := sha256.Sum256([]byte("tree-v2"))

	base := sidebar.DirectionTreeETag("inst-a", 1, d1, false)
	if base != sidebar.DirectionTreeETag("inst-a", 1, d1, false) {
		t.Fatal("DirectionTreeETag must be deterministic")
	}
	if base == sidebar.DirectionTreeETag("inst-b", 1, d1, false) {
		t.Fatal("process instance change must invalidate ETag")
	}
	if base == sidebar.DirectionTreeETag("inst-a", 2, d1, false) {
		t.Fatal("generation change must invalidate ETag")
	}
	if base == sidebar.DirectionTreeETag("inst-a", 1, d2, false) {
		t.Fatal("digest change must invalidate ETag")
	}
	if base == sidebar.DirectionTreeETag("inst-a", 1, d1, true) {
		t.Fatal("conversation_homes layout change must invalidate ETag")
	}
}

func TestWriteDirectionTreeConditional304AndPartialBypass(t *testing.T) {
	body := []byte(`{"directions":[]}` + "\n")
	tag := sidebar.DirectionTreeETag("inst-a", 3, sha256.Sum256(body), false)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil)
	sidebar.WriteDirectionTree(w, req, body, tag)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != tag || w.Body.String() != string(body) {
		t.Fatalf("200 response: code=%d etag=%q body=%q", w.Code, w.Header().Get("ETag"), w.Body.String())
	}

	// Matching If-None-Match short-circuits with 304 and writes no body.
	w304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil)
	req304.Header.Set("If-None-Match", tag)
	sidebar.WriteDirectionTree(w304, req304, body, tag)
	if w304.Code != http.StatusNotModified || w304.Body.Len() != 0 || w304.Header().Get("ETag") != tag {
		t.Fatalf("304 response: code=%d etag=%q body=%q", w304.Code, w304.Header().Get("ETag"), w304.Body.String())
	}

	// Empty tag (partial/degraded build) emits no ETag and never returns 304, even for If-None-Match: *.
	wPartial := httptest.NewRecorder()
	reqPartial := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/tree", nil)
	reqPartial.Header.Set("If-None-Match", "*")
	sidebar.WriteDirectionTree(wPartial, reqPartial, body, "")
	if wPartial.Code != http.StatusOK || wPartial.Header().Get("ETag") != "" || wPartial.Body.String() != string(body) {
		t.Fatalf("partial response: code=%d etag=%q body=%q", wPartial.Code, wPartial.Header().Get("ETag"), wPartial.Body.String())
	}
}
