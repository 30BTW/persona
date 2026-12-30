package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// runnerRetireWait bounds how long a new launch waits for a previous runner for the same conversation to finish
// retiring. The stop paths' own SIGTERM/SIGKILL fallbacks bound the old child; this is the slot gate's outer bound.
// It is a var so tests can shorten the bounded wait.
var runnerRetireWait = 15 * time.Second

// runnerSlotTable tracks the runner that owns each launch slot in this process.
// An app-server's slot follows its session even when the hosted runner name changes.
type runnerSlotTable struct {
	mu    sync.Mutex
	slots map[string]*Runner
	// retireWait overrides runnerRetireWait when positive (tests shorten the bounded wait).
	retireWait time.Duration
}

// runnerSlots is the process-wide table; runner-hosted conversations and hosted runtimes share it exactly as the
// former package-level ownedRunners map did.
var runnerSlots = newRunnerSlotTable()

func newRunnerSlotTable() *runnerSlotTable {
	return &runnerSlotTable{slots: map[string]*Runner{}}
}

// waitBound is the bounded time to wait for a retiring previous owner, clamped to the caller context deadline.
func (t *runnerSlotTable) waitBound(ctx context.Context) time.Duration {
	wait := t.retireWait
	if wait <= 0 {
		wait = runnerRetireWait
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < wait {
			wait = max(remaining, 0)
		}
	}
	return wait
}

// acquireRunnerSlot registers candidate as the owner of id's launch slot.
//
//   - No previous owner (or the same candidate re-acquiring): candidate takes the slot and nil is returned.
//   - The previous runner is cache-only (its CLI child finished but its cache host is still closing) or already
//     marked retiring: the cache close is nudged and the call waits bounded for the previous runner's done signal,
//     then re-checks the slot. The previous owner's cleanup releases the slot (pointer-checked) before done closes.
//   - A genuinely live, non-retiring child collides: fail closed with a structured CodeConversationBusy refusal that
//     says delivered:"none" and retryable:true, so the manager defers and retries instead of marking the send
//     delivery-unknown.
//   - The bounded wait expires: the same structured refusal with reason runner_retire_timeout.
func (t *runnerSlotTable) acquireRunnerSlot(ctx context.Context, id string, candidate *Runner) error {
	deadline := time.Now().Add(t.waitBound(ctx))
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.mu.Lock()
		prev := t.slots[id]
		if prev == nil || prev == candidate {
			candidate.slot = id
			t.slots[id] = candidate
			t.mu.Unlock()
			return nil
		}
		retiring := prev.retiring.Load()
		finished := prev.ChildFinished()
		t.mu.Unlock()

		if !finished && !retiring {
			return runnerSlotBusy("runner_still_running")
		}
		prev.BeginRetire()
		if finished {
			// The CLI child has exited; only the runner's cache proxy keeps the event loop alive. Ask the cache
			// host to close so the loop reaps and releases the slot.
			prev.closeCacheControl()
		}
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-prev.done:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
			return runnerSlotBusy("runner_retire_timeout")
		}
	}
}

// bindSession moves a starting app-server's slot to its assigned session.
// Startup can race an exit, so it may move an existing claim only.
func (t *runnerSlotTable) bindSession(r *Runner, id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.slots[r.slot] != r || r.retiring.Load() {
		return errors.New("runner exited during startup")
	}
	if prev := t.slots[id]; prev != nil && prev != r {
		return runnerSlotBusy("runner_still_running")
	}
	delete(t.slots, r.slot)
	r.slot = id
	t.slots[id] = r
	return nil
}

// release frees the slot only while it names r.
func (t *runnerSlotTable) release(r *Runner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.slots[r.slot] == r {
		delete(t.slots, r.slot)
	}
}

// owner returns the process currently holding id's slot (nil when free).
func (t *runnerSlotTable) owner(id string) *Runner {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.slots[id]
}

// runnerSlotBusy is the structured refusal for a slot collision or a retirement wait that did not finish in time.
// The message keeps the historical sentinel text so legacy
// manager classifiers and the new scheduledrun.IsBusyRefusal compatibility whitelist both recognize it.
func runnerSlotBusy(reason string) error {
	b, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
		Reason    string `json:"reason"`
		Retryable bool   `json:"retryable"`
	}{sessionexec.DeliveredNone, reason, true})
	return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "runner conversation still running", Data: b}
}

// Claim takes launch slot id for r, waiting out a previous runner that retires, and gives it back when r ends.
func (r *Runner) Claim(ctx context.Context, id string) error {
	if err := runnerSlots.acquireRunnerSlot(ctx, id, r); err != nil {
		return err
	}
	r.OnCleanup(func() { runnerSlots.release(r) })
	return nil
}

// MoveTo gives a starting app-server's slot the name of the session it was assigned.
func (r *Runner) MoveTo(id string) error { return runnerSlots.bindSession(r, id) }

// RunnerIn is the runner that holds launch slot id, nil when it is free.
func RunnerIn(id string) *Runner { return runnerSlots.owner(id) }

// closeCacheControl sends the cache "close" control request without waiting; the caller waits on process.done.
func (r *Runner) closeCacheControl() {
	r.mu.Lock()
	client := r.client
	handedOff := r.handedOff.Load()
	r.mu.Unlock()
	if client == nil || handedOff {
		return
	}
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "close"})
	_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
}
