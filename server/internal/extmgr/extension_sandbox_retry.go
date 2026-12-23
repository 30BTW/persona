package extmgr

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A busy machine can take the sandbox's probe past its deadline, which says nothing about whether it can sandbox. The
// extensions that need it stay stopped, never run outside it, and start by themselves once a probe settles. Nobody
// waits for a slow probe: not the manager's start (no route answers before every extension was applied), a list or a
// settings change.

// sandboxProbeWait is how long a start or a view waits for a probe; one normally takes well under it.
const sandboxProbeWait = 500 * time.Millisecond

// A cut-short probe is tried again after sandboxRetryFirst, then twice as long each time up to sandboxRetryMost.
const (
	sandboxRetryFirst = 2 * time.Second
	sandboxRetryMost  = 30 * time.Second
)

// sourceResources is what this machine can do for a source runtime (tests replace it).
var sourceResources = sandbox.SourceDevelopmentResources

type sourceSupport struct {
	development bool
	err         error
}

// pendingProbe runs one probe at a time for everyone who asks meanwhile.
type pendingProbe[T any] struct {
	mu  sync.Mutex
	run *probeRun[T]
}

type probeRun[T any] struct {
	done  chan struct{}
	until time.Time // when those waiting give up
	out   T         // once done is closed
}

// start is the run under way, or a new one of probe.
func (p *pendingProbe[T]) start(probe func() T) *probeRun[T] {
	p.mu.Lock()
	defer p.mu.Unlock()
	run := p.run
	if run == nil {
		run = &probeRun[T]{done: make(chan struct{}), until: time.Now().Add(sandboxProbeWait)}
		p.run = run
		go func() {
			run.out = probe()
			p.mu.Lock()
			p.run = nil
			p.mu.Unlock()
			close(run.done)
		}()
	}
	return run
}

// wait is probe's answer, however long it takes.
func (p *pendingProbe[T]) wait(probe func() T) T {
	run := p.start(probe)
	<-run.done
	return run.out
}

// soon is probe's answer, or false when it is not there within sandboxProbeWait of the probe's start; it goes on then.
func (p *pendingProbe[T]) soon(probe func() T) (T, bool) {
	run := p.start(probe)
	late := time.NewTimer(time.Until(run.until))
	defer late.Stop()
	select {
	case <-run.done:
		return run.out, true
	case <-late.C:
		var none T
		return none, false
	}
}

// sandboxSupportSoon is sandboxProbe without waiting for a slow one; retry is sandboxState.retry.
func (ps *extensions) sandboxSupportSoon() (sup sandbox.Support, retry func() bool) {
	probe := sandboxProbe
	sup, ok := ps.sandboxes.probe.soon(probe)
	if !ok {
		sup = sandbox.Support{Transient: true, Why: i18n.T(i18n.Default, "extension-status.sandbox_checking")}
	}
	if sup.Available() || !sup.Transient {
		return sup, nil
	}
	return sup, func() bool { return ps.sandboxes.probe.wait(probe).Transient }
}

// sourceSupportSoon is sandboxSupportSoon for a source runtime.
func (ps *extensions) sourceSupportSoon() (sup sourceSupport, retry func() bool) {
	read, self := sourceResources, selfExecutable()
	probe := func() sourceSupport {
		development, err := read(self)
		return sourceSupport{development: development, err: err}
	}
	sup, ok := ps.sandboxes.source.soon(probe)
	if !ok {
		sup.err = sandbox.Transient(i18n.Err("extension-status.sandbox_checking"))
	}
	if !sandbox.IsTransient(sup.err) {
		return sup, nil
	}
	return sup, func() bool { return sandbox.IsTransient(ps.sandboxes.source.wait(probe).err) }
}

// retrySandboxed starts extension id, left stopped as hp by a probe that was cut short or slow, once a probe settles:
// a machine that turns out to have no sandbox leaves it stopped with that reason. It gives up when hp was replaced.
func (ps *extensions) retrySandboxed(ctx context.Context, id string, hp *hubExtension) {
	for wait := sandboxRetryFirst; ; wait = min(2*wait, sandboxRetryMost) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if ps.runtimeAt(id) != hp {
			return
		}
		if !hp.sandboxRetry() {
			break
		}
	}
	p, now := ps.applyOver(ctx, id, hp)
	if now == nil {
		return
	}
	ps.logf("extension %s: the sandbox check finished, it was started again", id)
	if ps.h == nil {
		return
	}
	ps.h.sendReport() // the hub relays the API of a running extension only
	// The UI places read while it waited have none of its own: the clients read them again, as after a change.
	if now.proc != nil && hasUIPlaces(p) {
		ps.h.broadcast(assistantwire.ChangedEvent{Type: assistantwire.AssistantPagesChanged})
	}
}

// afterSandboxRetry is the runtime of p that follows hp while hp waits for its sandbox (hp itself when it does not),
// so an upgrade is judged by a start that was tried; nil when another revision or the manager's stop came first.
func (ps *extensions) afterSandboxRetry(ctx context.Context, p *extension.Extension, hp *hubExtension) *hubExtension {
	for hp.sandboxRetry != nil {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(sandboxProbeWait):
		}
		if !sameExtensionRevision(ps.reg.SnapshotExact(p.Record.ID), p) {
			return nil
		}
		if now := ps.runtimeAt(p.Record.ID); now != nil {
			hp = now
		}
	}
	return hp
}
