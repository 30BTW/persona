package assistant

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	launchWait = 30 * time.Second
	// externalAnswerWait is how long an external adapter has to answer initialize; externalPipeGrace how long after its
	// exit its pipes may stay open.
	externalAnswerWait = 5 * time.Second
	externalPipeGrace  = 100 * time.Millisecond
	// localStopWait bounds the wait for a stopped process to be reaped: stop gives a shell this long before SIGKILL.
	localStopWait = 7 * time.Second
)

// Launch is a start the node has prepared: the process as it is to be, with its command, the runner that waits to run
// it, and what its start holds. Whoever prepared it lets go of all that when the process does not come to run.
type Launch struct {
	start     agentexec.ProcessStart
	execution modelswitch.Execution
	opening   *record.OpeningRecord
	runner    *Runner
	effects   StartEffects

	cache     WarmProxy
	release   []func()
	link      *agentexec.CodexLink // nil for Claude Code
	nameGates func(id string)
	first     []byte

	resume                      bool
	answerWait                  time.Duration // 0: its launcher is not asked
	firstTurnDir, firstTurnNote string
}

// NewLaunch prepares r to run what s says, for execution and on opening.
func NewLaunch(s agentexec.ProcessStart, execution modelswitch.Execution, opening *record.OpeningRecord, r *Runner, effects StartEffects) *Launch {
	return &Launch{start: s, execution: execution, opening: opening, runner: r, effects: effects}
}

// Resumes: the conversation goes on.
func (l *Launch) Resumes(resume bool) *Launch { l.resume = resume; return l }

// Holds has CleanUp let go of these, in order, once the process ended.
func (l *Launch) Holds(release ...func()) *Launch { l.release = release; return l }

// Through has the process send its requests through cache, nil for none.
func (l *Launch) Through(cache WarmProxy) *Launch { l.cache = cache; return l }

// Says has line go in before anything else. A process that cannot take it is a start that failed (AwaitStart).
func (l *Launch) Says(line []byte) *Launch { l.first = line; return l }

// AsAppServer has the process be an app-server, connected as link says; nameGates hears the id of a conversation that
// has none yet.
func (l *Launch) AsAppServer(link agentexec.CodexLink, nameGates func(id string)) *Launch {
	l.link, l.nameGates = &link, nameGates
	return l
}

// AsksLocal has a local launcher's program answer initialize within wait. dir and note are what the conversation's first
// turn owes (OwesFirstTurn), "" for nothing.
func (l *Launch) AsksLocal(wait time.Duration, dir, note string) *Launch {
	l.answerWait, l.firstTurnDir, l.firstTurnNote = wait, dir, note
	return l
}

// StartEffects is what a start changes outside the process: who finds it, and its conversation's records. Each method is
// one step and holds the locks it needs only while it runs.
type StartEffects interface {
	// Launched: r runs the process. A start that was cancelled meanwhile has r end it; the process is read and cleaned up
	// like any other, and whoever asked for it finds the start cancelled.
	Launched(id string, r *Runner)
	// Installed puts p where it is found: on its connection, among the live ones, and by its conversation or provisional
	// key unless it is to be kept warm.
	Installed(p *Process)
	// OpenThread has the app-server p open its conversation's thread, which names a new conversation.
	OpenThread(p *Process) error
	// ThreadOpened puts p where its conversation is found, unless it is to be kept warm.
	ThreadOpened(p *Process)
}

// Start runs l, binds the request to the new process and looks after it from there. It
// proves that the conversation has a process, not that a message got anywhere. After an error the request is bound to
// the process only if one ran.
func (t Target) Start(ctx context.Context, plan agentexec.LaunchPlan, params agentexec.StartParams, l *Launch) (agentexec.Binding, error) {
	id := string(params.SessionID)
	if err := l.run(ctx, id); err != nil {
		return agentexec.Binding{}, err
	}
	p := l.process(id, params.Dir, plan.Launcher.Name)
	t.bindTo(id, p)
	l.effects.Installed(p)
	p.Watch(l.release...)
	if p.cx == nil {
		return t.Binding(), l.answers(ctx, p)
	}
	if err := l.effects.OpenThread(p); err != nil {
		p.Stop()
		return agentexec.Binding{}, fmt.Errorf("%s\uff08%s app-server\uff09\u6ca1\u6709\u542f\u52a8\u8d77\u6765: %w", p.start.Launcher, p.start.Agent, err)
	}
	l.effects.ThreadOpened(p)
	named, _ := ExitSnapshot(p)
	t.bindTo(named, p)
	return t.Binding(), nil
}

func (l *Launch) run(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, launchWait)
	defer cancel()
	if err := l.runner.Start(ctx, noderunner.CommandSpec(l.start.Cmd)); err != nil {
		return err
	}
	l.effects.Launched(id, l.runner)
	return nil
}

// process is what the runner runs now, before anyone else has it.
func (l *Launch) process(id, dir, launcher string) *Process {
	s := l.start
	s.ID, s.Cwd, s.Launcher, s.Stdin = agentexec.SessionID(id), dir, launcher, l.runner
	if s.Cmd.Process, _ = os.FindProcess(l.runner.Meta().ChildPID); s.Cmd.Process != nil {
		s.PIDStart = procinfo.StartMark(s.Cmd.Process.Pid)
	}
	if l.first != nil {
		_, _ = l.runner.Write(l.first)
	}
	s.Born = time.Now()
	s.LastActive = s.Born
	p := NewProcess(s, agentexec.ProcessRun{}, l.execution, l.opening)
	p.WatchedOn(l.runner, l.cache, false)
	if l.link != nil {
		NewCodexConn(p, *l.link, l.nameGates)
		return p
	}
	if !s.Guest && !l.execution.TurnResumeToolsDisabled && !s.TUI && !proto.IsExternalLauncher(launcher) {
		p.AwaitsTools(p.log)
	}
	if l.firstTurnDir != "" {
		p.OwesFirstTurn(l.firstTurnDir, l.firstTurnNote)
	}
	return p
}

// answers checks that what a launcher ran speaks Claude Code's protocol, where the launcher alone does not say so.
func (l *Launch) answers(ctx context.Context, p *Process) error {
	if proto.IsExternalLauncher(p.start.Launcher) {
		return p.ConfirmExternalInitialize(ctx, externalAnswerWait, groupSweep+externalPipeGrace)
	}
	if l.answerWait > 0 {
		return p.AwaitLocalLauncher(ctx, l.answerWait, localStopWait, l.resume)
	}
	return nil
}

// Ref is the process the request is bound to, the zero Ref for none.
func (t Target) Ref() Ref { return t.bound.ref }
