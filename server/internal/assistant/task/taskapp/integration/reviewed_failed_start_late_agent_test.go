package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// failedStartTodo is what these tests read of a to-do from GET /api/v1/todos/{id}.
type failedStartTodo struct {
	DoneAt     *time.Time `json:"done_at"`
	DoneBy     string     `json:"done_by"`
	StartError string     `json:"start_error"`
	ReopenedAt *time.Time `json:"reopened_at"`
	// CancelledAt marks a cancellation on the API, whose done_by reads review for it as for an acceptance (todos.go, #24264).
	CancelledAt *time.Time `json:"cancelled_at"`
	Supervision *struct {
		State    string   `json:"state"`
		DoneWhen []string `json:"done_when"`
	} `json:"supervision"`
}

const failedStartID = "todo_failed_start_late_agent"

// newReviewedFailedStart starts the manager on a task of the main conversation whose start failed while its Agent box/s1
// stays linked, the link itself carrying the failure as a node reports a session whose start failed. So no round ran:
// it is a failed start, not a follow-up start that failed after a round.
func newReviewedFailedStart(t *testing.T) (*assistant.Service, *rrHub) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	database.UseTodoState(statestore.Machine{}) // FailTodo below writes through it, as the manager does
	ctx, at := t.Context(), time.Now().UTC().Add(-time.Minute)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1", "done_delay_ms": 1}))
	must(database.CreateTodo(ctx, db.TodoRow{ID: failedStartID, Title: "Fix the login crash", Origin: "conv1", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}))
	must(database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: failedStartID, Supervisor: "conv1", DoneWhen: []string{"the PR is merged"},
		Reviews: json.RawMessage(`[]`), UpdatedAt: at}))
	_, err := database.LinkTodoAgentWithSource(ctx, failedStartID, "box", "s1", "Fix the login crash", "/code/app", "claude", "synthetic start failure", "plan", "", at)
	must(err)
	_, err = database.FailTodo(ctx, failedStartID, "synthetic start failure", at)
	must(err)
	hub := newRRHub(t, `{"verdict":"done","reason":"the new work is complete"}`)
	hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	hub.setSessions("box", lateAgentSession(proto.StatusOffline, ""))
	s := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)
	return s, hub
}

func lateAgentSession(status, text string) proto.Session {
	state := proto.StateUnread
	if status == proto.StatusWorking {
		state = proto.StateWorking
	}
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: status, State: state,
		LastText: text, UpdatedAt: time.Now()}
}

// lateAgentTurn is a turn of Agent box/s1 starting (working) or ending, as the node reports it.
func lateAgentTurn(t *testing.T, s *assistant.Service, hub *rrHub, status, text string) {
	t.Helper()
	hub.setSessions("box", lateAgentSession(status, text))
	ref := assistant.SessionRef{MachineID: "box", SessionID: "s1"}
	if status == proto.StatusWorking {
		s.TurnStarted(t.Context(), ref)
	} else {
		s.TurnEnded(t.Context(), ref)
	}
}

func readFailedStart(t *testing.T, s *assistant.Service) failedStartTodo {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/"+failedStartID, nil)
	if code != http.StatusOK {
		t.Fatalf("GET the task = %d: %s", code, body)
	}
	var item struct {
		Todo failedStartTodo `json:"todo"`
	}
	if err := json.Unmarshal(body, &item); err != nil {
		t.Fatalf("decode the task: %v (%s)", err, body)
	}
	return item.Todo
}

func reviewFailedStart(t *testing.T, s *assistant.Service, args map[string]any) {
	t.Helper()
	args["todo_id"] = failedStartID
	if res, err := runToolJSON(t, s, "conv1", "task_review", args); err != nil {
		t.Fatalf("task_review %v: %v (%s)", args["verdict"], err, res)
	}
}

// completeChecks marks every criterion of the task met, with its evidence.
func completeChecks(got failedStartTodo) []map[string]any {
	var checks []map[string]any
	if got.Supervision != nil {
		for _, criterion := range got.Supervision.DoneWhen {
			checks = append(checks, map[string]any{"criterion": criterion, "met": true, "evidence": "verified: " + criterion})
		}
	}
	return checks
}

// A late receipt is not a new turn, and the late Agent's own turn is no word that the task wants more either: an
// accepted failed start with a still-linked Agent stays closed until its conversation sends that Agent more (#7539);
// the turn that starts then reopens it, and its completed end waits for review again. A cancelled failed start never
// reopens this way.
func TestReviewedFailedStartAndLateAgentWork(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		s, hub := newReviewedFailedStart(t)
		reviewFailedStart(t, s, map[string]any{"verdict": "accepted", "note": "accept the recorded outcome",
			"checks": completeChecks(readFailedStart(t, s))})
		got := readFailedStart(t, s)
		if got.StartError != "" || got.DoneBy != db.DoneByReview || got.CancelledAt != nil || got.DoneAt == nil {
			t.Fatalf("accepted failed start = %+v", got)
		}
		lateAgentTurn(t, s, hub, proto.StatusDone, "a receipt from the old turn")
		if got = readFailedStart(t, s); got.DoneAt == nil || got.ReopenedAt != nil {
			t.Fatalf("an old receipt reopened the task: %+v", got)
		}

		lateAgentTurn(t, s, hub, proto.StatusWorking, "")
		if got = readFailedStart(t, s); got.DoneAt == nil || got.ReopenedAt != nil || got.DoneBy != db.DoneByReview {
			t.Fatalf("the late Agent's own turn reopened the accepted task: %+v", got)
		}
		lateAgentTurn(t, s, hub, proto.StatusDone, "the late turn is over")
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/assistant/conversations/conv1/route",
			map[string]string{"todo_id": failedStartID, "text": "carry on with the task"}); code != http.StatusOK {
			t.Fatalf("the owner's message on its card: %d %s", code, body)
		}
		lateAgentTurn(t, s, hub, proto.StatusWorking, "")
		got = readFailedStart(t, s)
		if got.DoneAt != nil || got.ReopenedAt == nil || got.StartError != "" || got.DoneBy != "" {
			t.Fatalf("a turn its conversation sent did not reopen the accepted task: %+v", got)
		}
		lateAgentTurn(t, s, hub, proto.StatusDone, "the new turn is complete")
		waitSettleUntil(t, "review of the new turn", 5*time.Second, func() bool {
			got := readFailedStart(t, s)
			return got.Supervision != nil && got.Supervision.State == "pending_review"
		})
		got = readFailedStart(t, s)
		if got.DoneAt != nil || got.Supervision.State != "pending_review" {
			t.Fatalf("the new turn did not wait for review: %+v", got)
		}
		reviewFailedStart(t, s, map[string]any{"verdict": "accepted", "note": "accept the new turn", "checks": completeChecks(got)})
		if got = readFailedStart(t, s); got.DoneAt == nil || got.DoneBy != db.DoneByReview || got.CancelledAt != nil || got.StartError != "" {
			t.Fatalf("the second acceptance did not close the task: %+v", got)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		s, hub := newReviewedFailedStart(t)
		reviewFailedStart(t, s, map[string]any{"verdict": "cancelled", "note": "no more work"})
		got := readFailedStart(t, s)
		if got.StartError != "" || got.CancelledAt == nil || got.DoneAt == nil {
			t.Fatalf("cancelled failed start = %+v", got)
		}
		lateAgentTurn(t, s, hub, proto.StatusWorking, "")
		if got = readFailedStart(t, s); got.DoneAt == nil || got.CancelledAt == nil || got.ReopenedAt != nil {
			t.Fatalf("a late turn reopened the cancelled task: %+v", got)
		}
	})
}
