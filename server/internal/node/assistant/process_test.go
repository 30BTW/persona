package assistant

import (
	"encoding/json"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Each of what keeps a process alone keeps it from being let go, however long it has been idle.
func TestReapableGuardsActiveProcessState(t *testing.T) {
	now := time.Now()
	stale := now.Add(-(IdleTimeout + time.Minute))
	for _, tc := range []struct {
		name  string
		set   func(p *Process)
		codex bool
	}{
		{name: "a turn", set: func(p *Process) { p.busy = true }},
		{name: "manual compaction", set: func(p *Process) { p.manual = true }},
		{name: "a compaction not over time", set: func(p *Process) { p.compacting, p.lastActive = true, now.Add(-time.Minute) }},
		{name: "a background task", set: func(p *Process) { p.tasks = []string{"tail -f"} }},
		{name: "pending control", set: func(p *Process) {
			p.controls = map[string]chan agentexec.ControlResponse{"req-1": make(chan agentexec.ControlResponse, 1)}
		}},
		{name: "queued input", set: func(p *Process) { p.written = []agentexec.ProcessInput{{At: stale, Queued: true}} }},
		{name: "unacknowledged lifecycle input", set: func(p *Process) {
			p.lifecycle = true
			p.written = []agentexec.ProcessInput{{At: now}}
		}},
		{name: "active codex turn", codex: true, set: func(p *Process) { NewCodexConn(p, agentexec.CodexLink{Turn: "turn-1"}, nil, nil, nil) }},
		{name: "pending codex ask", codex: true, set: func(p *Process) {
			NewCodexConn(p, agentexec.CodexLink{}, nil, nil, nil).asks["ask-1"] = func() {}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := "claude"
			if tc.codex {
				agent = "codex"
			}
			p := newProcess(agentexec.ProcessStart{ID: "33333333-3333-4333-8333-333333333333", Agent: agent, LastActive: stale})
			if !p.Reapable(now) {
				t.Fatal("an idle process is not let go")
			}
			tc.set(p)
			if p.Reapable(now) {
				t.Fatal("let go")
			}
		})
	}
}

func TestClaudeTaskListRequiresExplicitObservation(t *testing.T) {
	p := newProcess(agentexec.ProcessStart{Agent: "claude"})
	if _, _, err := p.ObservedTasks(); err == nil {
		t.Fatal("a list never reported became an explicit empty one")
	}
	s := NewTaskSnapshot(json.RawMessage(`[]`))
	for _, current := range []bool{true, false} {
		if _, save := p.Observe(s, current, false); save != current {
			t.Fatalf("current=%t: the record takes the list: %t", current, save)
		}
	}
	if list, revision, err := p.ObservedTasks(); err != nil || len(list) != 0 || revision != 2 {
		t.Fatalf("explicit empty observation lost: %v %d %v", list, revision, err)
	}
}

func TestMalformedClaudeTaskListInvalidatesWithoutDroppingTasks(t *testing.T) {
	for _, value := range []string{"", "null", `{}`, `[null]`, `"invalid"`} {
		t.Run(value, func(t *testing.T) {
			p := newProcess(agentexec.ProcessStart{Agent: "claude"})
			if _, save := p.Observe(NewTaskSnapshot(json.RawMessage(`[{"description":"synthetic work"}]`)), true, false); !save {
				t.Fatal("the record does not take a valid list")
			}
			bad := NewTaskSnapshot(json.RawMessage(value))
			tasks, save := p.Observe(bad, true, false)
			if _, _, err := bad.Outcome(); err == nil || save {
				t.Fatalf("invalid inventory was accepted: %v, saved %v", err, save)
			}
			if _, _, err := p.ObservedTasks(); err == nil {
				t.Fatal("invalid event retained a complete-inventory claim")
			}
			if !slices.Equal(tasks, []string{"synthetic work"}) {
				t.Fatalf("unknown evidence erased the existing active task: %q", tasks)
			}
		})
	}
}

// lockWatch says whether p's lock was free when its input was closed (Stop).
type lockWatch struct {
	quietStdin
	p    *Process
	free bool
}

func (w *lockWatch) Close() error {
	if w.free = w.p.mu.TryLock(); w.free {
		w.p.mu.Unlock()
	}
	return w.quietStdin.Close()
}

// A Stop while a message waits for the round's turn: the wait learns that p was stopped and p's tasks are forgotten in
// one step, and p is stopped only after its lock is free.
func TestStopForAwaiterReleasesTheProcessBeforeStop(t *testing.T) {
	in := &lockWatch{}
	p := newProcess(agentexec.ProcessStart{Agent: "claude", Stdin: in, Round: true})
	in.p, p.tasks = p, []string{"synthetic work"}
	if p.StopForAwaiter() || in.closed != 0 {
		t.Fatal("stopped a round with no waiting message")
	}
	if !p.AwaitTurn() || !p.StopForAwaiter() || in.closed != 1 || !in.free {
		t.Fatalf("the awaited round: closed %d times, its lock free %v", in.closed, in.free)
	}
	if !p.awaitStopped || len(p.tasks) != 0 {
		t.Fatalf("the wait knows of the stop: %v, tasks left %q", p.awaitStopped, p.tasks)
	}
}

// Registered and running are two things: a process that exited stays in the index until its exit takes it out.
func TestStatusTellsRegisteredFromAlive(t *testing.T) {
	var mu sync.Mutex
	var table Table
	view := NewView(&mu, &table, nil)
	p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude"})
	table.Register("conv", "", p)
	if s := view.Status("conv"); !s.Registered || !s.Alive {
		t.Fatalf("a running process: %+v", s)
	}
	close(p.exitCh)
	if s := view.Status("conv"); !s.Registered || s.Alive {
		t.Fatalf("a process that exited: %+v", s)
	}
	if s := view.Status("another"); s.Registered || s.Alive {
		t.Fatalf("no process: %+v", s)
	}
}

// Whose message a process works on comes from that message, never from what the process ran before.
func TestExecutionTakesTheMessagesSupervisionMark(t *testing.T) {
	external := func(revision string) *proto.ExternalExecution {
		return &proto.ExternalExecution{SessionID: "session", AdapterID: "example", TargetID: "target", Revision: revision}
	}
	for _, was := range []bool{false, true} {
		p := NewProcess(agentexec.ProcessStart{Launcher: "launcher"}, agentexec.ProcessRun{}, modelswitch.Execution{Supervision: was, External: external("old")}, nil)
		next := modelswitch.Execution{Supervision: !was, External: external("new")}
		if got := p.PinnedExternal("launcher", next); got.External.Revision != "old" || got.Supervision != !was {
			t.Errorf("was %v: a pinned adapter took the process's mark with its revision", was)
		}
		if got := p.SwitchedTo(next); got.Supervision != !was {
			t.Errorf("was %v: a live switch kept it", was)
		}
		p.DeliversSupervision(was)
		if p.Runs().Supervision != was {
			t.Errorf("a message did not set %v on an idle process", was)
		}
	}
	busy := NewProcess(agentexec.ProcessStart{}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{}, nil)
	if busy.DeliversSupervision(true); busy.Runs().Supervision {
		t.Error("a supervision message made the work under way the manager's")
	}
}

// A list or a directory list given to p, or read from it, is the caller's to change: p goes on with its own.
func TestCallersChangeOnlyTheirCopies(t *testing.T) {
	tasks, dirs := []string{"build", "watch"}, []string{"/synthetic/work"}
	files := map[string][]string{"item": {"a.go"}}
	p := newProcess(agentexec.ProcessStart{Agent: "codex", Stdin: &quietStdin{}, Cmd: &exec.Cmd{Args: []string{"codex"}},
		WritePolicy: proto.AssistantWriteBoundary{WritableRoots: dirs}})
	c := NewCodexConn(p, agentexec.CodexLink{Files: files}, nil, nil, nil)
	if _, told := p.ToldTasks(); told {
		t.Fatal("a list nobody reported is told")
	}
	observed, _ := p.Observe(NewTaskListRead(0, tasks, nil), true, false)
	told, _ := p.ToldTasks()
	stands, run, _ := p.Stands()
	link, _ := c.Stands()
	for _, list := range [][]string{tasks, observed, told, run.Tasks, dirs, p.StartedWith().WritePolicy.WritableRoots, stands.WritePolicy.WritableRoots,
		files["item"], link.Files["item"], p.Command().Args} {
		list[0] = "changed outside"
	}
	if got, _, err := p.ObservedTasks(); err != nil || !slices.Equal(got, []string{"build", "watch"}) {
		t.Errorf("tasks %q, %v", got, err)
	}
	if got := p.StartedWith().WritePolicy.WritableRoots; !slices.Equal(got, []string{"/synthetic/work"}) {
		t.Errorf("directories it may write to %q", got)
	}
	if got := c.ChangedFiles("item"); !slices.Equal(got, []string{"a.go"}) {
		t.Errorf("files %q", got)
	}
	if got := p.Command().Args; got[0] != "codex" || stands.Cmd != nil || stands.Stdin != nil {
		t.Errorf("command %q; the process's own command or input is handed out", got)
	}

	s := NewTaskSnapshot(json.RawMessage(`[{"description":"build"}]`))
	p.Observe(s, true, false)
	reported, _, _ := s.Outcome()
	reported[0] = "changed outside"
	if got, _ := p.ToldTasks(); !slices.Equal(got, []string{"build"}) {
		t.Errorf("reported tasks %q", got)
	}
	// An empty list is one that was read; nil is none.
	if got, _ := p.Observe(NewTaskListRead(2, []string{}, nil), true, false); got == nil || len(got) != 0 {
		t.Errorf("an empty list became %#v", got)
	}
	p.ForgetTaskInventory()
	if got, _ := p.ToldTasks(); got != nil {
		t.Errorf("no list became %#v", got)
	}
}
