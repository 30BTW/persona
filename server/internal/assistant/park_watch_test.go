//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParkWatchAdmission(t *testing.T) {
	now := time.Now()
	input := &ParkEvidence{Kind: "watch", Target: "Build status", Wake: "Status changes", NextActor: "external", Watch: &parkWatch{Machine: "computer", Command: "gh run list", Trigger: "changed"}}
	e, missing := readParkEvidence(input, parkExternalEvent, "1h", now)
	if len(missing) != 0 || e.Watch.Interval != 300 || e.Watch.Timeout != 30 {
		t.Fatalf("admission: %+v %v", e, missing)
	}
	if input.Watch.Interval != 0 {
		t.Fatal("admission mutated caller")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*parkWatch)
	}{
		{"short interval", func(w *parkWatch) { w.Interval = 59 }},
		{"long timeout", func(w *parkWatch) { w.Timeout = 121 }},
		{"missing match", func(w *parkWatch) { w.Trigger = "match" }},
		{"forbidden", func(w *parkWatch) { w.Command = "rm file" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := *e.Watch
			tc.mutate(&w)
			if readParkWatch(&w) == nil {
				t.Fatal("invalid watch accepted")
			}
		})
	}
}

func TestParkWatchObservation(t *testing.T) {
	now := time.Now()
	result := proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64)}
	w := parkWatch{Trigger: "changed"}
	first := observeParkWatch(w, parkWatchObservation{}, result, nil, now)
	if first.Hit || first.Baseline != result.OutputHash {
		t.Fatal("first result did not establish baseline")
	}
	same := observeParkWatch(w, first, result, nil, now)
	if same.Hit {
		t.Fatal("same output woke supervisor")
	}
	result.OutputHash = strings.Repeat("b", 64)
	changed := observeParkWatch(w, same, result, nil, now)
	if !changed.Hit {
		t.Fatal("changed output did not wake supervisor")
	}
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		failed := observeParkWatch(w, first, result, err, now)
		if failed.Hit || failed.Baseline != first.Baseline || failed.Failures != 1 {
			t.Fatal("failed command changed evidence")
		}
	}
	for _, code := range []int{-1, 2, 126, 127} {
		result.ExitCode = code
		failed := observeParkWatch(parkWatch{Trigger: "exit_code", ExitCode: code}, first, result, nil, now)
		if failed.Hit || failed.Failures != 1 {
			t.Fatal("script failure counted as hit")
		}
	}
	result.ExitCode = 0
	result.Matched = true
	if !observeParkWatch(parkWatch{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("match ignored")
	}
	result.ExitCode = 1
	if observeParkWatch(parkWatch{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("failed match command woke supervisor")
	}
	if !observeParkWatch(parkWatch{Trigger: "exit_code", ExitCode: 1}, first, result, nil, now).Hit {
		t.Fatal("absence predicate ignored")
	}
}

func TestParkWatchWakeIsRoundScopedAndDoesNotComplete(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), WaitingOn: parkExternalEvent, Reason: "Wait for build"})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now.Add(-time.Hour)}
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("old round woke current park")
	}
	row.ParkAt = now.Truncate(time.Microsecond)
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewPending || got.DoneAt != nil || !pendingReviewSignal(s, task.ID) {
		t.Fatal("hit must request review without completion")
	}
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	got = todoNow(s, task.ID)
	if len(got.Supervision.Reviews) != 1 {
		t.Fatal("duplicate observation wrote another review")
	}
	// A completion racing an in-flight command also revokes its wake authority.
	s.todos.mu.Lock()
	s.todos.todos[task.ID].DoneAt = &now
	s.todos.todos[task.ID].Supervision.State = reviewParked
	s.todos.mu.Unlock()
	s.wakeParkWatch(t.Context(), row, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("closed task accepted a late watch wake")
	}
}

type parkWatchTestStore struct {
	*memStore
	row        db.ParkWatchRow
	writes     int
	controlErr error
}

func (st *parkWatchTestStore) PutParkWatch(_ context.Context, r db.ParkWatchRow) error {
	st.row = r
	return nil
}
func (st *parkWatchTestStore) ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error) {
	return nil, nil
}
func (st *parkWatchTestStore) FinishParkWatch(_ context.Context, r db.ParkWatchRow) (bool, error) {
	st.row = r
	st.writes++
	return true, nil
}
func (st *parkWatchTestStore) ParkWatchApproved(context.Context, string, string) (bool, error) {
	return false, nil
}
func (st *parkWatchTestStore) ApproveParkWatch(context.Context, string, string, string, time.Time) error {
	return nil
}
func (st *parkWatchTestStore) ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error) {
	return st.controlErr == nil, st.controlErr
}

func TestParkWatchAgentCanParkOnlyItsOwnTask(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}}
	s, _, task := newSupervisedService(t)
	s.setStore(func() Store { return st })
	holdDigest(s)
	request := agentParkWatchRequest{Condition: parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}, Until: "1h", Target: "Build", Wake: "New result"}
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "unrelated-session", request, "Waiting for build", time.Now()); err == nil {
		t.Fatal("unrelated agent parked task")
	}
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "s1", request, "Waiting for build", time.Now()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewParked || got.Supervision.parking().Evidence.Kind != "watch" {
		t.Fatal("own task not parked")
	}
	request.Condition.Command = "rm file"
	if _, err := s.parkAgentWatch(t.Context(), task, "box", "s1", request, "Waiting", time.Now()); err == nil {
		t.Fatal("agent bypassed forbidden classification")
	}
}

func TestParkWatchControlsRejectStaleRound(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"park_at":"` + now.Add(-time.Hour).Format(time.RFC3339Nano) + `"}`
	for _, action := range []string{"check", "stop"} {
		path := "/api/v1/todos/" + task.ID + "/watch/" + action
		if got := placeDo(s, "", "POST", path, body); got.Code != 409 {
			t.Fatalf("stale %s: %d %s", action, got.Code, got.Body.String())
		}
		if got := placeDo(s, "viewer", "POST", path, body); got.Code != 403 {
			t.Fatalf("viewer controlled watch: %d", got.Code)
		}
	}
}

func TestParkWatchUnsupportedNodeFailsThreeTimesWithoutExecution(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	now := time.Now().UTC()
	spec := &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed", Interval: 60, Timeout: 30}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	for i := 1; i <= 3; i++ {
		s.checkParkWatch(t.Context(), st, row, now)
		row = st.row
		got := todoNow(s, task.ID)
		if i < 3 && got.Supervision.State != reviewParked {
			t.Fatal("early failure woke supervisor")
		}
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewPending || got.DoneAt != nil || row.WakeKey != "failures" {
		t.Fatal("third failure did not request review")
	}
	o := got.Supervision.Reviews[len(got.Supervision.Reviews)-1].WatchObservation
	if o == nil || o.Failures != 3 || !o.FailureTold || o.Hit {
		t.Fatal("failure misreported as a hit")
	}
}

func TestParkWatchStopRevokesLateWakeEvenWhenJobUpdateFails(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}, controlErr: errors.New("job row unavailable")}
	s.setStore(func() Store { return st })
	now := time.Now().UTC()
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"park_at":"` + now.Format(time.RFC3339Nano) + `"}`
	response := placeDo(s, "", "POST", "/api/v1/todos/"+task.ID+"/watch/stop", body)
	if response.Code != 204 {
		t.Fatalf("stop: %d %s", response.Code, response.Body.String())
	}
	s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: task.ID, ParkAt: now}, parkWatchObservation{Hit: true})
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewParked || !got.Supervision.parking().WatchStopped {
		t.Fatal("stopped watch woke supervisor")
	}
}

func TestParkWatchClosedTaskDropsLateWake(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	now := time.Now().UTC()
	s.todos.mu.Lock()
	current := s.todos.todos[task.ID]
	current.DoneAt = &now
	current.Supervision.State = reviewParked
	current.Supervision.Reviews = append(current.Supervision.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour)})
	s.todos.mu.Unlock()
	s.wakeParkWatch(t.Context(), db.ParkWatchRow{TodoID: task.ID, ParkAt: now}, parkWatchObservation{Hit: true})
	if todoNow(s, task.ID).Supervision.State != reviewParked {
		t.Fatal("late watch result revived a closed task")
	}
}

func TestParkWatchTypedFailureAndLegacyStorage(t *testing.T) {
	for _, raw := range []string{`{"error":"old failure","baseline":"keep","failures":2}`, `{"failure":{"code":"timeout","message":"new failure"},"error":"ignored","baseline":"keep","failures":2}`} {
		var o parkWatchObservation
		if err := json.Unmarshal([]byte(raw), &o); err != nil {
			t.Fatal(err)
		}
		if o.Failure == nil || !o.Failure.Code.Valid() || o.Baseline != "keep" || o.Failures != 2 {
			t.Fatalf("migration lost state: %+v", o)
		}
		encoded, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"error"`) {
			t.Fatal("legacy string escaped into new storage")
		}
		var again parkWatchObservation
		if err := json.Unmarshal(encoded, &again); err != nil || again.Failure.Message != o.Failure.Message {
			t.Fatal("typed restart failed", err)
		}
	}
	for _, tc := range []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{errWatchUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{errInvalidWatchResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{errors.New("runner failed"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	} {
		prev := parkWatchObservation{Baseline: strings.Repeat("a", 64)}
		o := observeParkWatch(parkWatch{Trigger: "changed"}, prev, proto.RoutineCheckResult{}, tc.err, time.Now())
		if o.Failure == nil || o.Failure.Code != tc.code || o.Hit || o.Baseline != prev.Baseline {
			t.Fatalf("typed failure: %+v", o)
		}
		ok := observeParkWatch(parkWatch{Trigger: "changed"}, o, proto.RoutineCheckResult{OutputHash: prev.Baseline}, nil, time.Now())
		if ok.Failure != nil {
			t.Fatal("successful result retained stale failure")
		}
	}
}
