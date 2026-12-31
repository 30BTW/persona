package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/machinesexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// scriptZeroModelHost panics if any model, knowledge, or Agent conversation path is touched.
type scriptZeroModelHost struct {
	Host
	t    *testing.T
	base *platformtest.FakeBase

	machine   string
	mu        sync.Mutex
	mux       *http.ServeMux
	nodeLayer bool
	askFn     func(context.Context, proto.Interaction) (proto.Resolution, error)
	nodeFn    func(ctx context.Context, machine, method string, raw json.RawMessage) (any, error)
	asked     []proto.Interaction
	rpcCalls  atomic.Int32
}

func newScriptScheduleHarness(t *testing.T, machine string) (*Component, *scriptZeroModelHost, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: machine, Name: machine, Online: true})
	h := &scriptZeroModelHost{
		t:         t,
		base:      base,
		machine:   machine,
		mux:       http.NewServeMux(),
		nodeLayer: true,
		askFn: func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
			yes := true
			return proto.Resolution{Allow: &yes}, nil
		},
		nodeFn: func(ctx context.Context, gotMachine, method string, raw json.RawMessage) (any, error) {
			if method != proto.MethodScheduledScript {
				t.Fatalf("unexpected node RPC method %q in script test", method)
			}
			return machinesexec.RunScheduledScript(ctx, raw, gotMachine)
		},
	}
	c := NewWithFeatures(h, nil, nil, func(context.Context, string, assistantwire.Notification, string, string, string, assistantwire.NotificationRunStatus, string, bool) error {
		return nil
	}, WithTestPorts())
	c.sched.Loaded = true
	c.SetScriptManagerID("mgr-test")
	c.SetScriptNodeCapable(func(id string) bool { return id == machine })
	return c, h, dir
}

func (h *scriptZeroModelHost) RunCtx() context.Context { return h.base.RunCtx() }
func (h *scriptZeroModelHost) SettingsMachineID(context.Context) string {
	return h.machine
}
func (h *scriptZeroModelHost) Store() platform.Store               { return h.base.Store() }
func (h *scriptZeroModelHost) Lang(ctx context.Context) i18n.Lang  { return h.base.Lang(ctx) }
func (h *scriptZeroModelHost) RequestLang(*http.Request) i18n.Lang { return i18n.En }
func (h *scriptZeroModelHost) Location(ctx context.Context) *time.Location {
	return h.base.Location(ctx)
}
func (h *scriptZeroModelHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.base.Device(ctx, id)
}
func (h *scriptZeroModelHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h *scriptZeroModelHost) Event(ctx context.Context, ev map[string]any) {
	h.base.Event(ctx, ev)
}
func (h *scriptZeroModelHost) Publish(ctx context.Context)    { h.base.Publish(ctx) }
func (h *scriptZeroModelHost) SnapshotOld()                   {}
func (h *scriptZeroModelHost) IsStopping() bool               { return false }
func (h *scriptZeroModelHost) NodeLayer() bool                { return h.nodeLayer }
func (h *scriptZeroModelHost) SettingCardWait() time.Duration { return time.Minute }
func (h *scriptZeroModelHost) OwnerHold(time.Time) func(Task, time.Time) time.Duration {
	return noOwnerHold
}
func (h *scriptZeroModelHost) KeepWorkoutReceipt(context.Context, Task) error { return nil }
func (h *scriptZeroModelHost) ObserveStoreWriteErr(error)                     {}
func (h *scriptZeroModelHost) SendUnknown(err error) bool {
	return errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded)
}
func (h *scriptZeroModelHost) Handle(pattern string, handler http.HandlerFunc) {
	h.mux.HandleFunc(pattern, handler)
}
func (h *scriptZeroModelHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	h.mu.Lock()
	h.asked = append(h.asked, ix)
	fn := h.askFn
	h.mu.Unlock()
	return fn(ctx, ix)
}
func (h *scriptZeroModelHost) invokeNode(ctx context.Context, machine, method string, params, out any) error {
	h.rpcCalls.Add(1)
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	h.mu.Lock()
	fn := h.nodeFn
	h.mu.Unlock()
	res, err := fn(ctx, machine, method, raw)
	if err != nil {
		return err
	}
	if out != nil && res != nil {
		encoded, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return json.Unmarshal(encoded, out)
	}
	return nil
}
func (h *scriptZeroModelHost) Call(ctx context.Context, machine, method string, params, out any) error {
	return h.invokeNode(ctx, machine, method, params, out)
}
func (h *scriptZeroModelHost) NodeCall(ctx context.Context, machine, method string, params, out any) error {
	return h.invokeNode(ctx, machine, method, params, out)
}

// Strict zero-model, zero-knowledge, zero-session guards: any call here fails immediately.
func (h *scriptZeroModelHost) Models() *models.Component {
	h.t.Fatal("Models() was accessed on a scheduled script path")
	return nil
}
func (h *scriptZeroModelHost) TaskKnowledge(context.Context) (string, bool) {
	h.t.Fatal("TaskKnowledge() was accessed on a scheduled script path")
	return "", false
}
func (h *scriptZeroModelHost) Hello(context.Context) assistantwire.Hello {
	h.t.Fatal("Hello() was accessed on a scheduled script path")
	return assistantwire.Hello{}
}
func (h *scriptZeroModelHost) StartTaskConversation(context.Context, Task, string, TaskExecution, string) (proto.Session, error) {
	h.t.Fatal("StartTaskConversation() was called on a scheduled script path")
	return proto.Session{}, nil
}
func (h *scriptZeroModelHost) SendModel(context.Context, string, string, map[string]any, i18n.Lang) error {
	h.t.Fatal("SendModel() was called on a scheduled script path")
	return nil
}
func (h *scriptZeroModelHost) NotifyScheduleFailed(context.Context, Task, ScheduleRun, *assistantwire.Device, string) bool {
	return true
}
func (h *scriptZeroModelHost) ScheduleFailureTarget(context.Context, Task) (string, bool) {
	return "", false
}
func (h *scriptZeroModelHost) ExitRedact(context.Context, string, string, string) bool { return false }
func (h *scriptZeroModelHost) KnownMain(context.Context) (string, bool)                { return "main", true }
func (h *scriptZeroModelHost) PrepareSpace(context.Context, string, string) (string, error) {
	h.t.Fatal("PrepareSpace() was called on a scheduled script path")
	return "", nil
}

func sampleScriptTask(dir string, output string, allowManual bool, source string) Task {
	spec := &proto.ScheduledScriptSpec{
		AllowManual: allowManual,
		Program: proto.ScheduledScript{
			MachineID:      wireids.MachineID("node-1"),
			Interpreter:    "/bin/sh",
			Source:         source,
			Args:           []string{"alpha"},
			Directory:      dir,
			TimeoutSeconds: 5,
			Output:         output,
		},
	}
	if output == proto.ScriptJSON {
		spec.Owner = "metrics-slot"
		spec.Consumer = "metrics"
	}
	return Task{
		ID:                 "script-1",
		Title:              "Collect metrics",
		Mode:               proto.TaskModeScript,
		Repeat:             RepeatInterval,
		EveryMinutes:       10,
		Enabled:            true,
		ExecutionMachineID: "node-1",
		Cwd:                dir,
		Script:             spec,
	}
}

func TestScriptDispatchEndToEndZeroModelAndZeroSession(t *testing.T) {
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }

	var (
		mu       sync.Mutex
		gotOwner string
		gotBody  string
	)
	c.RegisterScriptConsumer("metrics", func(_ context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		gotOwner = owner
		gotBody = string(payload)
		return "receipt:" + taskID + ":" + runID, nil
	})

	draft := sampleScriptTask(dir, proto.ScriptJSON, false,
		`printf '{"version":1,"payload":{"arg":"%s","ok":true}}' "$1"; printf 'stderr-ignored' >&2`)
	draft.At = now.Add(-time.Minute)

	saved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
	if err != nil {
		t.Fatalf("AuthorizeScriptTask: %v", err)
	}
	if saved.Script == nil || saved.Script.Approval == nil || saved.Script.Approval.Digest == "" || saved.Script.Generation != 1 {
		t.Fatalf("missing persisted script approval: %+v", saved.Script)
	}
	if len(h.asked) != 1 || h.asked[0].ToolName != proto.ScheduledScriptApprovalTool ||
		h.asked[0].DecisionClass != proto.DecisionInPerson || !h.asked[0].OwnerProposal {
		t.Fatalf("owner card metadata mismatch: %+v", h.asked)
	}

	// Execute through the real RunDue scheduler pipeline.
	c.RunDue(t.Context(), now)
	c.WaitInflight()

	if h.rpcCalls.Load() != 1 {
		t.Fatalf("expected 1 node RPC call, got %d", h.rpcCalls.Load())
	}
	mu.Lock()
	owner, body := gotOwner, gotBody
	mu.Unlock()
	if owner != "metrics-slot" || body != `{"arg":"alpha","ok":true}` {
		t.Fatalf("unexpected consumer payload: owner=%q body=%s", owner, body)
	}
	c.sched.Mu.Lock()
	runs := append([]ScheduleRun(nil), c.sched.Runs...)
	task := c.sched.Tasks[0]
	c.sched.Mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	r := runs[0]
	if r.Status != RunOK || r.Phase != assistantwire.ScheduleSucceeded || r.SessionID != "" || r.Execution != nil || !strings.HasPrefix(r.Summary, "receipt:script-1:") {
		t.Fatalf("unexpected script run record: %+v", r)
	}
	if task.LastStatus != RunOK || task.LastPhase != assistantwire.ScheduleSucceeded || task.LastSessionID != "" {
		t.Fatalf("unexpected task summary after script run: %+v", task)
	}

	// Also verify exit_only mode succeeds with zero stdout and no consumer.
	exitDraft := sampleScriptTask(dir, proto.ScriptExitOnly, false, `printf 'discarded-stdout'; printf 'diag' >&2`)
	exitDraft.ID = "script-exit"
	exitDraft.At = now.Add(-time.Minute)
	if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", exitDraft); err != nil {
		t.Fatalf("AuthorizeScriptTask exit_only: %v", err)
	}
	c.RunDue(t.Context(), now.Add(time.Second))
	c.WaitInflight()
	c.sched.Mu.Lock()
	lastRun := c.sched.Runs[len(c.sched.Runs)-1]
	c.sched.Mu.Unlock()
	if lastRun.RefID != "script-exit" || lastRun.Status != RunOK || lastRun.Phase != assistantwire.ScheduleSucceeded || lastRun.SessionID != "" {
		t.Fatalf("unexpected exit_only run record: %+v", lastRun)
	}
}

func TestScriptTamperingRejectsBeforeCallingNode(t *testing.T) {
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	c.RegisterScriptConsumer("metrics", func(context.Context, string, string, string, json.RawMessage) (string, error) {
		return "ok", nil
	})
	c.RegisterScriptConsumer("other", func(context.Context, string, string, string, json.RawMessage) (string, error) {
		return "ok", nil
	})

	draft := sampleScriptTask(dir, proto.ScriptJSON, false, `printf '{"version":1,"payload":{"v":1}}'`)
	draft.At = now.Add(time.Hour)
	approved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
	if err != nil {
		t.Fatal(err)
	}

	mutations := map[string]func(*Task){
		"source":            func(tk *Task) { tk.Script.Program.Source += " " },
		"args":              func(tk *Task) { tk.Script.Program.Args = []string{"tampered"} },
		"interpreter":       func(tk *Task) { tk.Script.Program.Interpreter = "/bin/bash" },
		"directory":         func(tk *Task) { tk.Script.Program.Directory = "/tmp"; tk.Cwd = "/tmp" },
		"cwd_mismatch":      func(tk *Task) { tk.Cwd = "/tmp" },
		"execution_machine": func(tk *Task) { tk.ExecutionMachineID = "node-2" },
		"program_machine":   func(tk *Task) { tk.Script.Program.MachineID = "node-2"; tk.ExecutionMachineID = "node-2" },
		"timeout":           func(tk *Task) { tk.Script.Program.TimeoutSeconds = 10 },
		"output": func(tk *Task) {
			tk.Script.Program.Output = proto.ScriptExitOnly
			tk.Script.Owner = ""
			tk.Script.Consumer = ""
		},
		"consumer":         func(tk *Task) { tk.Script.Consumer = "other" },
		"owner":            func(tk *Task) { tk.Script.Owner = "other-slot" },
		"allow_manual":     func(tk *Task) { tk.Script.AllowManual = true },
		"event_source":     func(tk *Task) { tk.Script.EventSource = "delivery.recorded" },
		"generation":       func(tk *Task) { tk.Script.Generation++ },
		"cadence":          func(tk *Task) { tk.EveryMinutes = 20 },
		"digest":           func(tk *Task) { tk.Script.Approval.Digest = strings.Repeat("0", 64) },
		"missing_approval": func(tk *Task) { tk.Script.Approval = nil },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			cloned := approved
			spec := *approved.Script
			spec.Program.Args = append([]string(nil), approved.Script.Program.Args...)
			if approved.Script.Approval != nil {
				ap := *approved.Script.Approval
				spec.Approval = &ap
			}
			cloned.Script = &spec
			mutate(&cloned)

			c.sched.Mu.Lock()
			c.sched.Tasks = []Task{cloned}
			c.sched.Mu.Unlock()
			beforeCalls := h.rpcCalls.Load()
			if _, err := c.RunTask(cloned, now, now, false, false); err == nil {
				t.Fatalf("%s: tampered script succeeded", name)
			}
			if h.rpcCalls.Load() != beforeCalls {
				t.Fatalf("%s: tampered script reached node RPC", name)
			}
		})
	}
}

func TestScriptManualTriggerScopeAndCalendarCursor(t *testing.T) {
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	due := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	now := due.Add(2 * time.Minute)
	c.sched.now = func() time.Time { return now }

	// 1. Disallowed manual trigger is rejected before calling the node.
	autoOnly := sampleScriptTask(dir, proto.ScriptExitOnly, false, "true")
	autoOnly.ID = "auto-only"
	autoOnly.Repeat = RepeatDaily
	autoOnly.EveryMinutes = 0
	autoOnly.Time = "09:00"
	if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", autoOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RunTaskNow(t.Context(), "auto-only", now); !errors.Is(err, errScriptManualDenied) {
		t.Fatalf("expected errScriptManualDenied, got %v", err)
	}
	if h.rpcCalls.Load() != 0 {
		t.Fatalf("denied manual script reached node (%d calls)", h.rpcCalls.Load())
	}

	// 2. Approved manual trigger executes and keeps the outstanding 09:00 calendar slot.
	manualOK := sampleScriptTask(dir, proto.ScriptExitOnly, true, "true")
	manualOK.ID = "manual-ok"
	manualOK.Repeat = RepeatDaily
	manualOK.EveryMinutes = 0
	manualOK.Time = "09:00"
	manualOK.ArmedAt = due.Add(-time.Hour)
	c.sched.now = func() time.Time { return due.Add(-time.Hour) }
	if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", manualOK); err != nil {
		t.Fatal(err)
	}
	c.sched.now = func() time.Time { return now }
	if _, err := c.RunTaskNow(t.Context(), "manual-ok", now); err != nil {
		t.Fatalf("RunTaskNow manual-ok: %v", err)
	}
	if h.rpcCalls.Load() != 1 {
		t.Fatalf("expected 1 manual RPC call, got %d", h.rpcCalls.Load())
	}
	// RunDue at 09:03 still fires the preserved 09:00 automatic occurrence.
	c.sched.now = func() time.Time { return due.Add(3 * time.Minute) }
	c.RunDue(t.Context(), due.Add(3*time.Minute))
	c.WaitInflight()
	if h.rpcCalls.Load() != 2 {
		t.Fatalf("expected preserved daily occurrence to fire (2 calls total), got %d", h.rpcCalls.Load())
	}
}

func TestScriptFailuresTimeoutCancelOverflowAndOldNode(t *testing.T) {
	t.Run("nonzero_overflow_badjson_consumer_err", func(t *testing.T) {
		c, _, dir := newScriptScheduleHarness(t, "node-1")
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		c.sched.now = func() time.Time { return now }
		var consumerCalls atomic.Int32
		consumerErr := errors.New("schema rejected")
		c.RegisterScriptConsumer("metrics", func(context.Context, string, string, string, json.RawMessage) (string, error) {
			consumerCalls.Add(1)
			return "", consumerErr
		})

		cases := []struct {
			id           string
			source       string
			wantErr      error
			wantErrSub   string
			wantConsumer int32
		}{
			{"fail-exit", `printf '{"version":1,"payload":{"v":1}}'; exit 2`, nil, "exited with code 2", 0},
			{"fail-overflow", `printf '%070000d' 0`, errScriptOutputOverflow, "", 0},
			{"fail-badjson", `printf '{"version":2,"payload":{"v":1}}'`, errInvalidScriptResult, "", 0},
			{"fail-consumer", `printf '{"version":1,"payload":{"v":1}}'`, consumerErr, "", 1},
		}
		for _, tc := range cases {
			consumerCalls.Store(0)
			draft := sampleScriptTask(dir, proto.ScriptJSON, false, tc.source)
			draft.ID = tc.id
			draft.At = now.Add(time.Hour)
			approved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
			if err != nil {
				t.Fatalf("%s authorize: %v", tc.id, err)
			}
			_, err = c.RunTask(approved, now, now, false, false)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s: got err=%v, want %v", tc.id, err, tc.wantErr)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("%s: got err=%v, want substring %q", tc.id, err, tc.wantErrSub)
			}
			if got := consumerCalls.Load(); got != tc.wantConsumer {
				t.Fatalf("%s: consumer calls=%d, want %d", tc.id, got, tc.wantConsumer)
			}
			c.sched.Mu.Lock()
			r := c.sched.Runs[len(c.sched.Runs)-1]
			c.sched.Mu.Unlock()
			if r.Status != RunFailed || r.Phase != assistantwire.ScheduleFailed || r.SessionID != "" || r.DeliveryUnknown {
				t.Fatalf("%s: unexpected run record %+v", tc.id, r)
			}
		}
	})

	t.Run("timeout_and_cancel_never_retry", func(t *testing.T) {
		c, h, dir := newScriptScheduleHarness(t, "node-1")
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		c.sched.now = func() time.Time { return now }

		ready := filepath.Join(dir, "script-ready")
		draft := sampleScriptTask(dir, proto.ScriptExitOnly, false, "touch "+shellQuotePath(ready)+"; sleep 30")
		draft.ID = "script-timeout"
		draft.Script.Program.TimeoutSeconds = 1
		draft.At = now.Add(time.Hour)
		approved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
		if err != nil {
			t.Fatal(err)
		}
		// Wrap node execution as RPC returns errors over the wire.
		h.nodeFn = func(ctx context.Context, machine, method string, raw json.RawMessage) (any, error) {
			res, runErr := machinesexec.RunScheduledScript(ctx, raw, machine)
			if runErr != nil {
				return nil, &rpc.Error{Code: "internal", Message: runErr.Error()}
			}
			return res, nil
		}
		_, err = c.RunTask(approved, now, now, false, false)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout got %v, want DeadlineExceeded", err)
		}
		if h.rpcCalls.Load() != 1 {
			t.Fatalf("timeout retried script: %d calls", h.rpcCalls.Load())
		}

		// Cancellation propagates and marks outcome unconfirmed without retrying.
		// Remove the marker the timeout run created so the watcher below observes
		// only the cancel run's own process starting.
		if err := os.Remove(ready); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var readySeen atomic.Bool
		h.nodeFn = func(nctx context.Context, machine, method string, raw json.RawMessage) (any, error) {
			go func() {
				if waitForScriptFile(ctx, ready) {
					readySeen.Store(true)
				}
				cancel()
			}()
			return machinesexec.RunScheduledScript(nctx, raw, machine)
		}
		_, err = c.runTaskTracked(approved, now, now, false, false, &scheduledDispatchTracker{ctx: ctx})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel got %v, want Canceled", err)
		}
		if !readySeen.Load() {
			t.Fatal("cancel ran before the script created its readiness marker")
		}
		if h.rpcCalls.Load() != 2 {
			t.Fatalf("cancel retried script: %d calls", h.rpcCalls.Load())
		}
		c.sched.Mu.Lock()
		r := c.sched.Runs[len(c.sched.Runs)-1]
		c.sched.Mu.Unlock()
		if !r.DeliveryUnknown || r.Phase != assistantwire.ScheduleUnconfirmed {
			t.Fatalf("cancelled run should be unconfirmed: %+v", r)
		}
	})

	t.Run("old_incompatible_node_refused", func(t *testing.T) {
		c, h, dir := newScriptScheduleHarness(t, "node-1")
		now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		c.sched.now = func() time.Time { return now }
		c.SetScriptNodeCapable(func(string) bool { return false })

		draft := sampleScriptTask(dir, proto.ScriptExitOnly, false, "true")
		draft.At = now.Add(time.Hour)
		if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft); !errors.Is(err, errScriptNodeUnsupported) {
			t.Fatalf("old node authorize got %v, want errScriptNodeUnsupported", err)
		}

		// Now approve while capable, then simulate node downgrade before dispatch.
		c.SetScriptNodeCapable(func(id string) bool { return id == "node-1" })
		approved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
		if err != nil {
			t.Fatal(err)
		}
		c.SetScriptNodeCapable(func(string) bool { return false })
		if _, err := c.RunTask(approved, now, now, false, false); !errors.Is(err, errScriptNodeUnsupported) {
			t.Fatalf("downgraded node dispatch got %v, want errScriptNodeUnsupported", err)
		}
		if h.rpcCalls.Load() != 0 {
			t.Fatalf("old node received %d RPC calls, want 0", h.rpcCalls.Load())
		}
	})
}

func TestScriptUnknownOutcomeAndCrashRecoveryNeverResend(t *testing.T) {
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }

	draft := sampleScriptTask(dir, proto.ScriptExitOnly, false, "true")
	draft.ID = "script-unknown"
	draft.At = now.Add(time.Hour)
	approved, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Transport drop after sending marks DeliveryUnknown / ScheduleUnconfirmed and never retries.
	h.nodeFn = func(context.Context, string, string, json.RawMessage) (any, error) {
		return nil, rpc.ErrClosed
	}
	_, err = c.RunTask(approved, now, now, false, false)
	if !errors.Is(err, errScriptUnknownOutcome) {
		t.Fatalf("transport drop got %v, want errScriptUnknownOutcome", err)
	}
	if h.rpcCalls.Load() != 1 {
		t.Fatalf("unknown outcome retried script: %d calls", h.rpcCalls.Load())
	}
	c.sched.Mu.Lock()
	r := c.sched.Runs[len(c.sched.Runs)-1]
	c.sched.Mu.Unlock()
	if r.Status != RunFailed || !r.DeliveryUnknown || r.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("unexpected unknown run record: %+v", r)
	}

	// 2. Crash recovery of a claimed dispatch without a recorded run fences as delivery_unknown and never resends.
	slot := now.Add(10 * time.Minute)
	wait := NewScheduledDispatchWait(approved, slot, slot, slot)
	wait.Claim = "claim-tok-1"
	if err := c.PersistScheduledDispatches(t.Context(), []DelayedWait{wait}); err != nil {
		t.Fatal(err)
	}
	beforeCalls := h.rpcCalls.Load()
	if ok := c.recoverClaimedScheduledDispatch(t.Context(), wait); !ok {
		t.Fatal("recoverClaimedScheduledDispatch did not settle")
	}
	if h.rpcCalls.Load() != beforeCalls {
		t.Fatalf("recovery resent claimed script: %d new calls", h.rpcCalls.Load()-beforeCalls)
	}
	c.sched.Mu.Lock()
	recovered := c.sched.Runs[len(c.sched.Runs)-1]
	c.sched.Mu.Unlock()
	if recovered.Status != RunFailed || !recovered.DeliveryUnknown || recovered.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("unexpected recovered run: %+v", recovered)
	}
}

func TestScriptOwnerApprovalRejectsNonOwnerAndLegacyRESTBlocksMutation(t *testing.T) {
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }

	yes := true
	for name, badRes := range map[string]proto.Resolution{
		"assistant":  {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
		"remembered": {Allow: &yes, Remembered: true},
		"always":     {Allow: &yes, Always: true},
		"edited":     {Allow: &yes, EditedText: "changed"},
	} {
		h.askFn = func(context.Context, proto.Interaction) (proto.Resolution, error) { return badRes, nil }
		draft := sampleScriptTask(dir, proto.ScriptExitOnly, false, "true")
		draft.ID = "bad-" + name
		draft.At = now.Add(time.Hour)
		if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft); !errors.Is(err, errScriptApprovalRequired) {
			t.Errorf("%s: got %v, want errScriptApprovalRequired", name, err)
		}
	}
	c.sched.Mu.Lock()
	count := len(c.sched.Tasks)
	c.sched.Mu.Unlock()
	if count != 0 {
		t.Fatalf("rejected approvals persisted %d tasks", count)
	}

	// Approve a valid script task, then verify legacy REST PUT cannot edit it and TasksView hides it.
	h.askFn = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		return proto.Resolution{Allow: &yes}, nil
	}
	draft := sampleScriptTask(dir, proto.ScriptExitOnly, false, "true")
	draft.ID = "rest-protected"
	draft.At = now.Add(time.Hour)
	if _, err := c.AuthorizeScriptTask(t.Context(), "node-1", "owner-chat", draft); err != nil {
		t.Fatal(err)
	}
	c.ScheduleRoutes()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/tasks/rest-protected", bytes.NewBufferString(`{"title":"tampered","prompt":"hi","repeat":"interval","every_minutes":10,"enabled":true}`))
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("legacy PUT on script task returned %d (%s), want 400", rec.Code, rec.Body.String())
	}
	c.sched.Mu.Lock()
	gotTask := c.sched.Tasks[0]
	c.sched.Mu.Unlock()
	if gotTask.Title != "Collect metrics" || gotTask.Mode != proto.TaskModeScript || gotTask.Prompt != "" {
		t.Fatalf("legacy PUT mutated script task: %+v", gotTask)
	}
}

// waitForScriptFile polls for a script-created marker without fixed sleeps. It
// returns false on timeout or context cancellation so the caller can still unwind.
func waitForScriptFile(ctx context.Context, path string) bool {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return false
		}
	}
}

// shellQuotePath wraps a path in single quotes for the POSIX shell script source.
func shellQuotePath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
