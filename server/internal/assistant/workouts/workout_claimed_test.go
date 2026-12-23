package workouts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type claimedWorkoutFake struct {
	*fakeHost
	commitErr   error
	committed   int
	missingTask bool
	frozen      bool
	reports     [][]byte
}

func (h *claimedWorkoutFake) HealthClaimed(context.Context) bool         { return !h.frozen }
func (h *claimedWorkoutFake) HealthWorkoutsBlocked(context.Context) bool { return h.frozen }

func (h *claimedWorkoutFake) CommitClaimedWorkout(_ context.Context, report []byte, taskID string) error {
	h.committed++
	h.reports = append(h.reports, append([]byte(nil), report...))
	if h.sc.IndexLocked(taskID) < 0 {
		h.missingTask = true
		return errors.New("task was not durable before receipt")
	}
	if !strings.Contains(string(report), `"heart_rate"`) && !strings.Contains(string(report), `"heartRate"`) {
		return errors.New("raw heart-rate fields were dropped")
	}
	return h.commitErr
}

func uploadWorkoutRaw(t *testing.T, h *claimedWorkoutFake, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/workouts", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.Route(route)(w, r)
	return w
}

func claimedWorkoutRaw(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(sampleWorkout())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	fields["heart_rate"] = []map[string]any{{"minute": 0, "bpm": 120}}
	fields["future_field"] = map[string]any{"keep": true}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestClaimedWorkoutRetriesUncertainReceipt(t *testing.T) {
	_, base := newFake(t)
	h := &claimedWorkoutFake{fakeHost: base, commitErr: errors.New("plugin unavailable")}
	c := New(h)
	c.Routes()
	raw := claimedWorkoutRaw(t)
	w := uploadWorkoutRaw(t, h, raw)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("plugin failure must be retryable 503, got %d: %s", w.Code, w.Body.String())
	}
	if len(h.sc.Tasks) != 1 || h.committed != 1 || h.missingTask {
		t.Fatalf("task=%d commits=%d missingTask=%v", len(h.sc.Tasks), h.committed, h.missingTask)
	}
	if w.Body.String() == `{"accepted":true}` {
		t.Fatal("accepted before the plugin receipt")
	}

	h.commitErr = nil
	w = uploadWorkoutRaw(t, h, raw)
	if w.Code != http.StatusOK || w.Body.String() != `{"accepted":true}` {
		t.Fatalf("retry: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(h.sc.Tasks) != 1 || h.committed != 2 || h.missingTask {
		t.Fatalf("retry duplicated task or lost ordering: tasks=%d commits=%d missing=%v",
			len(h.sc.Tasks), h.committed, h.missingTask)
	}
}

func TestClaimedWorkoutInvalidPayloadIsPermanent(t *testing.T) {
	_, base := newFake(t)
	h := &claimedWorkoutFake{fakeHost: base}
	c := New(h)
	c.Routes()
	w := uploadWorkoutRaw(t, h, `{"id":"not-a-uuid"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid workout = %d, want 400", w.Code)
	}
	if h.committed != 0 || len(h.sc.Tasks) != 0 {
		t.Fatalf("invalid input reached task/receipt: commits=%d tasks=%d", h.committed, len(h.sc.Tasks))
	}
}

func TestClaimedWorkoutKeepsOnlyFirstRawJSONValue(t *testing.T) {
	_, base := newFake(t)
	h := &claimedWorkoutFake{fakeHost: base}
	c := New(h)
	c.Routes()
	raw := claimedWorkoutRaw(t)
	w := uploadWorkoutRaw(t, h, raw+` {"trailing":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("first-value report = %d %s", w.Code, w.Body.String())
	}
	if len(h.reports) != 1 || !json.Valid(h.reports[0]) || !strings.Contains(string(h.reports[0]), `"future_field"`) {
		t.Fatalf("committed raw report is not one complete original value: %q", h.reports)
	}
	var trailing map[string]any
	if err := json.Unmarshal(h.reports[0], &trailing); err != nil {
		t.Fatal(err)
	}
	if _, found := trailing["trailing"]; found {
		t.Fatal("second JSON value was merged into the report")
	}
}

func TestFrozenWorkoutIsRetryableWithoutTaskOrReceipt(t *testing.T) {
	_, base := newFake(t)
	h := &claimedWorkoutFake{fakeHost: base, frozen: true}
	c := New(h)
	c.Routes()
	w := uploadWorkoutRaw(t, h, claimedWorkoutRaw(t))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("frozen workout = %d, want retryable 503: %s", w.Code, w.Body.String())
	}
	if h.committed != 0 || len(h.sc.Tasks) != 0 {
		t.Fatalf("frozen write reached task/receipt: commits=%d tasks=%d", h.committed, len(h.sc.Tasks))
	}
}
