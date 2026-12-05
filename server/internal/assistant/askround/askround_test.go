package askround_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type recordFunc func(context.Context, string) (*db.InteractionRecord, error)

func (f recordFunc) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	return f(ctx, id)
}

func question(id string, at time.Time) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "worker", Kind: proto.IxQuestion, CreatedAt: at,
		Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}}}}}
}

func TestBindInteractionRestoresOnlyTheSameOccurrence(t *testing.T) {
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	ix := question("ix_round", at)
	var record *db.InteractionRecord
	var historyErr error
	recorder := recordFunc(func(context.Context, string) (*db.InteractionRecord, error) {
		return record, historyErr
	})
	activeCalls := 0
	active := func(context.Context) (wireids.TodoID, error) {
		activeCalls++
		return "todo_b", nil
	}
	bind := func() proto.Interaction {
		return askround.BindInteraction(t.Context(), recorder, ix, time.Second, active, nil)
	}

	record = &db.InteractionRecord{Interaction: question("ix_round", at)}
	record.Interaction.TodoID = "todo_a"
	if got := bind(); got.TodoID != "todo_a" || activeCalls != 0 {
		t.Fatalf("same occurrence = todo %q, active calls %d", got.TodoID, activeCalls)
	}
	record.Interaction.TodoID = ""
	if got := bind(); got.TodoID != "" || activeCalls != 0 {
		t.Fatalf("legacy occurrence guessed a todo: %q", got.TodoID)
	}

	// A genuinely new occurrence under the same runtime ID takes the assignment at its own creation.
	ix.CreatedAt = at.Add(time.Second)
	if got := bind(); got.TodoID != "todo_b" || activeCalls != 1 {
		t.Fatalf("replacement occurrence = todo %q, active calls %d", got.TodoID, activeCalls)
	}
	record = nil
	if got := bind(); got.TodoID != "todo_b" || activeCalls != 2 {
		t.Fatalf("new interaction = todo %q, active calls %d", got.TodoID, activeCalls)
	}

	historyErr = errors.New("history unavailable")
	if got := bind(); got.TodoID != "" || activeCalls != 2 {
		t.Fatalf("history failure did not fail closed: todo %q, active calls %d", got.TodoID, activeCalls)
	}
	historyErr = nil
	ix.CreatedAt = time.Time{}
	if got := bind(); got.TodoID != "" || activeCalls != 2 {
		t.Fatalf("unknown durable legacy interaction guessed a todo: %q", got.TodoID)
	}
}

func TestBindInteractionFailuresStayUnbound(t *testing.T) {
	ix := question("ix_active_failure", time.Now())
	activeErr := errors.New("todos unavailable")
	got := askround.BindInteraction(t.Context(), nil, ix, time.Second,
		func(context.Context) (wireids.TodoID, error) { return "", activeErr }, nil)
	if got.TodoID != "" {
		t.Fatalf("active-todo failure bound %q", got.TodoID)
	}
	ix.Kind = proto.IxPermission
	called := false
	got = askround.BindInteraction(t.Context(), nil, ix, time.Second,
		func(context.Context) (wireids.TodoID, error) { called = true; return "todo_a", nil }, nil)
	if got.TodoID != "" || called {
		t.Fatalf("non-question binding = %q, active called %v", got.TodoID, called)
	}
}

func TestDecisionTodoOnlyTheUsersOwnBoundAnswer(t *testing.T) {
	at := time.Now()
	ix := question("ix_decision", at)
	ix.TodoID = "todo_a"
	answer := map[string]string{"Which branch?": "main"}
	for _, tc := range []struct {
		name   string
		r      proto.Resolution
		status string
	}{
		{"default", proto.Resolution{Answers: answer, AnsweredBy: proto.AnsweredByDefault, Late: true}, "resolved"},
		{"terminal", proto.Resolution{Answers: answer, AnsweredBy: proto.AnsweredByTerminal}, "resolved"},
		{"assistant", proto.Resolution{Answers: answer, AnsweredBy: proto.AnsweredByAssistant}, "resolved"},
		{"late", proto.Resolution{Answers: answer, Late: true}, "resolved"},
		{"dismissed", proto.Resolution{Answers: answer, Dismiss: true}, "resolved"},
		{"failed", proto.Resolution{Answers: answer}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if todo, ok := askround.DecisionTodo(ix, tc.r, tc.status); ok || todo != "" {
				t.Fatalf("decision target = %q, %v", todo, ok)
			}
		})
	}
	if todo, ok := askround.DecisionTodo(ix, proto.Resolution{Answers: answer}, "resolved"); !ok || todo != "todo_a" {
		t.Fatalf("owner answer target = %q, %v", todo, ok)
	}
	ix.TodoID = ""
	if todo, ok := askround.DecisionTodo(ix, proto.Resolution{Answers: answer}, "resolved"); ok || todo != "" {
		t.Fatalf("legacy answer guessed a target: %q, %v", todo, ok)
	}
}

func TestFinishAnswerRejectsAReopenedRunWithoutSettling(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "todo_ask_round_guard"
	if err := d.CreateTodo(t.Context(), db.TodoRow{ID: id, Title: "Question", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	oldRun, err := d.ReadTodoRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	done := true
	if _, err := d.EditTodo(t.Context(), id, db.TodoEdit{Done: &done}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	done = false
	if _, err := d.EditTodo(t.Context(), id, db.TodoEdit{Done: &done}, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	recorded, settled := false, false
	err = askround.FinishAnswer(
		func() { recorded = true },
		func() error {
			_, err := d.EditTodo(t.Context(), id, askround.OwnerDoneEdit("", &oldRun), at.Add(3*time.Minute))
			return err
		},
		func() { settled = true },
	)
	if !errors.Is(err, db.ErrTodoRunChanged) || !recorded || settled {
		t.Fatalf("stale answer: err=%v recorded=%v settled=%v", err, recorded, settled)
	}
	row, err := d.GetTodo(t.Context(), id)
	if err != nil || row.DoneAt != nil {
		t.Fatalf("stale answer closed the reopened todo: %+v, %v", row, err)
	}

	freshRun, err := d.ReadTodoRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	settled = false
	err = askround.FinishAnswer(func() {}, func() error {
		_, err := d.EditTodo(t.Context(), id, askround.OwnerDoneEdit("", &freshRun), at.Add(4*time.Minute))
		return err
	}, func() { settled = true })
	if err != nil || !settled {
		t.Fatalf("fresh answer: err=%v settled=%v", err, settled)
	}
	row, err = d.GetTodo(t.Context(), id)
	if err != nil || row.DoneAt == nil {
		t.Fatalf("fresh answer did not close its own round: %+v, %v", row, err)
	}
}
