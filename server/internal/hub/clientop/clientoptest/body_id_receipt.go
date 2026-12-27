package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// BodyIDWrapper is the Hub's receipt wrapper for routes whose body names the operation.
type BodyIDWrapper func(kind string, next http.HandlerFunc) http.HandlerFunc

// PostManagerJSON sends an authenticated app request with manager selection by header or query and decodes its
// JSON response for receipt assertions.
func PostManagerJSON[T any](t *testing.T, h http.Handler, token, path, body, manager string, viaHeader bool) (int, T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	if manager != "" && viaHeader {
		req.Header.Set(assistantwire.ManagerHeader, manager)
	} else if manager != "" {
		query := req.URL.Query()
		query.Set(assistantwire.ManagerQuery, manager)
		req.URL.RawQuery = query.Encode()
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out T
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// CheckBodyIDReceipts exercises same-id replay, conflicting bodies, passthrough without an id, and reclaim of an
// unknown follow-up. markFollowupUnknown changes the saved follow-up operation to unknown as a restart does.
func CheckBodyIDReceipts(t *testing.T, wrap BodyIDWrapper, justMeKind, followupKind string, markFollowupUnknown func()) {
	t.Helper()
	var calls atomic.Int32
	handler := wrap(justMeKind, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_msg_id":"just-me-x"}`))
	})
	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
	const p = "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	body := `{"id":"A0000000-0000-4000-8000-000000000001","text":"hello"}`
	if rec := post(p, body); rec.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("first: %d %d", rec.Code, calls.Load())
	}
	if rec := post(p, body); rec.Code != http.StatusOK || calls.Load() != 1 || !strings.Contains(rec.Body.String(), "just-me-x") {
		t.Fatalf("repeat: %d %s, %d calls", rec.Code, rec.Body, calls.Load())
	}
	if rec := post(p, `{"id":"a0000000-0000-4000-8000-000000000001","text":"another"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "op_id_reused") {
		t.Fatalf("another body: %d %s", rec.Code, rec.Body)
	}
	if rec := post(strings.Replace(p, "0f8fad5b", "1f8fad5b", 1), body); rec.Code != http.StatusConflict {
		t.Fatalf("another recording: %d", rec.Code)
	}
	if rec := post(p, `{"id":"not-a-uuid"}`); rec.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("no id: %d %d", rec.Code, calls.Load())
	}

	fu := wrap(followupKind, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"created":true}`))
	})
	rec := httptest.NewRecorder()
	fbody := `{"id":"b0000000-0000-4000-8000-000000000001","text":"draft it"}`
	fu(rec, httptest.NewRequest("POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", strings.NewReader(fbody)))
	n := calls.Load()
	markFollowupUnknown()
	if !strings.Contains(rec.Body.String(), "created") {
		t.Fatalf("follow-up: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	fu(rec, httptest.NewRequest("POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", strings.NewReader(fbody)))
	if rec.Code != http.StatusOK || calls.Load() != n+1 {
		t.Fatalf("an unknown follow-up did not run again: %d, %d calls", rec.Code, calls.Load()-n)
	}
}

// BodyIDFailureHarness is a fresh receipt store and call counter for one failure case.
type BodyIDFailureHarness struct {
	Wrap  BodyIDWrapper
	Calls *atomic.Int32
}

// CheckBodyIDFailureReplays checks that definite manager failures are stored and replayed without a second relay.
func CheckBodyIDFailureReplays(t *testing.T, kind string, newHarness func() BodyIDFailureHarness) {
	t.Helper()
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{http.StatusServiceUnavailable, `{"code":"machine_offline","error":"offline"}`, "machine_offline"},
		{http.StatusNotFound, `{"code":"recording_not_found","error":"no such recording"}`, "recording_not_found"},
		{http.StatusBadGateway, `{"error":"relay failed"}`, "relay failed"},
	} {
		h := newHarness()
		handler := h.Wrap(kind, func(w http.ResponseWriter, r *http.Request) {
			h.Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		})
		const p = "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
		body := `{"id":"a0000000-0000-4000-8000-000000000001","text":"hello"}`
		for i := range 2 {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest("POST", p, strings.NewReader(body)))
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.want) || h.Calls.Load() != 1 {
				t.Fatalf("%d, call %d: %d %s, %d calls", c.status, i+1, rec.Code, rec.Body, h.Calls.Load())
			}
		}
	}
}

// CheckBodyIDDerivation pins the operation a body's id names: the exact id, one per kind, whatever the id's case or
// surrounding space. The call keeps its whole body and outlives its caller, and a body that names no UUID, or that
// cannot be read, gets no operation.
func CheckBodyIDDerivation(t *testing.T, wrap BodyIDWrapper) {
	t.Helper()
	const p = "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	type call struct {
		id, body string
		err      error
	}
	run := func(kind string, body io.Reader) (calls []call, status int) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		wrap(kind, func(_ http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			calls = append(calls, call{r.Header.Get("X-Persona-Op-Id"), string(raw), r.Context().Err()})
		})(rec, httptest.NewRequest(http.MethodPost, p, body).WithContext(ctx))
		return calls, rec.Code
	}
	for _, c := range []struct{ name, kind, body, id string }{
		{"just me", "meeting_just_me", `{"id":"c0000000-0000-4000-8000-00000000000a","text":"x"}`, "c939259a-b64f-8663-8e89-0329984af8a0"},
		{"upper case and space", "meeting_just_me", `{"id":" C0000000-0000-4000-8000-00000000000A ","text":"y"}`, "c939259a-b64f-8663-8e89-0329984af8a0"},
		{"another kind", "meeting_followup", `{"id":"c0000000-0000-4000-8000-00000000000a","text":"x"}`, "fc7e27d7-f2cb-8cdd-8fdf-775f6f64c427"},
	} {
		if calls, code := run(c.kind, strings.NewReader(c.body)); len(calls) != 1 || calls[0] != (call{c.id, c.body, nil}) {
			t.Errorf("%s: calls %+v (%d), want one with id %s, its own body and a live context", c.name, calls, code, c.id)
		}
	}
	for _, body := range []string{``, `not json`, `[]`, `{"id":7}`, `{"text":"x"}`, `{"id":"c0000000-0000-4000-8000-00000000000"}`} {
		if calls, code := run("meeting_just_me", strings.NewReader(body)); len(calls) != 1 || calls[0] != (call{"", body, context.Canceled}) {
			t.Errorf("body %q names no operation: calls %+v (%d), want one as it came", body, calls, code)
		}
	}
	if calls, code := run("meeting_just_me", strings.NewReader(strings.Repeat(" ", 32<<20+1))); len(calls) != 0 || code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over 32 MiB: %d calls, status %d, want none and 413", len(calls), code)
	}
	if calls, code := run("meeting_just_me", iotest.ErrReader(errors.New("cut off"))); len(calls) != 0 || code != http.StatusBadRequest {
		t.Errorf("a body cut off: %d calls, status %d, want none and 400", len(calls), code)
	}
}

// CheckNoReceiptStore checks that without a store the call runs as it came: no operation, its caller's own context.
func CheckNoReceiptStore(t *testing.T, wrap BodyIDWrapper) {
	t.Helper()
	const body = `{"id":"c0000000-0000-4000-8000-00000000000a"}`
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	wrap("meeting_just_me", func(_ http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		if id := r.Header.Get("X-Persona-Op-Id"); id != "" || string(raw) != body || r.Context().Err() == nil {
			t.Errorf("without a store: id %q, body %q, context %v", id, raw, r.Context().Err())
		}
	})(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx))
	if calls != 1 {
		t.Errorf("without a store: %d calls, want 1", calls)
	}
}

// ReclaimStore answers ReclaimClientOp as told and keeps what it was asked.
type ReclaimStore struct {
	Taken bool
	Err   error
	Asked []string
	Left  time.Duration // until the call's deadline
}

// ReclaimClientOp records the call and gives the set answer.
func (s *ReclaimStore) ReclaimClientOp(ctx context.Context, id string) (bool, error) {
	s.Asked = append(s.Asked, id)
	if at, ok := ctx.Deadline(); ok {
		s.Left = time.Until(at)
	}
	return s.Taken, s.Err
}

// CheckReclaim pins when an operation is taken back to run again: only an unknown one of a kind that may run again,
// only when the store took it, asked once with five seconds. reclaim gets a nil store for one that cannot reclaim.
func CheckReclaim(t *testing.T, rerunKind, onceKind string, reclaim func(store *ReclaimStore, op *db.ClientOp) bool) {
	t.Helper()
	for _, c := range []struct {
		name, kind, state string
		store             *ReclaimStore
		asked             int
		want              bool
	}{
		{"unknown and taken", rerunKind, "unknown", &ReclaimStore{Taken: true}, 1, true},
		{"another request took it", rerunKind, "unknown", &ReclaimStore{}, 1, false},
		{"the store failed", rerunKind, "unknown", &ReclaimStore{Taken: true, Err: errors.New("down")}, 1, false},
		{"pending", rerunKind, "pending", &ReclaimStore{Taken: true}, 0, false},
		{"done", rerunKind, "done", &ReclaimStore{Taken: true}, 0, false},
		{"failed", rerunKind, "failed", &ReclaimStore{Taken: true}, 0, false},
		{"a kind that runs once", onceKind, "unknown", &ReclaimStore{Taken: true}, 0, false},
		{"a store that cannot reclaim", rerunKind, "unknown", nil, 0, false},
	} {
		if got := reclaim(c.store, &db.ClientOp{ID: "op-1", Kind: c.kind, State: c.state}); got != c.want {
			t.Errorf("%s: taken back = %v, want %v", c.name, got, c.want)
		}
		if c.store == nil {
			continue
		}
		if len(c.store.Asked) != c.asked || c.asked == 1 && (c.store.Asked[0] != "op-1" || c.store.Left <= 4*time.Second || c.store.Left > 5*time.Second) {
			t.Errorf("%s: store asked %v with %v left, want %d calls for op-1 with 5s", c.name, c.store.Asked, c.store.Left, c.asked)
		}
	}
}
