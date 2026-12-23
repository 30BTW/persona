package extmgr

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestHealthCompatRealPluginRoundTrip is the X3 chain gate: Manager resolution and HTTP dispatch, the real official
// Health stdio process, its production record store and real PostgreSQL. It does not substitute an in-memory domain
// service. storagePostgres skips it unless PERSONA_TEST_DATABASE_URL points at a disposable cluster.
func TestHealthCompatRealPluginRoundTrip(t *testing.T) {
	h := newRecordConsumerHarness(t, "health", "../../../extensions/health")
	// The minimal harness starts the real process but does not install the production HTTP reverse proxy.
	h.manager.extensions.runtimeAt("health").setProxy("health")
	// Initialize the direct stdio process first, as normal Manager startup would, so contribution/settings epochs are
	// settled before the dispatch generation check.
	if _, err := h.render("home", ""); err != nil {
		t.Fatalf("initialize Health plugin: %v", err)
	}
	provider, epoch := h.manager.extensions.reg.SnapshotExactWithSettingsEpoch("health")
	if provider == nil {
		t.Fatal("Health provider is not registered")
	}
	// The harness starts the real binary outside the package directory and has no market verifier. Pin that exact
	// running installation directly; production resolution/verification is covered by BuiltinInstallation's own tests.
	slot := Installation{host: h.manager, provider: provider, epoch: epoch}
	if rt := h.manager.extensions.runtimeAt("health"); rt != nil {
		// The minimal record-consumer harness starts the process by hand; production sets these fences itself.
		rt.recallNotBefore = provider.Record.InstalledAt
		rt.recordUpdatedAt = provider.Record.UpdatedAt
	}

	call := func(method, suffix, query, body string, headers ...map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		req := httptest.NewRequest(method, "http://health-manager.invalid/api/v1"+suffix, bytes.NewBufferString(body)).WithContext(ctx)
		req.URL.RawQuery = query
		req.Header.Set("Content-Type", "application/json")
		if len(headers) > 0 {
			for key, value := range headers[0] {
				req.Header.Set(key, value)
			}
		}
		answer := httptest.NewRecorder()
		if err := h.manager.forwardHealthCompatSlot(answer, req, suffix, slot); err != nil {
			t.Fatalf("%s %s: %v", method, suffix, err)
		}
		return answer
	}

	answer := call(http.MethodGet, "/assistant/health/items", "", "")
	if answer.Code != http.StatusOK {
		t.Fatalf("GET items: %d %s", answer.Code, answer.Body.String())
	}

	const id = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	at := time.Now().UTC().Format(time.RFC3339)
	payload := `{"id":"` + id + `","kind":"water","amount":250,"at":"` + at + `","note":"x3 e2e"}`
	answer = call(http.MethodPost, "/assistant/health/intake", "", payload)
	if answer.Code != http.StatusOK {
		t.Fatalf("POST intake: %d %s", answer.Code, answer.Body.String())
	}
	answer = call(http.MethodPost, "/assistant/health/intake", "", payload)
	if answer.Code != http.StatusOK {
		t.Fatalf("idempotent POST intake: %d %s", answer.Code, answer.Body.String())
	}
	answer = call(http.MethodGet, "/assistant/health/intake/changes", "after=0&limit=100", "")
	if answer.Code != http.StatusOK || !bytes.Contains(answer.Body.Bytes(), []byte(id)) {
		t.Fatalf("intake changes: %d %s", answer.Code, answer.Body.String())
	}
	answer = call(http.MethodGet, "/assistant/health/archive/settings", "", "")
	if answer.Code != http.StatusOK {
		t.Fatalf("GET archive settings: %d %s", answer.Code, answer.Body.String())
	}

	const workoutID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	report := `{"id":"` + workoutID + `","title":"Long report","activity":"Cycling","source":"watch",` +
		`"enabled_at":"2026-12-23T06:59:00Z","start":"2026-12-23T07:00:00Z","end":"2026-12-23T08:00:00Z",` +
		`"duration":3600,"heart_rate":[{"minute":0,"bpm":120}],"future_padding":"` + strings.Repeat("x", 200<<10) + `"}`
	headers := map[string]string{"X-Health-Workout-Task": "workout-" + workoutID}
	answer = call(http.MethodPost, "/assistant/health/workouts", "", report, headers)
	if answer.Code != http.StatusOK || answer.Body.String() != "{\"accepted\":true}" {
		t.Fatalf("POST large workout: %d %s", answer.Code, answer.Body.String())
	}
	if parts := h.recordCount("devices_workout_parts"); parts < 3 {
		t.Fatalf("large raw report persisted %d chunks, want at least 3", parts)
	}
	answer = call(http.MethodPost, "/assistant/health/workouts", "", report, headers)
	if answer.Code != http.StatusOK || answer.Body.String() != "{\"accepted\":true}" {
		t.Fatalf("replayed large workout: %d %s", answer.Code, answer.Body.String())
	}
}
