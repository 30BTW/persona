package assistant

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// runnerInputs is the last input sequence each runner-hosted conversation's runner wrote to its CLI, as far as this
// process knows: Runner.Write numbers each input one above it, and the runner writes a sequence at most once, so an
// input a handover or a rollback replays never reaches the CLI twice. A node that takes a session over restores it from
// the handover's cursor and the runner's own watermark (Runner.ContinueInputs).
var runnerInputs = handover.NewInSeqTracker()

// InputsWritten is the last input sequence conv's runner wrote, for the handover of a hot exit.
func InputsWritten(conv sessionhost.ConvID) uint64 { return runnerInputs.Written(conv) }

// Runner is the common stdio/wait/signal adapter for hosted runtimes. It has one event reader. A node process that
// ends for a hot update hands it over (HandOff) instead of stopping it, and the next one takes it over through the
// handover state machine, re-dialing with the applied cursor.
type Runner struct {
	trace    RunnerTrace
	conv     string               // the conversation it hosts ("" numbers no input)
	runtime  string               // what its child is, recorded in the runner's metadata
	slot     string               // launch slot key, guarded by runnerSlotTable.mu
	inputMu  sync.Mutex           // one input numbered and written at a time
	prepared *noderunner.Prepared // nil for a runner taken over
	client   *noderunner.Client
	meta     runnerproto.Metadata
	ends     runnerproto.Endpoints
	streams  *sessionexec.RunnerStreams
	// lane is this lineage's resident sessionexec Runner lane (nil for standalone/hosted runners not wired to a Node
	// directory).
	lane           *sessionexec.Cursor
	stdout, stderr io.ReadCloser
	done           chan struct{}
	childDone      chan struct{}
	childOnce      sync.Once
	handedOff      atomic.Bool
	// retiring is set as soon as this runner is asked to stop or its cache is closed; a launch slot's next owner waits
	// on done for a retiring previous owner instead of being refused.
	retiring       atomic.Bool
	cacheDiscarded bool
	cacheTripped   bool
	onCacheTrip    func()
	mu             sync.Mutex
	err            error
	exitCode       int
	cleanup        func()
	retire         func() // removes its handover record once it ended here; nil for none
	cacheSeq       uint64
	cachePending   map[string]chan struct{}
}

// NewRunner is a runner for conv that holds no launch slot and is not started or attached yet.
func NewRunner(conv, runtime string, lane *sessionexec.Cursor) *Runner {
	return &Runner{conv: conv, runtime: runtime, lane: lane, done: make(chan struct{}), childDone: make(chan struct{})}
}

// Hosts names what the runner is about to start.
func (r *Runner) Hosts(runtime string) { r.runtime = runtime }

// Prepared: the runner's process is up and waits for its child.
func (r *Runner) Prepared(p *noderunner.Prepared) { r.prepared, r.ends = p, p.Endpoints() }

// Reaches is what a runner taken over serves: its cache and gate addresses, as its record says.
func (r *Runner) Reaches(ends runnerproto.Endpoints) { r.ends = ends }

// OnCleanup has f run before what the runner's end releases already.
func (r *Runner) OnCleanup(f func()) {
	before := r.cleanup
	r.cleanup = func() {
		f()
		if before != nil {
			before()
		}
	}
}

// OnRetire has f run once nothing of the runner can be handed over any more.
func (r *Runner) OnRetire(f func()) { r.retire = f }

// Release gives up what a runner that never ran holds: its launch slot and what OnCleanup added.
func (r *Runner) Release() {
	if r.cleanup != nil {
		r.cleanup()
	}
}

func (r *Runner) Conv() string                     { return r.conv }
func (r *Runner) Runtime() string                  { return r.runtime }
func (r *Runner) Meta() runnerproto.Metadata       { return r.meta }
func (r *Runner) Endpoints() runnerproto.Endpoints { return r.ends }
func (r *Runner) Stdout() io.ReadCloser            { return r.stdout }
func (r *Runner) Stderr() io.ReadCloser            { return r.stderr }

// Done closes when the runner's event reader ended and its launch slot is free.
func (r *Runner) Done() <-chan struct{} { return r.done }

// Launched: the runner has a control connection, or had one.
func (r *Runner) Launched() bool { return r.client != nil }

// HandedOff: the next node process has the runner.
func (r *Runner) HandedOff() bool { return r.handedOff.Load() }

// ContinueInputs numbers the next input above after: what the runner already wrote, whichever node wrote it.
func (r *Runner) ContinueInputs(after uint64) {
	runnerInputs.Restore(sessionhost.ConvID(r.conv), after)
}

func (r *Runner) Write(b []byte) (int, error) {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.conv == "" {
		if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: b}); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	conv := sessionhost.ConvID(r.conv)
	seq := runnerInputs.Written(conv) + 1
	if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Seq: seq, Data: b}); err != nil {
		return 0, err
	}
	runnerInputs.Restore(conv, seq)
	return len(b), nil
}

func (r *Runner) Close() error { return r.Signal(false) }

// BeginRetire marks the runner as stopping so a concurrent slot acquisition waits for its done signal instead of
// treating the replacement as a live collision. It is idempotent.
func (r *Runner) BeginRetire() { r.retiring.Store(true) }

// Signal asks the runner to end its child, at once when force.
func (r *Runner) Signal(force bool) error {
	r.BeginRetire()
	return r.trace.Signal(r.conv, r.meta.ChildPID, r.client, force)
}

// Wait returns once the child ended, with how.
func (r *Runner) Wait() error {
	<-r.childDone
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// ExitStatus returns the hosted child's exit code after Wait returns.
func (r *Runner) ExitStatus() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exitCode
}

// Start has the prepared runner start child, and reads what it prints.
func (r *Runner) Start(ctx context.Context, child runnerproto.Child) error {
	if child.Runtime == "" {
		child.Runtime = r.runtime
	}
	c, meta, err := r.prepared.Launch(ctx, child)
	if err != nil {
		return err
	}
	r.Attach(c, meta, 0)
	return nil
}

// Abort tears down an unstarted runner preparation and its gate listener.
func (r *Runner) Abort() {
	if r.client != nil || r.prepared == nil {
		return
	}
	_ = r.prepared.Close()
	r.cleanup()
}

func (r *Runner) ChildFinished() bool {
	select {
	case <-r.childDone:
		return true
	default:
		return false
	}
}

// CleanupDone closes once the runner is done with its files after its CLI ended. It is nil for a direct process and for
// a runner that goes on with the conversation's cache until the pool closes it.
func (r *Runner) CleanupDone() <-chan struct{} {
	if r == nil || r.ends.CacheBase != "" {
		return nil
	}
	return r.done
}

// AppliedCursor is how far this process applied the runner's output so far.
func (r *Runner) AppliedCursor() uint64 {
	if r.streams == nil {
		return 0
	}
	return r.streams.Cursor()
}

// TurnBegan has the runner's log lines name the send that began the turn, until TurnEnded.
func (r *Runner) TurnBegan(clientID string) { r.trace.Begin(clientID) }

func (r *Runner) TurnEnded() { r.trace.Clear() }

func (r *Runner) finishChild() {
	r.childOnce.Do(func() { r.streams.CloseWrite(); close(r.childDone) })
}

func (r *Runner) retired() {
	if r.retire != nil {
		r.retire()
	}
}

// failed notes why the control connection is of no more use, unless the child had ended before.
func (r *Runner) failed(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ChildFinished() {
		r.err = r.trace.ControlError(r.conv, r.meta.ChildPID, err)
	}
}

// Attach makes c the runner's control connection and reads its events, the first one after cursor base. It owns the
// reader goroutine.
func (r *Runner) Attach(c *noderunner.Client, meta runnerproto.Metadata, base uint64) {
	r.client, r.meta = c, meta
	// A companion can be adopted before its first output (base zero).
	hold := false
	_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat, HoldReplay: &hold})
	r.streams = sessionexec.NewRunnerStreams(base)
	if r.lane != nil {
		r.streams.BindCursor(r.lane)
	}
	r.stdout, r.stderr = r.streams.Reader(sessionexec.RunnerStdout), r.streams.Reader(sessionexec.RunnerStderr)
	go r.read(c)
}

// AwaitApplied waits until the runner streams have applied the cursor seq, bounded by within.
func (r *Runner) AwaitApplied(ctx context.Context, seq uint64, within time.Duration) {
	r.streams.AwaitApplied(ctx, seq, within)
}

func (r *Runner) read(c *noderunner.Client) {
	defer r.readEnded(c)
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	heartbeatDone := make(chan struct{})
	defer close(heartbeatDone)
	go func() {
		for {
			select {
			case <-heartbeat.C:
				_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat})
			case <-heartbeatDone:
				return
			}
		}
	}()
	for {
		event, err := c.Next()
		if r.handedOff.Load() {
			return
		}
		if err != nil {
			r.failed(err)
			return
		}
		switch event.Type {
		case runnerproto.EventCache:
			r.cacheEvent(event.Token, event.Discarded, event.Tripped)
		case runnerproto.EventOutput:
			if err = r.trace.Hand(r.conv, r.meta.ChildPID, event.Stream == "stderr", event.Seq, r.streams, append(event.Data, '\n')); err != nil {
				if !r.handedOff.Load() {
					_ = r.Signal(true)
				}
				return
			}
		case runnerproto.EventExit:
			r.BeginRetire()
			r.mu.Lock()
			r.exitCode = event.ExitCode
			r.err = r.trace.Exit(r.conv, r.meta.ChildPID, event.ExitCode, event.Message)
			r.mu.Unlock()
			// Let a final result already in the reader win. A confirmed child exit does
			// not depend on runner cleanup, which still owns the launch slot.
			r.streams.Settle(time.Now().Add(time.Second))
			r.finishChild()
			if r.ends.CacheBase == "" {
				return
			}
			r.retired() // only its cache goes on: nothing to hand over any more
		// Keep reading cache acknowledgements after the CLI is released.
		case runnerproto.EventError:
			r.failed(errors.New("runner protocol failed"))
			return
		}
	}
}

func (r *Runner) readEnded(c *noderunner.Client) {
	if r.handedOff.Load() {
		// The runner, its CLI and its names belong to the next node process now: no exit, no stop, no cleanup
		// of anything but this process's own gate listener and ownership.
		_ = c.Close()
		r.Release()
		close(r.done)
		return
	}
	r.BeginRetire()
	if r.conv != "" {
		// Before the cleanup frees the conversation for a new runner, whose inputs start again from 1.
		runnerInputs.Forget(sessionhost.ConvID(r.conv))
	}
	r.streams.CloseWrite()
	_ = c.Close()
	WaitRunner(r.prepared, r.meta)
	r.finishChild()
	r.retired() // after finishChild: no record write of this runner follows
	// A lost control stream can end before its child. Keep the launch slot through child cleanup.
	r.Release()
	close(r.done)
}

// HandOff leaves the runner, its CLI and its journal running for the next node process and stops this one reading
// it: the control connection closes (the runner just loses its controller), whatever was read but not handed to the
// line readers is dropped (it stays in the runner's journal), and the readers get no end. It returns the applied
// cursor the next process re-dials with, and false when there is nothing to hand over: the CLI already ended, or the
// control connection is gone. The process ends right after (a hot update's exec); nothing of this runner is used again.
func (r *Runner) HandOff(within time.Duration) (uint64, bool) {
	return r.handOff(within, true)
}

// HandOffLive is HandOff for local slot recovery, which accepts only a live child: a runner whose child exits
// meanwhile retires instead of holding its journal for a replay.
func (r *Runner) HandOffLive(within time.Duration) (uint64, bool) {
	return r.handOff(within, false)
}

func (r *Runner) handOff(within time.Duration, holdAfterExit bool) (uint64, bool) {
	if r.client == nil || r.ChildFinished() {
		return 0, false
	}
	select {
	case <-r.done:
		return 0, false // the event reader had already ended: the runner is gone or failed
	default:
	}
	if r.handedOff.Swap(true) {
		return 0, false
	}
	deadline := time.Now().Add(within)
	_ = r.client.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat, HoldReplay: &holdAfterExit})
	_ = r.client.Close()
	timer := time.NewTimer(within)
	select {
	case <-r.done:
	case <-timer.C:
	}
	timer.Stop()
	r.streams.Settle(deadline) // the readers finish the lines they hold, so those count as applied
	r.streams.Halt()
	return r.streams.Cursor(), true
}
