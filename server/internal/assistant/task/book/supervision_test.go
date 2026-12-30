package book

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// What an acceptance took is the rounds since the task was last accepted, not the ledger's running count: a task
// accepted, reopened and accepted again is not charged its earlier rounds twice.
func TestReworkedSinceAccepted(t *testing.T) {
	r := func(verdicts ...string) Supervision {
		var v Supervision
		for _, verdict := range verdicts {
			v.Reviews = append(v.Reviews, TaskReview{Verdict: verdict})
		}
		return v
	}
	for _, c := range []struct {
		v    Supervision
		want int
	}{
		{r(), 0},
		{r(ReviewAccepted), 0},
		{r(ReviewRework), 1},
		{r(ReviewRework, ReviewRework, ReviewAccepted), 2},
		{r(ReviewRework, ReviewRework, ReviewAccepted, ReviewRework, ReviewAccepted), 1},
		{r(ReviewRework, ReviewAccepted, ReviewRework), 1},
		{r(ReviewRework, ReviewNeedsUser, ReviewParked, ReviewRework, ReviewAccepted), 2},
	} {
		if got := c.v.ReworkedSinceAccepted(); got != c.want {
			t.Errorf("%v: %d rounds, want %d", c.v.Reviews, got, c.want)
		}
	}
}

func TestSupervisionCloneCopiesAutoReviewOtherRepos(t *testing.T) {
	orig := &Supervision{AutoReview: &AutoReview{ID: "rv_1", State: "clean", OtherRepos: []string{"service-a", "service-b"}}}
	cloned := orig.Clone()
	cloned.AutoReview.OtherRepos[0] = "mutated"
	if orig.AutoReview.OtherRepos[0] != "service-a" {
		t.Fatalf("Supervision.Clone shared OtherRepos backing array: %v", orig.AutoReview.OtherRepos)
	}
}

func TestOwnerWaitCloneCopiesCardlessStampAndNotifiedAt(t *testing.T) {
	notified, told := time.Now().UTC(), time.Now().Add(time.Minute).UTC()
	wantNotified, wantTold := notified, told
	origNotified, origTold := notified, told
	v := &Supervision{Waits: &OwnerWait{NotifiedAt: &origNotified, CardlessToldAt: &origTold}}
	clone := v.Clone()
	failIf(t, clone.Waits.NotifiedAt == v.Waits.NotifiedAt || clone.Waits.CardlessToldAt == v.Waits.CardlessToldAt, "cloning an owner wait aliased one of its timestamp pointers")
	*clone.Waits.NotifiedAt = clone.Waits.NotifiedAt.Add(time.Hour)
	*clone.Waits.CardlessToldAt = clone.Waits.CardlessToldAt.Add(time.Hour)
	failIf(t, !v.Waits.NotifiedAt.Equal(wantNotified) || !v.Waits.CardlessToldAt.Equal(wantTold), "cloning an owner wait shared one of its timestamps")
}

// The wait is kept in the database with the ledger, so a manager restart does not let the task be accepted.
func TestOwnerWaitSurvivesTheLedgerRow(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	notified := at.Add(time.Minute)
	v := &Supervision{Supervisor: "conv1", DoneWhen: []string{}, Waits: &OwnerWait{Work: at.Add(-time.Hour), At: at, Reason: "the owner picks a version", NotifiedAt: &notified}}
	back := SupervisionFromRow(v.Row("todo_x"))
	if back.Waits == nil || !back.Waits.At.Equal(at) || !back.Waits.Work.Equal(at.Add(-time.Hour)) || back.Waits.Reason != "the owner picks a version" ||
		back.Waits.NotifiedAt == nil || !back.Waits.NotifiedAt.Equal(notified) {
		t.Fatalf("waits back from its row = %+v", back.Waits)
	}
	pending := SupervisionFromRow((&Supervision{Waits: &OwnerWait{PushPending: true}}).Row("todo_pending"))
	if pending.Waits == nil || !pending.Waits.PushPending {
		t.Fatalf("pending delivery did not round-trip: %+v", pending.Waits)
	}
	c := v.Clone()
	c.Waits.Reason = "changed"
	failIf(t, v.Waits.Reason != "the owner picks a version", "clone shares the wait")
	if none := (&Supervision{}).Row("todo_y"); none.Waits != nil {
		t.Fatalf("no wait is written as %s", none.Waits)
	}
}

// Persisted provenance has a stable JSON name and is carried by the database row, not a process-local flag.
func TestAgentTransferAssignmentRowRoundTrip(t *testing.T) {
	v := &Supervision{Supervisor: "lead1", SupervisorSource: "explicit", UpdatedAt: time.Now()}
	back := SupervisionFromRow(v.Row("task"))
	raw, err := json.Marshal(back)
	failIf(t, err != nil || back.SupervisorSource != "explicit" || !strings.Contains(string(raw), `"supervisor_source":"explicit"`), "assignment lost: %s %v", raw, err)
}

func TestCriteriaLegacyAndReordering(t *testing.T) {
	v := SupervisionFromRow(db.TodoSupervisionRow{DoneWhen: []string{"build", "test"}, Reviews: json.RawMessage("[]")})
	if len(v.Criteria) != 2 || v.Criteria[0].State != "pending" || v.Criteria[0].At != nil || v.Criteria[0].By != "" {
		t.Fatalf("legacy criteria: %+v", v.Criteria)
	}
	at := time.Now().UTC()
	v.ApplyChecks([]ReviewCheck{{Criterion: "test", Met: true, Evidence: "go test: PASS"}}, at, "supervisor:main")
	v.DoneWhen = []string{"test", "deploy", "build"}
	v = v.Clone()
	if v.Criteria[0].Criterion != "test" || v.Criteria[0].State != "met" || v.Criteria[0].Evidence != "go test: PASS" ||
		!v.Criteria[0].At.Equal(at) || v.Criteria[1].State != "pending" || v.Criteria[2].State != "pending" {
		t.Fatalf("reordered criteria: %+v", v.Criteria)
	}
	copy := v.Clone()
	copy.Criteria[0].Evidence = "changed clone"
	*copy.Criteria[0].At = at.Add(time.Hour)
	if v.Criteria[0].Evidence != "go test: PASS" || !v.Criteria[0].At.Equal(at) {
		t.Fatal("clone aliases the ledger")
	}
}

// failIf keeps the check at the call site so failures name the scenario and the failing observation.
func failIf(t testing.TB, failed bool, format string, args ...any) {
	t.Helper()
	if failed {
		t.Fatalf(format, args...)
	}
}

// The reviewer's source session is stored beside the run, not in its wire JSON, and must come back after a restart.
func TestAutoReviewSourceSessionSurvivesTheLedgerRow(t *testing.T) {
	v := &Supervision{Supervisor: "conv1", AutoReview: &AutoReview{ID: "run1", State: AutoRunning, WorkerSessionID: "s1"}}
	back := SupervisionFromRow(v.Row("task"))
	failIf(t, back.AutoReview == nil || back.AutoReview.WorkerSessionID != "s1", "auto review back from its row = %+v", back.AutoReview)
}
