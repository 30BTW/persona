package node

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// runnerRetireWait bounds how long a new launch waits for a previous runner for the same conversation to finish
// retiring. The stop paths' own SIGTERM/SIGKILL fallbacks bound the old child; this is the slot gate's outer bound.
// It is a var so tests can shorten the bounded wait.
var runnerRetireWait = 15 * time.Second

// runnerSlotTable is the single per-conversation launch gate for runner-hosted processes in this node process. It
// replaces the old ownedRunners sync.Map that only stored a presence marker: the slot now names the live
// *runnerProcess so a replacement can wait for its retirement instead of racing it and returning the uncoded
// "runner conversation still running" sentinel. Every stop/reap/retire-cache path reaches a replacement through
// acquireRunnerSlot, so the wait cannot be bypassed by a call-site patch.
type runnerSlotTable struct {
	mu    sync.Mutex
	slots map[string]*runnerProcess
	// retireWait overrides runnerRetireWait when positive (tests shorten the bounded wait).
	retireWait time.Duration
}

// runnerSlots is the process-wide table; runner-hosted conversations and hosted runtimes share it exactly as the
// former package-level ownedRunners map did.
var runnerSlots = newRunnerSlotTable()

func newRunnerSlotTable() *runnerSlotTable {
	return &runnerSlotTable{slots: map[string]*runnerProcess{}}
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
func (t *runnerSlotTable) acquireRunnerSlot(ctx context.Context, id string, candidate *runnerProcess) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.mu.Lock()
		prev := t.slots[id]
		if prev == nil || prev == candidate {
			t.slots[id] = candidate
			t.mu.Unlock()
			return nil
		}
		retiring := prev.retiring.Load()
		finished := prev.childFinished()
		t.mu.Unlock()

		if !finished && !retiring {
			return runnerSlotBusy(id, "runner_still_running")
		}
		prev.beginRetire()
		if finished {
			// The CLI child has exited; only the runner's cache proxy keeps the event loop alive. Ask the cache
			// host to close so the loop reaps and releases the slot.
			prev.closeCacheControl()
		}
		timer := time.NewTimer(t.waitBound(ctx))
		select {
		case <-prev.done:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
			return runnerSlotBusy(id, "runner_retire_timeout")
		}
	}
}

// release removes id's slot only when it still names r, so an old runner's late cleanup cannot free a newer
// owner's slot.
func (t *runnerSlotTable) release(id string, r *runnerProcess) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.slots[id] == r {
		delete(t.slots, id)
	}
}

// owner returns the process currently holding id's slot (nil when free).
func (t *runnerSlotTable) owner(id string) *runnerProcess {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.slots[id]
}

// runnerSlotBusy is the structured refusal for a slot collision or a retirement wait that did not finish in time.
// The node refusal helper injects delivered:"none"; the message keeps the historical sentinel text so legacy
// manager classifiers and the new scheduledrun.IsBusyRefusal compatibility whitelist both recognize it.
func runnerSlotBusy(id, reason string) error {
	return refusal(assistantwire.CodeConversationBusy, "runner conversation still running", map[string]any{
		"retryable": true,
		"reason":    reason,
	})
}

// closeCacheControl sends the cache "close" control request without waiting; the caller waits on process.done.
func (r *runnerProcess) closeCacheControl() {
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
