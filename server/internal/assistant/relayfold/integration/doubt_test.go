package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
)

// approval leaves the result of an approval the owner gave, final and not yet handed to conversation side, as a manager
// saves it before it delivers anything.
func (r *rig) approval(mark string) { r.approvalOf(mark, nil) }

func (r *rig) approvalOf(mark string, more map[string]any) {
	at := r.clock.Now().UTC().Add(-time.Minute)
	entry := map[string]any{
		"id": "ix_1", "machine_id": "server", "session_id": "side", "created_at": at.Add(-time.Minute), "kind": "permission", "summary": "Terminal",
		"status": "approved", "result": "The owner approved it. " + mark, "finalized": true, "updated_at": at,
	}
	maps.Copy(entry, more)
	r.seed("assistant.approval_clarifications", []map[string]any{entry})
}

func (r *rig) journal() (left int) {
	var list []json.RawMessage
	if _, err := r.pg.Setting(r.t.Context(), "assistant.approval_clarifications", &list); err != nil {
		r.t.Fatal(err)
	}
	return len(list)
}

// say has the main conversation send side a message.
func (p *process) say(text string) {
	p.t.Helper()
	args, _ := json.Marshal(map[string]string{"id": "side", "text": text})
	if res := p.svc.Tool(p.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "conversation_send", Arguments: args}); res.IsError {
		p.t.Fatalf("conversation_send: %+v", res.Content)
	}
}

// cutOnce has the manager p end at the moment side has taken its next message, before it hears so.
func (r *rig) cutOnce() {
	r.node.set(func() {
		r.node.onTaken = func(session, _ string) error {
			if session == "side" {
				r.node.set(func() { r.node.onTaken = nil })
				r.p.kill()
			}
			return nil
		}
	})
}

// A queued message was taken, and the manager stopped before it heard. What the next one does depends on whether the
// node still has the receipt and on what it can read of the transcript.
func TestQueuedAnswerLost(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name   string
		reboot bool
		lag    time.Duration
		unread bool
	}{
		{name: "node up, transcript readable"},
		{name: "node up, transcript never shows it", lag: 24 * time.Hour},
		{name: "node restarted, transcript readable", reboot: true},
		{name: "node restarted, transcript 25s late", reboot: true, lag: 25 * time.Second},
		{name: "node restarted, transcript 60s late", reboot: true, lag: time.Minute},
		{name: "node restarted, transcript unreadable", reboot: true, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.node.status("side", "working")
				r.start().say("MSG-A")
				if n := len(r.queued("side")); n != 1 {
					t.Fatalf("%d messages saved, want 1", n)
				}
				r.node.set(func() { r.node.lag, r.node.unread = tc.lag, tc.unread })
				r.cutOnce()
				r.node.status("side", "idle")
				r.pass(0)
				r.waitFor("the manager to stop during the send", r.p.dead.Load)
				if tc.reboot {
					r.node.restart()
				}
				r.start()
				if tc.unread {
					// Even after receipt expiry, an unreadable transcript cannot authorize a retry.
					for range 40 {
						r.pass(time.Minute)
					}
					if q := r.queued("side"); len(q) != 1 || r.node.arrived("side", "MSG-A") != 1 {
						t.Fatalf("expected one pending delivery while unreadable, queue %v", q)
					}
					r.node.set(func() { r.node.unread = false })
					r.recover("side", 5*time.Minute)
					if len(r.queued("side")) != 0 || r.node.arrived("side", "MSG-A") != 1 {
						t.Fatal("restored transcript did not settle the original send exactly once")
					}
					return
				}
				took := r.recover("side", 40*time.Minute)
				report(t, r, "MSG-A", took)
			})
		})
	}
}

// The same with an approval result that waited in the queue: the owner's word may go in only once.
func TestQueuedApprovalAnswerLost(t *testing.T) {
	needsRunner(t)
	for _, lag := range []time.Duration{0, time.Minute} {
		t.Run(fmt.Sprintf("node restarted, transcript %s late", lag), func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.approval("MSG-B")
				r.node.status("side", "working")
				r.start().run()
				r.waitFor("the result to be queued", func() bool { return len(r.queued("side")) == 1 })
				r.node.set(func() { r.node.lag = lag })
				r.cutOnce()
				r.node.status("side", "idle")
				r.pass(0)
				r.waitFor("the manager to stop during the send", r.p.dead.Load)
				r.node.restart()
				r.start()
				report(t, r, "MSG-B", r.recover("side", 40*time.Minute))
			})
		})
	}
}

// An approval result was taken into the queue, off its journal, and the manager stopped at once. No later save of the
// queue by the same manager can stand in for the one that took it in.
func TestUnsavedApprovalIsLost(t *testing.T) {
	needsRunner(t)
	r := newRig(t)
	r.approval(mark)
	r.node.status("side", "working")
	r.hook = func(key string, _ any) string {
		if key == "assistant.approval_clarifications" {
			r.failed.Add(1)
		}
		return ""
	}
	r.start().run()
	r.waitFor("the journal to let go of the result", func() bool { return r.failed.Load() > 0 && r.journal() == 0 })
	r.p.kill()
	r.start().run()
	r.node.status("side", "idle")
	r.pass(0)
	r.recover("side", time.Minute)
	r.judge("approval result/1 queued, not sent", once, r.node.arrived("side", mark), "stopped as soon as the journal let go of it")
}

// An approval result for an idle conversation goes in at once, and the manager stopped before it heard. The saved queue
// knows of the try. The conversation works on it when the next manager looks; turn is how long that takes.
func TestDirectApprovalAnswerLost(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name   string
		reboot bool
		turn   time.Duration
	}{
		{"node up, conversation idle", false, 0},
		{"node restarted, conversation idle", true, 0},
		{"node up, 5m turn", false, 5 * time.Minute},
		{"node up, 31m turn", false, 31 * time.Minute},
		{"node restarted, 5m turn", true, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.approval("MSG-B")
				r.start()
				r.cutOnce()
				r.p.run()
				r.waitFor("the manager to stop during the send", r.p.dead.Load)
				if r.node.arrived("side", "MSG-B") != 1 || len(r.queued("side")) != 1 {
					t.Fatalf("after the stop: arrived %d, journal %d, queued %d", r.node.arrived("side", "MSG-B"), r.journal(), len(r.queued("side")))
				}
				if tc.reboot {
					r.node.restart()
				}
				if tc.turn > 0 {
					r.node.status("side", "working")
				}
				r.start().run()
				r.waitFor("the approval journal to be settled", func() bool { return r.journal() == 0 })
				r.clock.Advance(tc.turn)
				r.node.status("side", "idle")
				report(t, r, "MSG-B", r.recover("side", 5*time.Minute))
			})
		})
	}
}

// report judges a message to side that may go in only once.
func report(t *testing.T, r *rig, mark string, took time.Duration) {
	t.Helper()
	name := t.Name()
	name = name[:strings.LastIndex(name, "/")]
	r.judge(name, once, r.node.arrived("side", mark), fmt.Sprintf("from a receipt %d, transcript reads %d, still queued %d, settled in %s, pushes %d",
		r.node.repeats, r.node.reads, len(r.queued("side")), took, len(r.node.pushes)))
}
