package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// What no longer holds must not go in, and must not take what still holds with it. It stops holding while no manager
// runs, after the message was queued, or after a try the node never got.
func TestStale(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind kind
		ends func(r *rig)
	}{
		{"supervision that no longer holds", supervision, func(r *rig) {
			r.review("accepted")
			done := true
			if _, err := r.pg.UpdateTodo(r.t.Context(), "todo_1", nil, nil, &done, time.Now().UTC()); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"card already decided", routedCard, nil},
	} {
		for _, tried := range []bool{false, true} {
			name := tc.name + "/queued, not sent"
			if !full && (tried || tc.ends == nil) {
				continue
			}
			if tried {
				name = tc.name + "/tried, the node never got it"
			}
			t.Run(name, func(t *testing.T) {
				layouts(t, func(t *testing.T) {
					r := newRig(t)
					r.waits(tc.kind)
					if _, err := r.p.svc.QueueWake(t.Context(), tc.kind.to, "side", "Side", "conversation_send", "", "VALID", time.Now()); err != nil {
						t.Fatal(err)
					}
					if tried {
						r.node.set(func() { r.node.onSend = func(string, string) bool { r.p.kill(); return false } })
						r.goes(tc.kind)
						r.node.set(func() { r.node.onSend = nil })
						if tc.ends == nil { // decided by the owner once the manager is back, before the conversation is free
							r.node.status(tc.kind.to, "working")
							r.launch(tc.kind, r.start)
						}
					}
					if tc.ends == nil {
						r.tool("conv_main", "interaction_answer", `{"machine":"server","session_id":"worker","interaction_id":"`+r.seen+`","allow":false,"reason":"not now"}`)
						r.quiet()
						r.hookCard = proto.Interaction{}
					}
					r.p.kill()
					if tc.ends != nil {
						tc.ends(r)
					}
					r.node.status(tc.kind.to, "working")
					r.launch(tc.kind, r.start)
					r.node.status(tc.kind.to, "idle")
					for range 8 {
						r.pass(11 * time.Second)
					}
					r.judge(name, never, r.node.arrived(tc.kind.to, mark), "")
					r.judge(name+", what still holds", once, r.node.arrived(tc.kind.to, "VALID"), "")
				})
			})
		}
	}
}
