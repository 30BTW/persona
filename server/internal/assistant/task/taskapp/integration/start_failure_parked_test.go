package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A task whose Agent does not start is a failed start whatever its to-do began to wait on meanwhile: it is recorded,
// its supervisor is told once, and task_retry or a new plan can take it up. A wait recorded before the task was
// dispatched is over then, and cannot park it again.

// keyedDevices are computers that take a repeatable start key, as current ones do.
type keyedDevices struct{ *settleIntegrationDevices }

func (*keyedDevices) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.StartIdempotency
}

// fenceStarts is the fence's manager (putOffHub) and what its computer answers to each start of the Agent, in order;
// a start past the list brings the Agent up.
type fenceStarts struct {
	t        *testing.T
	database *db.DB
	hub      *startHub
	keyed    bool

	mu      sync.Mutex
	answers []func() error
	made    int
	key     string // the start key of the last start that went past answers
}

func newFenceStarts(t *testing.T, keyed bool, answers ...func() error) *fenceStarts {
	t.Helper()
	database, _, hub := putOffHub(t)
	e := &fenceStarts{t: t, database: database, hub: hub, keyed: keyed, answers: answers}
	hub.start = func() (json.RawMessage, error) {
		e.mu.Lock()
		var answer func() error
		if e.made < len(e.answers) {
			answer = e.answers[e.made]
		}
		e.made++
		e.mu.Unlock()
		if answer == nil {
			return nil, nil
		}
		return nil, answer()
	}
	hub.onDeviceCall = func(_ context.Context, p assistant.DeviceCall) {
		if p.Method == assistantwire.DeviceSessionStart {
			var in struct {
				Key string `json:"idempotency_key"`
			}
			raw, _ := json.Marshal(p.Params)
			_ = json.Unmarshal(raw, &in)
			e.mu.Lock()
			e.key = in.Key
			e.mu.Unlock()
		}
	}
	return e
}

func (e *fenceStarts) open() *assistant.Service {
	e.t.Helper()
	fleet := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: e.hub.settleIntegrationHub}
	opts := assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.database }, Logf: safeTestLogf(e.t), Devices: fleet}
	if e.keyed {
		opts.Devices = &keyedDevices{fleet}
	}
	s := assistant.New(opts)
	e.t.Cleanup(s.Close)
	return s
}

func (e *fenceStarts) starts() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.made
}

// neverAnswers is a start whose hub stops before the computer's answer comes.
func (e *fenceStarts) neverAnswers() func() error {
	stopped := make(chan struct{})
	e.t.Cleanup(func() { close(stopped) })
	return func() error { <-stopped; return refused() }
}

func refused() error {
	return &rpc.Error{Code: proto.CodeAgyMCPUnavailable, Message: "The Agent could not load its tools. Try again.",
		Data: json.RawMessage(`{"delivered":"none","retryable":true,"idempotency_recorded":true}`)}
}

func runFence(t *testing.T, s *assistant.Service) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

// waitsForBox waits until the start is in line for its computer, as a hub that has just started puts it.
func (e *fenceStarts) waitsForBox() {
	e.t.Helper()
	waitUntil(e.t, "the start to wait for its computer", func() bool { q := e.now().task.Queue; return q != nil && q.Key == "machine_reconnect" })
}

// awayBox is e's computer gone or back.
func (e *fenceStarts) awayBox(away bool) {
	var err error
	if away {
		err = errors.New("box is away")
	}
	e.hub.setMachineErr("box", err)
	e.hub.setReachable("box", !away)
}

// waitOn records that the to-do waits on something outside Persona, as the main conversation does; an agentless to-do
// is parked by it at once.
func waitOn(t *testing.T, s *assistant.Service, id string) {
	t.Helper()
	if out, err := runToolOn(t, s, "server", "main0001", "todo_update", map[string]any{"id": id, "waiting_kind": "external", "waiting_on": "the paint shop"}); err != nil {
		t.Errorf("record the wait of %s: %v (%s)", id, err, out)
	}
}

// fenceNow is the fence as stored: the state, the failure, the wait, and the ledger's state.
type fenceNow struct {
	execution, lifecycle, startError, waitingKind, waitingOn, ledger string
	signals                                                          int
	task                                                             fenceTask
}

type fenceTask struct {
	Error   string `json:"error"`
	Attempt *struct {
		Key string `json:"idempotency_key"`
	} `json:"start_attempt"`
	Queue *struct {
		Key string `json:"key"`
	} `json:"queue"`
}

func (e *fenceStarts) now() fenceNow {
	e.t.Helper()
	var n fenceNow
	if err := e.database.QueryRow(e.t.Context(), `SELECT COALESCE(t.execution_state, ''), COALESCE(t.lifecycle, ''), t.start_error,
		t.waiting_kind, t.waiting_on, COALESCE(s.state, ''),
		(SELECT count(*) FROM settings, jsonb_path_query(value, '$.**.supervise_pending.keyvalue().key') k WHERE k #>> '{}' = 'todo_fence|failed')
		FROM todos t LEFT JOIN todo_supervision s ON s.todo_id = t.id WHERE t.id = 'todo_fence'`).
		Scan(&n.execution, &n.lifecycle, &n.startError, &n.waitingKind, &n.waitingOn, &n.ledger, &n.signals); err != nil {
		e.t.Fatal(err)
	}
	var raw []byte
	if err := e.database.QueryRow(e.t.Context(), `SELECT COALESCE((SELECT tasks->0 FROM task_plans
		WHERE state = 'started' AND tasks->0->>'todo_id' = 'todo_fence' ORDER BY created_at DESC LIMIT 1), '{}')`).Scan(&raw); err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &n.task); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// patchTask changes the fence's plan task as a manager that has stopped since left it.
func (e *fenceStarts) patchTask(path, value string) {
	e.t.Helper()
	var n int
	if err := e.database.QueryRow(e.t.Context(), `WITH done AS (UPDATE task_plans SET tasks = jsonb_set(tasks, $1::text[], $2::jsonb)
		WHERE state = 'started' AND tasks->0->>'todo_id' = 'todo_fence' RETURNING 1) SELECT count(*) FROM done`, path, value).Scan(&n); err != nil || n != 1 {
		e.t.Fatalf("change the plan task: %d rows, %v", n, err)
	}
}

func (e *fenceStarts) wantFailed(when string) {
	e.t.Helper()
	waitUntil(e.t, "the failed start "+when, func() bool { n := e.now(); return n.startError != "" && n.task.Error != "" && n.signals == 1 })
	if n := e.now(); n.execution != "start_failed" || n.lifecycle != "open" {
		e.t.Fatalf("failed %s = %+v", when, n)
	}
}

func retryFence(t *testing.T, s *assistant.Service) (string, error) {
	t.Helper()
	return runToolOn(t, s, "server", "main0001", "task_retry", map[string]any{"todo_id": "todo_fence", "reason": "The shop is open again"})
}

func replanFence(t *testing.T, s *assistant.Service) (string, error) {
	t.Helper()
	return runToolOn(t, s, "server", "main0001", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Repaint the fence", "goal": "Repaint the fence", "prompt": "Repaint the fence", "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "why": "repo lives on box", "done_when": []string{"it is green"}, "expect_minutes": 30, "todo_id": "todo_fence"}}})
}

func (e *fenceStarts) wantAgent(s *assistant.Service) {
	e.t.Helper()
	waitUntil(e.t, "the Agent on the fence", func() bool { return fenceAgents(e.t, s) == 1 && e.now().execution == "running" })
	if n := e.now(); n.startError != "" || n.waitingKind != "" || n.waitingOn != "" {
		e.t.Fatalf("started = %+v", n)
	}
}

func TestDispatchEndsAnOlderExternalWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   map[string]any
	}{
		{"todo_id", map[string]any{"todo_id": "todo_fence"}},
		{"continues", map[string]any{"continues": "todo_fence", "continues_why": "Take it up again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s *assistant.Service
			var e *fenceStarts
			e = newFenceStarts(t, true, func() error {
				// The supervision sweep looks at every to-do while the Agent starts: it parks the one that waits.
				if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_paint", map[string]any{"waiting_kind": "external", "waiting_on": "the paint shop"}); code != http.StatusOK {
					t.Errorf("record the wait of the paint = %d: %s", code, out)
				}
				runFence(t, s)
				waitUntil(t, "the sweep to park the paint", func() bool {
					var state string
					err := e.database.QueryRow(t.Context(), `SELECT COALESCE((SELECT state FROM todo_supervision WHERE todo_id = 'todo_paint'), '')`).Scan(&state)
					return err == nil && state == "parked"
				})
				return nil
			})
			s = e.open()
			waitOn(t, s, "todo_fence")
			if n := e.now(); n.execution != "waiting_external" || n.ledger != "parked" {
				t.Fatalf("waiting before the dispatch = %+v", n)
			}
			planOn(t, s, tc.on)
			e.wantAgent(s)
			if n := e.now(); n.ledger == "parked" {
				t.Fatalf("the older wait parked the started task: %+v", n)
			}
		})
	}
}

func TestAFailedStartIsRecordedWhateverTheTodoWaitsOn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		older  bool                                            // a wait recorded before the dispatch
		during func(t *testing.T, s *assistant.Service) func() // while the Agent starts; what it returns runs as the start fails
		after  bool                                            // a wait recorded once the start has failed
	}{
		{name: "no wait"},
		{name: "an older wait", older: true},
		{name: "parked before the start fails", during: func(t *testing.T, s *assistant.Service) func() { waitOn(t, s, "todo_fence"); return nil }},
		{name: "parked as the start fails", during: func(t *testing.T, s *assistant.Service) func() { return func() { waitOn(t, s, "todo_fence") } }},
		{name: "parked after the start failed", after: true},
	} {
		for _, keyed := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: "", false: ", no start key"}[keyed], func(t *testing.T) {
				var s *assistant.Service
				var racing sync.WaitGroup
				e := newFenceStarts(t, keyed, func() error {
					if tc.during != nil {
						if race := tc.during(t, s); race != nil {
							racing.Go(race)
						}
					}
					return refused()
				})
				s = e.open()
				if tc.older {
					waitOn(t, s, "todo_fence")
				}
				planOn(t, s, map[string]any{"todo_id": "todo_fence"})
				e.wantFailed("the first time")
				racing.Wait()
				if tc.after {
					waitOn(t, s, "todo_fence")
				}
				e.wantFailed("after the wait was written")
				if out, err := retryFence(t, s); err != nil {
					t.Fatalf("task_retry after a failed start: %v (%s)", err, out)
				}
				e.wantAgent(s)
			})
		}
	}
}

// The supervisor's message about the failed start goes out once, also when the hub restarts after it.
func TestAFailedStartIsToldToItsSupervisorOnce(t *testing.T) {
	var s *assistant.Service
	e := newFenceStarts(t, true, func() error { waitOn(t, s, "todo_fence"); return refused() })
	told := func() (n int) {
		e.hub.resumeFakeHub.mu.Lock()
		defer e.hub.resumeFakeHub.mu.Unlock()
		for _, m := range e.hub.sends {
			if text, _ := m["text"].(string); m["session_id"] == "main0001" && strings.Contains(text, "todo_fence") {
				n++
			}
		}
		return n
	}
	s = e.open()
	waitOn(t, s, "todo_fence")
	planOn(t, s, map[string]any{"todo_id": "todo_fence"})
	e.wantFailed("while parked")
	runFence(t, s)
	waitSettleUntil(t, "the message to the supervisor", 60*time.Second, func() bool { return told() > 0 })
	waitUntil(t, "the message to be settled", func() bool { return e.now().signals == 0 })
	runFence(t, e.open())
	waitOn(t, s, "todo_paint") // the restarted hub's sweep is over once it has parked this
	if n := e.now(); told() != 1 || n.signals != 0 || n.execution != "start_failed" {
		t.Fatalf("told %d times: %+v", told(), n)
	}
}

// The hub stops while the Agent starts and the to-do is parked, which is also how an earlier build left a start whose
// failure it could not record. The next hub settles it.
func TestARestartSettlesAStartItsParkedTodoHid(t *testing.T) {
	stuck := func(t *testing.T, keyed bool, next ...func() error) *fenceStarts {
		t.Helper()
		var s *assistant.Service
		var e *fenceStarts
		e = newFenceStarts(t, keyed)
		parked := make(chan struct{})
		never := e.neverAnswers()
		e.answers = append([]func() error{func() error { waitOn(t, s, "todo_fence"); close(parked); return never() }}, next...)
		s = e.open()
		planOn(t, s, map[string]any{"todo_id": "todo_fence"})
		<-parked
		if n := e.now(); n.execution != "waiting_external" || n.ledger != "parked" || n.startError != "" || (n.task.Attempt != nil) != keyed {
			t.Fatalf("stopped with the start open = %+v", n)
		}
		return e
	}
	t.Run("the computer refused it", func(t *testing.T) {
		e := stuck(t, true, refused)
		s := e.open()
		runFence(t, s)
		e.waitsForBox()
		s.NodeConnected(t.Context(), "box")
		e.wantFailed("after the restart")
		if out, err := retryFence(t, s); err != nil {
			t.Fatalf("task_retry: %v (%s)", err, out)
		}
		e.wantAgent(s)
	})
	t.Run("the computer has its Agent", func(t *testing.T) {
		e := stuck(t, true)
		s := e.open()
		runFence(t, s)
		e.waitsForBox()
		s.NodeConnected(t.Context(), "box")
		waitUntil(t, "the Agent the start brought up", func() bool { return fenceAgents(t, s) == 1 })
		if n := e.now(); n.startError != "" || n.signals != 0 {
			t.Fatalf("adopted = %+v", n)
		}
	})
	t.Run("the start had no key", func(t *testing.T) {
		e := stuck(t, false)
		s := e.open()
		runFence(t, s)
		e.wantFailed("after the restart")
		if out, err := retryFence(t, s); err != nil {
			t.Fatalf("task_retry: %v (%s)", err, out)
		}
		e.wantAgent(s)
	})
	t.Run("the start had no key and is long past", func(t *testing.T) {
		e := stuck(t, false) // old work is not revived by itself, but a new plan can take it
		var n int
		if err := e.database.QueryRow(t.Context(), `WITH old AS (UPDATE task_plans SET updated_at = now() - interval '3 days' RETURNING 1) SELECT count(*) FROM old`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("age the plan: %d, %v", n, err)
		}
		s := e.open()
		planOn(t, s, map[string]any{"todo_id": "todo_fence"})
		e.wantAgent(s)
	})
	t.Run("the key has expired", func(t *testing.T) {
		e := stuck(t, true)
		old := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))
		e.patchTask("{0,start_attempt,idempotency_key}", `"`+string(old)+`"`)
		runFence(t, e.open())
		e.wantFailed("after the restart")
	})
	t.Run("an earlier restart had put it in line for its computer", func(t *testing.T) {
		e := stuck(t, true, refused)
		e.awayBox(true)
		stop := runFence(t, e.open())
		e.waitsForBox()
		stop()
		e.awayBox(false)
		s := e.open()
		s.NodeConnected(t.Context(), "box")
		e.wantFailed("once its computer is back")
	})
}

// task_retry and task_plan never send the caller to each other: whatever a start left open, one of them takes the
// to-do, or both say that the start is still on its way.
func TestRetryAndReplanNeverBothRefuse(t *testing.T) {
	const both = "task_retry"
	// left is a to-do whose hub stopped as its Agent started, read by the next hub before anything there settles it.
	left := func(t *testing.T, parked bool) (*fenceStarts, *assistant.Service) {
		t.Helper()
		var s *assistant.Service
		e := newFenceStarts(t, true)
		reached, never := make(chan struct{}), e.neverAnswers()
		e.answers = []func() error{func() error {
			if parked {
				waitOn(t, s, "todo_fence")
			}
			close(reached)
			return never()
		}}
		s = e.open()
		planOn(t, s, map[string]any{"todo_id": "todo_fence"})
		<-reached
		return e, s
	}
	retries := func(t *testing.T, e *fenceStarts, s *assistant.Service) {
		t.Helper()
		if out, err := replanFence(t, s); err == nil || !strings.Contains(out, both) {
			t.Fatalf("task_plan over a start with no outcome: %v (%s)", err, out)
		}
		before := e.starts()
		if out, err := retryFence(t, s); err != nil {
			t.Fatalf("task_retry, where task_plan sends the caller: %v (%s)", err, out)
		}
		waitUntil(t, "the Agent on the fence", func() bool { return fenceAgents(t, s) == 1 })
		if e.starts() != before+1 {
			t.Fatalf("%d starts, want one more than %d", e.starts(), before)
		}
	}
	for _, parked := range []bool{false, true} {
		t.Run("on its way"+map[bool]string{true: ", parked"}[parked], func(t *testing.T) {
			e, s := left(t, parked)
			beforeStarts := e.starts()
			beforeAttempt := e.now().task.Attempt
			if beforeAttempt == nil || beforeAttempt.Key == "" {
				t.Fatalf("the persisted start attempt key is empty: %+v", e.now().task)
			}
			beforePlans := savedPlanIDs(t, s)
			joined := func(out string, err error) string {
				if err != nil {
					return out + "\n" + err.Error()
				}
				return out
			}
			if out, err := retryFence(t, s); err == nil {
				t.Fatalf("task_retry while the Agent starts: %s", out)
			} else if got := joined(out, err); !strings.Contains(got, "task todo_fence did not fail to start: "+startfailure.StartingAgain) {
				t.Errorf("task_retry = %q, want the task id and the full StartingAgain reason", got)
			} else if strings.Contains(got, "task_plan") || strings.Contains(got, "replan") {
				t.Errorf("task_retry must not send the caller to task_plan: %q", got)
			}
			if out, err := replanFence(t, s); err == nil {
				t.Fatalf("task_plan while the Agent starts: %s", out)
			} else if got := joined(out, err); !strings.Contains(got, "todo_id todo_fence cannot be used") ||
				!strings.Contains(got, "another plan is starting an agent on it") {
				t.Errorf("task_plan = %q, want NotReusable with the another-plan reason and todo id", got)
			} else if strings.Contains(got, startfailure.StartingAgain) || strings.Contains(got, "task_retry") {
				t.Errorf("task_plan must name the plan reservation and not refer to task_retry: %q", got)
			}
			if e.starts() != beforeStarts {
				t.Fatalf("a refused retry/replan started %d agents, before %d", e.starts(), beforeStarts)
			}
			afterAttempt := e.now().task.Attempt
			if afterAttempt == nil || afterAttempt.Key != beforeAttempt.Key {
				t.Fatalf("the start key changed from %q to %q after both refusals", beforeAttempt.Key, afterAttempt)
			}
			if ids := savedPlanIDs(t, s); len(ids) != len(beforePlans) {
				t.Fatalf("refused task_plan saved plans %v, before %v", ids, beforePlans)
			}
		})
		t.Run("nothing runs for it any more"+map[bool]string{true: ", parked"}[parked], func(t *testing.T) {
			e, _ := left(t, parked)
			key := e.now().task.Attempt.Key
			s := e.open()
			retries(t, e, s)
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.key != key {
				t.Fatalf("started again under key %q, want the same start's %q", e.key, key)
			}
		})
	}
	for _, tc := range []struct {
		name           string
		saved, dropped bool
	}{
		{"prerequisite dropped after approval", true, true},
		{"prerequisite still required", true, false},
		{"prerequisite added since the start", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := left(t, false)
			if tc.saved {
				e.patchTask("{0,request_gate}", `"todo_request"`)
			}
			now := time.Now().UTC()
			root := db.TodoRow{ID: "todo_request", Title: "Paint the yard", Origin: "main0001",
				RequireAcceptedAfter: true, CreatedAt: now, UpdatedAt: now}
			if err := e.database.CreateTodo(t.Context(), root); err != nil {
				t.Fatal(err)
			}
			s := e.open()
			edit := func(id string, patch map[string]any) {
				t.Helper()
				if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+id, patch); code != http.StatusOK {
					t.Fatalf("edit %s = %d: %s", id, code, out)
				}
			}
			edit("todo_paint", map[string]any{"part_of": "todo_request"})
			edit("todo_fence", map[string]any{"part_of": "todo_request", "after": []string{"todo_paint"}})
			if tc.dropped {
				edit("todo_fence", map[string]any{"after": []string{}})
			}
			want := i18n.Err("assistant-tasks.request_new_plan").Error()
			if out, err := retryFence(t, s); err == nil || out != want {
				t.Fatalf("task_retry = %q, %v, want refusal %q", out, err, want)
			}
			out, err := replanFence(t, s)
			if err != nil {
				t.Fatalf("task_plan where task_retry sends the caller: %v (%s)", err, out)
			}
			if !tc.dropped && (cleanupPlanID.FindString(out) == "" || e.starts() != 1) {
				t.Fatalf("want a plan awaiting approval, got %q and %d starts", out, e.starts())
			}
		})
	}
	t.Run("closed and reopened meanwhile", func(t *testing.T) {
		e, _ := left(t, false)
		s := e.open()
		for _, done := range []bool{true, false} {
			if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"done": done}); code != http.StatusOK {
				t.Fatalf("done %v = %d: %s", done, code, out)
			}
		}
		retries(t, e, s)
	})
	t.Run("in line for its computer", func(t *testing.T) {
		e, _ := left(t, true)
		e.awayBox(true)
		stop := runFence(t, e.open())
		e.waitsForBox()
		stop()
		e.awayBox(false)
		retries(t, e, e.open())
	})
	t.Run("failed with its key kept after the last retry", func(t *testing.T) {
		unknown := &rpc.Error{Code: proto.CodeAgyStartTimeout, Message: "No answer in time.", Data: json.RawMessage(`{"delivered":"none"}`)}
		e := newFenceStarts(t, true, func() error { return unknown })
		s := e.open()
		planOn(t, s, map[string]any{"todo_id": "todo_fence"})
		e.wantFailed("with no answer")
		if e.now().task.Attempt == nil {
			t.Fatal("the start's key was dropped")
		}
		e.patchTask("{0,start}", `{"state":"failed","attempt":3,"by":"assistant"}`)
		retries(t, e, e.open())
	})
	t.Run("failed for good after the last retry", func(t *testing.T) {
		e := newFenceStarts(t, true, refused)
		s := e.open()
		planOn(t, s, map[string]any{"todo_id": "todo_fence"})
		e.wantFailed("for good")
		e.patchTask("{0,start}", `{"state":"failed","attempt":3,"by":"assistant"}`)
		s = e.open()
		if out, err := retryFence(t, s); err == nil || !strings.Contains(out, "3 times") {
			t.Fatalf("a fourth retry: %v (%s)", err, out)
		}
		if out, err := replanFence(t, s); err != nil {
			t.Fatalf("task_plan once the retries are used: %v (%s)", err, out)
		}
	})
	for _, attempt := range []string{"1", "3"} {
		t.Run("marked by a retry its hub did not make, attempt "+attempt, func(t *testing.T) {
			e := newFenceStarts(t, true, refused)
			s := e.open()
			planOn(t, s, map[string]any{"todo_id": "todo_fence"})
			e.wantFailed("for good")
			e.patchTask("{0,start}", `{"state":"remedying","attempt":`+attempt+`,"by":"assistant"}`)
			s = e.open()
			if out, err := replanFence(t, s); (err != nil) != (attempt == "1") {
				t.Fatalf("task_plan: %v (%s)", err, out)
			}
			if out, err := retryFence(t, s); (err == nil) != (attempt == "1") {
				t.Fatalf("task_retry: %v (%s)", err, out)
			} else if err == nil {
				e.wantAgent(s)
			}
		})
	}
}

// passTheLine has the hub look at the starts in line, as it does whenever a gate opens.
func passTheLine(t *testing.T, s *assistant.Service) {
	t.Helper()
	code, out := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/tasks/todo_paint/gates", map[string]any{"kind": "manual_wait", "target": "the paint is dry"})
	var made struct {
		Gate struct {
			ID string `json:"id"`
		} `json:"gate"`
	}
	if code != http.StatusOK && code != http.StatusCreated || json.Unmarshal(out, &made) != nil || made.Gate.ID == "" {
		t.Fatalf("add a gate = %d: %s", code, out)
	}
	if code, out := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/tasks/todo_paint/gates/"+made.Gate.ID+"/satisfy", nil); code != http.StatusOK {
		t.Fatalf("open the gate = %d: %s", code, out)
	}
}

// A start still in line is held by a wait recorded since, and goes ahead once the wait is over; its failure is then
// recorded as any other.
func TestAWaitRecordedAfterTheDispatchHoldsAStartInLine(t *testing.T) {
	for _, keyed := range []bool{true, false} {
		t.Run(map[bool]string{true: "with a start key", false: "without"}[keyed], func(t *testing.T) {
			e := newFenceStarts(t, keyed, refused)
			s := e.open()
			if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"after": []string{"todo_paint"}}); code != http.StatusOK {
				t.Fatalf("link the fence to the paint = %d: %s", code, out)
			}
			planOn(t, s, map[string]any{"todo_id": "todo_fence"})
			if n := e.now(); n.execution != "queued" || n.task.Queue == nil {
				t.Fatalf("in line = %+v", n)
			}
			if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"after": []string{}}); code != http.StatusOK {
				t.Fatalf("unlink = %d: %s", code, out)
			}
			waitOn(t, s, "todo_fence")
			if n := e.now(); n.execution != "waiting_external" || n.ledger != "parked" || n.waitingOn == "" {
				t.Fatalf("a wait recorded after the dispatch does not park the to-do: %+v", n)
			}
			if out, err := runToolOn(t, s, "server", "main0001", "todo_update", map[string]any{"id": "todo_fence", "waiting_kind": ""}); err != nil {
				t.Fatalf("end the wait: %v (%s)", err, out)
			}
			passTheLine(t, s)
			e.wantFailed("once its turn came")
		})
	}
}

// A start that waited in line past its limit is a failed start, also when its to-do was parked meanwhile.
func TestAStartThatOutwaitedItsLineFailsWhileParked(t *testing.T) {
	e := newFenceStarts(t, true)
	s := e.open()
	if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"after": []string{"todo_paint"}}); code != http.StatusOK {
		t.Fatalf("link the fence to the paint = %d: %s", code, out)
	}
	planOn(t, s, map[string]any{"todo_id": "todo_fence"})
	if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"after": []string{}}); code != http.StatusOK {
		t.Fatalf("unlink = %d: %s", code, out)
	}
	waitOn(t, s, "todo_fence")
	long := time.Now().UTC().Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	e.patchTask("{0,queue}", `{"reason":"every slot was taken","key":"assistant-tasks.runtime_busy_queued","attempt":9,"queued_at":"`+long+`","next_at":"`+long+`"}`)
	if n := e.now(); n.execution != "waiting_external" || n.ledger != "parked" {
		t.Fatalf("parked in line = %+v", n)
	}
	passTheLine(t, s)
	e.wantFailed("after waiting too long")
	if e.starts() != 0 {
		t.Fatalf("%d starts of a task that never had its turn", e.starts())
	}
}

// What the owner decided while the Agent was starting stands: a start that fails then is no news.
func TestAStartThatFailsOnAClosedTodoChangesNothing(t *testing.T) {
	for name, end := range map[string]struct{ method, path, doneBy string }{
		"done":      {http.MethodPatch, "/api/v1/todos/todo_fence", ""},
		"cancelled": {http.MethodPost, "/api/v1/tasks/todo_fence/cancel", db.DoneByCancelled},
	} {
		t.Run(name, func(t *testing.T) {
			var s *assistant.Service
			failed := make(chan struct{})
			e := newFenceStarts(t, true, func() error {
				defer close(failed)
				waitOn(t, s, "todo_fence")
				body := map[string]any{"done": true}
				if end.doneBy != "" {
					body = map[string]any{"reason": "no longer needed"}
				}
				if code, out := resumeHTTPJSON(t, s, end.method, end.path, body); code != http.StatusOK {
					t.Errorf("end the fence = %d: %s", code, out)
				}
				return refused()
			})
			s = e.open()
			planOn(t, s, map[string]any{"todo_id": "todo_fence"})
			<-failed
			s.Close() // the start's outcome is dealt with
			row, err := e.database.GetTodo(t.Context(), "todo_fence")
			if err != nil || row.DoneAt == nil || row.StartError != "" || row.DoneBy != end.doneBy {
				t.Fatalf("closed by the owner = %+v, %v", row, err)
			}
			if n := e.now(); n.signals != 0 || n.execution != "idle" {
				t.Fatalf("closed by the owner = %+v", n)
			}
		})
	}
}
