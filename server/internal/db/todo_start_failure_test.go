package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// A start can fail whatever its to-do began to wait on, or was handed back for, while it was on the way. Only a to-do
// that was closed, or that a newer start has, refuses the failure.
func TestFailTodoFromEveryOpenState(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	yes, wake := true, at.Add(time.Hour).UnixMicro()
	for name, now := range map[string]TodoStateRecord{
		"idle":                {ExecutionState: "idle"},
		"queued":              {ExecutionState: "queued"},
		"running":             {ExecutionState: "running"},
		"waiting_agent_input": {ExecutionState: "waiting_agent_input", AskID: "ask-1", WaitActor: "supervisor"},
		"waiting_owner":       {ExecutionState: "waiting_owner", AskID: "ask-1", CanWait: &yes},
		"waiting_external": {ExecutionState: "waiting_external", WaitSource: "external_event", WaitReference: "the paint shop",
			Wake: "at_time", WakeAt: &wake},
		"needs_review": {ExecutionState: "needs_review"},
	} {
		t.Run(name, func(t *testing.T) {
			id := "fail-" + name
			createTodoState(t, d, id, at)
			run, err := d.QueueTodoRun(ctx, id, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			prior := readTodoState(t, d, id)
			now.Lifecycle, now.RunEpoch = "open", run.RunEpoch
			if err := d.WriteTodoState(ctx, prior, now, TodoStateProjection{Todo: prior.Legacy}); err != nil {
				t.Fatal(err)
			}
			if _, err := d.FailTodo(ctx, id, "Launch failed", at.Add(time.Minute), &TodoRun{RunEpoch: run.RunEpoch + 1}); !errors.Is(err, ErrTodoRunChanged) {
				t.Fatalf("the failure of another start = %v", err)
			}
			row, err := d.FailTodo(ctx, id, "Launch failed", at.Add(time.Minute), &run)
			if err != nil || row.StartError != "Launch failed" {
				t.Fatalf("fail = %+v, %v", row, err)
			}
			if got := readTodoState(t, d, id); got.State.ExecutionState != "start_failed" || got.State.Lifecycle != "open" || got.State.AskID != "" {
				t.Fatalf("failed = %+v", got.State)
			}
			if _, next, err := d.RetryTodo(ctx, id, at.Add(2*time.Minute)); err != nil || next == nil || next.RunEpoch <= run.RunEpoch {
				t.Fatalf("retry = %+v, %v", next, err)
			}
		})
	}
	createTodoState(t, d, "fail-closed", at)
	if _, _, err := d.AutoDoneTodo(ctx, "fail-closed", "", at.Add(time.Minute), at, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FailTodo(ctx, "fail-closed", "Launch failed", at.Add(2*time.Minute)); !errors.Is(err, ErrTodoCompleted) {
		t.Fatalf("a closed to-do took the failure: %v", err)
	}
}

// Dispatching a to-do ends the external wait recorded before: a plan's takeover and a Retry both do. A wait on the
// owner is not the dispatch's to end, and a wait recorded after it stands.
func TestDispatchEndsAnOlderExternalWait(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	wait := func(id, kind string) {
		t.Helper()
		on := "the paint shop"
		if _, err := d.EditTodo(ctx, id, TodoEdit{WaitingKind: &kind, WaitingOn: &on}, at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, kind, left string }{
		{"external", WaitingKindExternal, ""},
		{"owner", WaitingKindOwnerDecision, WaitingKindOwnerDecision},
	} {
		var before int64 // the revision the dispatch starts from
		at0 := func(id string) error {
			row, err := d.GetTodo(ctx, id)
			if err == nil {
				before = row.StateRevision
			}
			return err
		}
		for how, dispatch := range map[string]func(id string) (*TodoRow, *TodoRun, error){
			"takeover": func(id string) (*TodoRow, *TodoRun, error) {
				if err := at0(id); err != nil {
					return nil, nil, err
				}
				row, run, err := d.TakeTodoRun(ctx, id, true, nil)
				return row, &run, err
			},
			"takeover of a queued one": func(id string) (*TodoRow, *TodoRun, error) {
				if _, err := d.QueueTodoRun(ctx, id, true, nil); err != nil {
					return nil, nil, err
				}
				if err := at0(id); err != nil {
					return nil, nil, err
				}
				row, run, err := d.TakeTodoRun(ctx, id, true, nil)
				return row, &run, err
			},
			"retry": func(id string) (*TodoRow, *TodoRun, error) {
				if _, err := d.FailTodo(ctx, id, "Launch failed", at.Add(time.Minute)); err != nil {
					return nil, nil, err
				}
				if err := at0(id); err != nil {
					return nil, nil, err
				}
				return d.RetryTodo(ctx, id, at.Add(2*time.Minute))
			},
		} {
			t.Run(tc.name+" "+how, func(t *testing.T) {
				id := "wait-" + tc.name + "-" + how
				createTodoState(t, d, id, at)
				wait(id, tc.kind)
				row, run, err := dispatch(id)
				if err != nil {
					t.Fatal(err)
				}
				stored, err := d.GetTodo(ctx, id)
				if err != nil || stored.WaitingKind != tc.left || (stored.WaitingOn == "") != (tc.left == "") {
					t.Fatalf("stored wait = %q %q, %v; want %q", stored.WaitingKind, stored.WaitingOn, err, tc.left)
				}
				if row.WaitingKind != stored.WaitingKind || row.WaitingOn != stored.WaitingOn || row.StateRevision != stored.StateRevision {
					t.Fatalf("answered %+v, stored %+v", row, stored)
				}
				advanced := int64(1) // once for a dispatch that changed anything
				if how == "takeover of a queued one" && tc.left != "" {
					advanced = 0
				}
				if stored.StateRevision != before+advanced {
					t.Fatalf("revision %d after %d, want one more only for a change", stored.StateRevision, before)
				}
				if got := readTodoState(t, d, id).State; got.ExecutionState != "queued" || got.RunEpoch != run.RunEpoch {
					t.Fatalf("dispatched = %+v, run %+v", got, run)
				}
				wait(id, WaitingKindExternal)
				if again, err := d.QueueTodoRun(ctx, id, false, run); err != nil || again != *run {
					t.Fatalf("the start itself = %+v, %v", again, err)
				}
				if later, err := d.GetTodo(ctx, id); err != nil || later.WaitingKind != WaitingKindExternal || later.WaitingOn == "" {
					t.Fatalf("a wait recorded after the dispatch is gone: %+v, %v", later, err)
				}
			})
		}
	}
}

// The end of the automatic park of an undispatched to-do leaves one dispatched meanwhile queued: no Agent has it yet,
// and a to-do that read running would refuse its own start.
func TestEndingAnAutomaticParkLeavesAQueuedTodoQueued(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for name, tc := range map[string]struct {
		by   string
		take bool
		want string
	}{
		"dispatched":        {"todo_wait", true, "queued"},
		"not dispatched":    {"todo_wait", false, "idle"},
		"a supervisor's":    {"main", false, "running"},
		"the same, retaken": {"main", true, "running"},
	} {
		t.Run(name, func(t *testing.T) {
			id := "park-" + name
			createTodoState(t, d, id, at)
			park, _ := json.Marshal([]map[string]any{{"at": at, "verdict": "parked", "by": tc.by, "reason": "the paint shop", "waiting_on": "external_event",
				"until": at.Add(time.Hour), "evidence": map[string]any{"kind": "external_event", "target": "the paint shop", "wake": "w", "next_actor": "external"}}})
			ledger := TodoSupervisionRow{TodoID: id, Supervisor: "main", State: "parked", Reviews: park, UpdatedAt: at}
			if err := d.PutTodoSupervision(ctx, ledger); err != nil {
				t.Fatal(err)
			}
			if got := readTodoState(t, d, id).State.ExecutionState; got != "waiting_external" {
				t.Fatalf("parked = %q", got)
			}
			if tc.take {
				if _, _, err := d.TakeTodoRun(ctx, id, true, nil); err != nil {
					t.Fatal(err)
				}
			}
			ledger.State, ledger.UpdatedAt = "", at.Add(time.Second)
			if err := d.PutTodoSupervision(ctx, ledger); err != nil {
				t.Fatal(err)
			}
			if got := readTodoState(t, d, id).State.ExecutionState; got != tc.want {
				t.Fatalf("park ended = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFailTodoWithoutRoundPersistsDismissedStartError(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "fail-no-round"
	createTodoState(t, d, id, at)
	if _, err := d.LinkTodoAgent(ctx, id, "box", "wrk00001", "Fix login", "/code/app", "claude", "", at); err != nil {
		t.Fatal(err)
	}
	failAt := at.Add(time.Minute)
	row, err := d.FailTodoWithoutRound(ctx, id, "dialog_open", failAt)
	if err != nil {
		t.Fatalf("FailTodoWithoutRound: %v", err)
	}
	if row.DoneAt == nil || row.StartError != "dialog_open" {
		t.Fatalf("row = %+v, want done_at and start_error", row)
	}
	if got := readTodoState(t, d, id); got.State.ExecutionState != "start_failed" {
		t.Fatalf("execution_state = %q, want start_failed", got.State.ExecutionState)
	}
	links, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 {
		t.Fatalf("links = %+v, want 1", links)
	}
	if links[0].ReleasedAt == nil || !links[0].ReleasedAt.Equal(failAt) {
		t.Fatalf("released_at = %v, want %v", links[0].ReleasedAt, failAt)
	}
	if links[0].DismissedAt == nil || !links[0].DismissedAt.Equal(failAt) {
		t.Fatalf("dismissed_at = %v, want %v", links[0].DismissedAt, failAt)
	}
	if links[0].StartError != "dialog_open" {
		t.Fatalf("agent start_error = %q, want %q", links[0].StartError, "dialog_open")
	}
}
