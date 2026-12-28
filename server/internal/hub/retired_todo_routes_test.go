package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestRetiredTodoRoutesAreNotRelayed proves the legacy /api/v1/todos entries removed with #34278 are absent from the
// hub relay table: the router answers 404 before any manager call. The current /api/v1/tasks twins stay registered.
func TestRetiredTodoRoutesAreNotRelayed(t *testing.T) {
	h, manager := handoffBusHub(t)
	mux := http.NewServeMux()
	h.assistantRoutesRelayed(mux)

	retired := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/todos/t1/condition"},
		{http.MethodPut, "/api/v1/todos/t1/condition"},
		{http.MethodPost, "/api/v1/todos/t1/condition/evaluate"},
		{http.MethodPost, "/api/v1/todos/t1/reconcile/confirm"},
		{http.MethodPost, "/api/v1/todos/t1/reconcile/dismiss"},
		{http.MethodPost, "/api/v1/todos/t1/evidence/refresh"},
		{http.MethodGet, "/api/v1/todos/t1/backend-workspace"},
		{http.MethodGet, "/api/v1/todos/t1/backend-workspace/operations/op1"},
		{http.MethodPost, "/api/v1/todos/t1/backend-workspace/prepare"},
		{http.MethodPost, "/api/v1/todos/t1/backend-workspace/start"},
		{http.MethodPost, "/api/v1/todos/t1/backend-workspace/cancel"},
		{http.MethodPost, "/api/v1/todos/t1/backend-workspace/cleanup"},
		{http.MethodPut, "/api/v1/todos/t1/visual"},
		{http.MethodDelete, "/api/v1/todos/t1/terminal-cleanup"},
		{http.MethodPost, "/api/v1/todos/t1/pipeline/receipt"},
		{http.MethodPost, "/api/v1/todos/retitle"},
		{http.MethodPost, "/api/v1/todos/t1/split"},
		{http.MethodPost, "/api/v1/todos/t1/merge"},
	}
	for _, tc := range retired {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		// ServeMux answers 405 when the path is still claimed by a different-method pattern: POST /todos/retitle
		// collides with GET /todos/{id}. Both 404 and 405 prove the retired method pattern is gone before any relay.
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: want router 404/405 after retirement, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if requests, _, _ := manager.took(); len(requests) != 0 {
		t.Fatalf("retired routes reached the manager: %+v", requests)
	}

	// The replacement entries remain in the relay table.
	for _, pattern := range []string{
		assistantwire.RouteTaskConditionRead,
		assistantwire.RouteTaskConditionWrite,
		assistantwire.RouteTaskConditionEvaluate,
		assistantwire.RouteTaskReconcileConfirm,
		assistantwire.RouteTaskReconcileDismiss,
		assistantwire.RouteTaskEvidenceRefresh,
		assistantwire.RouteTaskBackendWorkspace,
		assistantwire.RouteTaskBackendWorkspaceOperation,
		assistantwire.RouteTaskBackendWorkspacePrepare,
		assistantwire.RouteTaskBackendWorkspaceStart,
		assistantwire.RouteTaskBackendWorkspaceCancel,
		assistantwire.RouteTaskBackendWorkspaceCleanup,
		assistantwire.RouteTaskVisual,
		assistantwire.RouteTaskTerminalCleanup,
		assistantwire.RouteTaskRolePipelineReceipt,
	} {
		if !routePatternsContains(t, pattern) {
			t.Errorf("replacement route missing from relay table: %s", pattern)
		}
	}
}

func routePatternsContains(t *testing.T, pattern string) bool {
	t.Helper()
	for _, p := range routePatterns(t) {
		if p == pattern {
			return true
		}
	}
	return false
}
