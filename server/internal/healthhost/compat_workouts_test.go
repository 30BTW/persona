package healthhost

import (
	"errors"
	"io"
	"net/http"
	"testing"
)

type stubWorkoutTransport struct {
	status  int
	body    string
	methods []string
	paths   []string
	headers []http.Header
	bodies  [][]byte
}

func (t *stubWorkoutTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	t.methods = append(t.methods, r.Method)
	t.paths = append(t.paths, path)
	t.headers = append(t.headers, header.Clone())
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	t.bodies = append(t.bodies, raw)
	w.WriteHeader(t.status)
	_, _ = io.WriteString(w, t.body)
	return nil
}

func TestSubmitClaimedWorkout(t *testing.T) {
	tr := &stubWorkoutTransport{status: http.StatusOK, body: `{"accepted":true}`}
	if err := NewClaimedWorkouts(tr).SubmitClaimedWorkout(t.Context(), []byte(`{"id":"workout"}`)); err != nil {
		t.Fatal(err)
	}
	// It names no task, which is how a plugin that needs one knows not to keep the report (the plugin's own test).
	if tr.methods[0] != http.MethodPost || tr.paths[0] != compatInternalPrefix+compatWorkoutsSuffix ||
		tr.headers[0].Get(compatMarkerHeader) != "1" || tr.headers[0].Get("X-Health-Workout-Task") != "" || string(tr.bodies[0]) != `{"id":"workout"}` {
		t.Fatalf("request: %s %s %v %q", tr.methods[0], tr.paths[0], tr.headers[0], tr.bodies[0])
	}
	for status, refused := range map[int]bool{http.StatusBadRequest: true, http.StatusServiceUnavailable: false, http.StatusNotFound: false} {
		err := NewClaimedWorkouts(&stubWorkoutTransport{status: status}).SubmitClaimedWorkout(t.Context(), []byte(`{}`))
		if err == nil || errors.Is(err, ErrWorkoutRefused) != refused {
			t.Errorf("status %d = %v, refused for good %v", status, err, refused)
		}
	}
	if err := NewClaimedWorkouts(nil).SubmitClaimedWorkout(t.Context(), []byte(`{}`)); err == nil || errors.Is(err, ErrWorkoutRefused) {
		t.Errorf("without a plugin = %v, want a retryable error", err)
	}
}
