package migrate

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func testMigrationMux(service *Service) *http.ServeMux {
	mux := http.NewServeMux()
	Routes(func(pattern string, handler http.HandlerFunc) { mux.Handle(pattern, handler) }, service)
	return mux
}

func migrationJSONRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestMigrationRoutesFullRoleAndUnknownFields(t *testing.T) {
	svc, _, _ := newTestService()
	mux := testMigrationMux(svc)
	preview := migrationRequest()
	preview.Preview = true
	req := migrationJSONRequest(t, http.MethodPost, assistantwire.RouteAssistantMigrationBatches, preview)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", res.Code, res.Body.String())
	}
	if res.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("cache control = %q", res.Header().Get("Cache-Control"))
	}

	unknown := map[string]any{"target_machine_id": "target", "preview": true, "owner_id": "other"}
	req = migrationJSONRequest(t, http.MethodPost, assistantwire.RouteAssistantMigrationBatches, unknown)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", res.Code)
	}

	req = migrationJSONRequest(t, http.MethodPost, assistantwire.RouteAssistantMigrationBatches, preview)
	req.Header.Set(assistantwire.RoleHeader, "answer-only")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("answer-only status = %d, want 403", res.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/migration-batches/missing", nil)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("missing batch status = %d, want 404", res.Code)
	}
}

func TestMigrationRoutesUnavailableService(t *testing.T) {
	mux := testMigrationMux(nil)
	req := httptest.NewRequest(http.MethodGet, assistantwire.RouteAssistantMigrationBatches, nil)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service status = %d, want 503", res.Code)
	}
}
