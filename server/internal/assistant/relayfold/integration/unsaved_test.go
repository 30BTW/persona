package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// asked has conversation side ask the owner a question whose card expires unanswered, and returns the to-do it became.
func (r *rig) asked() (todo string) {
	r.t.Helper()
	done := make(chan struct{})
	p := r.p
	go func() {
		defer close(done)
		p.svc.Tool(r.t.Context(), assistant.ToolCall{Name: "ask_user", MachineID: "server", SessionID: "side",
			Arguments: json.RawMessage(`{"decision_scope":"owner","why_owner":"priority","prior_decision":"none","new_context":"Tests passed","questions":[{"question":"Ship now?","recommend":"Ship","options":[{"label":"Ship"},{"label":"Wait"}]}]}`)})
	}()
	var card proto.Interaction
	r.waitFor("the question's card", func() bool {
		r.node.mu.Lock()
		defer r.node.mu.Unlock()
		for _, ix := range r.node.cards {
			if ix.ToolName == "ask_user" {
				card = ix
			}
		}
		return card.ID != ""
	})
	raw, _ := json.Marshal(proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired})
	if _, err := p.svc.Action(r.t.Context(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
		r.t.Fatal(err)
	}
	<-done
	return "todo_ask_" + strings.TrimPrefix(card.ID, "ix_")
}

// decides is the owner writing their decision on to-do id in an app.
func (p *process) decides(id, choice string) {
	p.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/decisions", strings.NewReader(`{"question":"Ship now?","choice":"`+choice+`"}`))
	req.Header.Set(assistant.RoleHeader, "full")
	out := httptest.NewRecorder()
	if p.svc.ServeHTTP(out, req); out.Code != http.StatusOK {
		p.t.Fatalf("decision: %d %s", out.Code, out.Body)
	}
}

type askRecord struct {
	ClaimedAt  time.Time `json:"claimed_at"`
	AnsweredAt time.Time `json:"answered_at"`
}

func (r *rig) ask() askRecord {
	r.t.Helper()
	var list []askRecord
	if _, err := r.pg.Setting(r.t.Context(), "assistant.ask_todos", &list); err != nil || len(list) != 1 {
		r.t.Fatalf("question records %d, %v", len(list), err)
	}
	return list[0]
}

// The owner's written answer to a question waits behind the asking conversation's turn, and the queue cannot be saved.
func TestUnsavedOwnerAnswer(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name  string
		stays bool // the manager lives until its retry
		how   string
	}{
		{"database error, manager lives", true, saveRefused},
		{"database error, manager stopped", false, saveRefused},
		{"committed without an answer, manager stopped", false, saveUnheard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.start()
				todo := r.asked()
				r.node.status("side", "working")
				r.pass(0)
				failing := 0
				r.p.onSave(func(key string, value any) string {
					raw, _ := json.Marshal(value)
					if isRelay(key) && strings.Contains(string(raw), "MSG-C") && (failing == 0 || !tc.stays) {
						failing++
						return tc.how
					}
					return ""
				})
				r.p.decides(todo, "Ship MSG-C")
				r.waitFor("the answer to count as given", func() bool { return !r.ask().AnsweredAt.IsZero() })
				if tc.stays {
					r.waitFor("the save to be tried again", func() bool { return len(r.queued("side")) == 1 })
				} else {
					r.p.kill()
				}
				t.Logf("the owner's answer counts as given; queued in the database: %d", len(r.queued("side")))
				r.start().run()
				r.node.status("side", "idle")
				report(t, r, "MSG-C", r.recover("side", 5*time.Minute))
			})
		})
	}
}

// Side refuses a message for good. The word of it to the conversation that sent it cannot be saved.
func TestUnsavedRefusalNotice(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		r.start()
		r.node.status("conv_main", "working")
		r.node.status("side", "working")
		r.pass(0)
		r.p.say("MSG-D")
		r.node.set(func() {
			r.node.onTaken = func(string, string) error {
				return &rpc.Error{Code: "message_identity_reused", Message: "refused", Data: json.RawMessage(`{"delivered":"none"}`)}
			}
		})
		noticed := false
		r.p.onSave(func(key string, value any) string {
			raw, _ := json.Marshal(value)
			if isRelay(key) && strings.Contains(string(raw), `"relay_refused"`) {
				noticed = true
				return saveRefused
			}
			return ""
		})
		r.node.status("side", "idle")
		r.pass(0)
		r.waitFor("the refusal notice to be saved", func() bool { return noticed })
		r.quiet()
		r.p.kill()
		r.node.set(func() { r.node.onTaken = nil; r.node.took = map[string][]proto.Item{} })
		t.Logf("after the stop: %d wait for the receiver, %d for the sender", len(r.queued("side")), len(r.queued("conv_main")))
		r.start().run()
		r.node.status("conv_main", "idle")
		r.pass(0)
		r.recover("conv_main", 5*time.Minute)
		r.judge("TestUnsavedRefusalNotice", once, r.node.arrived("conv_main", "MSG-D"), "how often the sender heard that its message was refused")
	})
}
