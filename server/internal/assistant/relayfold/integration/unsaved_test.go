package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/askround"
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
// It counts as given only once it is saved. When the manager stops before that, the question is open again and the
// owner's next answer arrives; one that was committed without an answer is not queued a second time.
func TestUnsavedOwnerAnswer(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name  string
		stays bool // the manager lives until its next save
		how   string
		alone int // what arrives before the owner answers again
	}{
		{"database error, manager lives", true, saveRefused, 1},
		{"committed without an answer, manager lives", true, saveUnheard, 1},
		{"database error, manager stopped", false, saveRefused, 0},
		{"committed without an answer, manager stopped", false, saveUnheard, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.start()
				todo := r.asked()
				r.node.status("side", "working")
				r.pass(0)
				r.p.onSave(func(key string, value any) string {
					raw, _ := json.Marshal(value)
					if isRelay(key) && strings.Contains(string(raw), "MSG-C") && (r.failed.Load() == 0 || !tc.stays) {
						r.failed.Add(1)
						return tc.how
					}
					return ""
				})
				r.p.decides(todo, "Ship MSG-C")
				r.waitFor("the save to fail", func() bool { return r.failed.Load() > 0 })
				if tc.stays {
					r.waitFor("the answer to count as given", func() bool { return !r.ask().AnsweredAt.IsZero() })
				} else {
					r.quiet()
					r.p.kill()
					if !r.ask().AnsweredAt.IsZero() {
						t.Error("an answer that was never saved counts as given")
					}
					r.claimOver()
				}
				r.start().run()
				r.node.status("side", "idle")
				took := r.recover("side", 5*time.Minute)
				if n := r.node.arrived("side", "MSG-C"); n != tc.alone {
					t.Errorf("arrived %d time(s) before the owner answers again, want %d", n, tc.alone)
				}
				if !tc.stays {
					r.p.decides(todo, "Ship MSG-C")
					r.waitFor("the second answer to count as given", func() bool { return !r.ask().AnsweredAt.IsZero() })
					took += r.recover("side", 5*time.Minute)
				}
				report(t, r, "MSG-C", took)
			})
		})
	}
}

// claimOver is the time a stopped manager's claim on the question keeps other answers out having passed.
func (r *rig) claimOver() {
	r.t.Helper()
	var list []map[string]any
	if _, err := r.pg.Setting(r.t.Context(), "assistant.ask_todos", &list); err != nil || len(list) != 1 || list[0]["claimed_at"] == nil {
		r.t.Fatalf("question records %v, %v", list, err)
	}
	list[0]["claimed_at"] = time.Now().UTC().Add(-time.Hour)
	r.seed("assistant.ask_todos", list)
}

// Side refuses a message for good. The word of it to the conversation that sent it is saved before the message leaves
// the queue, so that the sender hears once whatever is cut, and side never gets the message.
func TestUnsavedRefusalNotice(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name string
		how  string // what the save of the notice does; "" it is saved, and the manager stops before the message is removed
		cut  bool
	}{
		{"notice not saved, manager lives", saveRefused, false},
		{"notice committed without an answer, manager lives", saveUnheard, false},
		{"notice not saved, manager stopped", saveRefused, true},
		{"notice saved, message not removed, manager stopped", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.start()
				r.node.status("conv_main", "working")
				r.node.status("side", "working")
				r.pass(0)
				r.p.say("MSG-D")
				r.node.set(func() {
					r.node.refuse = func(session, _ string) error {
						if session != "side" {
							return nil
						}
						return &rpc.Error{Code: "message_identity_reused", Message: "refused", Data: json.RawMessage(`{"delivered":"none"}`)}
					}
				})
				r.p.onSave(func(key string, value any) string {
					raw, _ := json.Marshal(value)
					switch notice := strings.Contains(string(raw), `"relay_refused"`); {
					case !isRelay(key):
					case tc.how != "" && notice && (r.failed.Load() == 0 || tc.cut):
						r.failed.Add(1)
						return tc.how
					case tc.how == "" && key == queueKey("side") && !waitsFor(raw, "side") && len(r.queued("conv_main")) > 0:
						r.failed.Add(1)
						return saveCut
					}
					return ""
				})
				r.node.status("side", "idle")
				r.pass(0)
				r.waitFor("the cut", func() bool { return r.failed.Load() > 0 })
				if tc.cut {
					r.quiet()
					r.p.kill()
					r.start().run()
				} else {
					for i := 0; i < 6 && len(r.queued("side")) > 0; i++ {
						r.pass(11 * time.Second) // the message is tried, and refused, again
					}
				}
				r.node.status("conv_main", "idle")
				r.recover("side", 5*time.Minute)
				r.recover("conv_main", 5*time.Minute)
				if n, left := r.node.arrived("side", "MSG-D"), len(r.queued("side")); n != 0 || left != 0 {
					t.Errorf("the refused message arrived %d time(s), %d left in the queue", n, left)
				}
				name := t.Name()
				r.judge(name[:strings.LastIndex(name, "/")], once, r.node.arrived("conv_main", "MSG-D"), "how often the sender heard that its message was refused")
			})
		})
	}
}

// waitsFor says whether a saved value of the queue, in either layout, has a message for conversation id.
func waitsFor(raw []byte, id string) bool {
	var doc struct {
		Queue map[string][]json.RawMessage `json:"queue"`
	}
	if json.Unmarshal(raw, &doc) == nil {
		return len(doc.Queue[id]) > 0
	}
	var row struct {
		Queue []json.RawMessage `json:"queue"`
	}
	_ = json.Unmarshal(raw, &row)
	return len(row.Queue) > 0
}

// A written answer whose queue cannot be saved in time is not given: the question asks the owner again where it did
// before, and the next answer arrives once.
func TestAnswerNeverSavedAsksAgain(t *testing.T) {
	old := askround.AnswerSendWait
	askround.AnswerSendWait = time.Second
	t.Cleanup(func() { askround.AnswerSendWait = old })
	r := newRig(t)
	p := r.start()
	todo := r.asked()
	r.node.status("side", "working")
	r.pass(0)
	p.onSave(func(key string, value any) string {
		if raw, _ := json.Marshal(value); isRelay(key) && strings.Contains(string(raw), "MSG-C") {
			r.failed.Add(1)
			return saveRefused
		}
		return ""
	})
	if !p.asksOwner(todo) {
		t.Fatal("the question does not ask the owner to begin with")
	}
	p.decides(todo, "Ship MSG-C")
	if p.asksOwner(todo) {
		t.Fatal("the question still asks while its answer is being sent")
	}
	r.waitFor("the question to ask the owner again", func() bool { return p.asksOwner(todo) })
	if a := r.ask(); r.failed.Load() == 0 || !a.AnsweredAt.IsZero() || !a.ClaimedAt.IsZero() {
		t.Fatalf("%d saves failed, record %+v", r.failed.Load(), a)
	}
	p.onSave(func(string, any) string { return "" })
	p.decides(todo, "Ship MSG-C")
	r.waitFor("the second answer to count as given", func() bool { return !r.ask().AnsweredAt.IsZero() })
	r.node.status("side", "idle")
	r.recover("side", time.Minute)
	if n := r.node.arrived("side", "MSG-C"); n != 1 || p.asksOwner(todo) {
		t.Fatalf("the answer arrived %d time(s), want 1; the question still asks: %v", n, p.asksOwner(todo))
	}
}

// asksOwner says whether to-do id asks the owner in the list the apps read.
func (p *process) asksOwner(id string) bool {
	p.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	out := httptest.NewRecorder()
	p.svc.ServeHTTP(out, req)
	var list struct {
		Todos []struct {
			ID  string          `json:"id"`
			Ask json.RawMessage `json:"ask"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(out.Body.Bytes(), &list); err != nil {
		p.t.Fatalf("to-dos: %d, %v", out.Code, err)
	}
	for _, t := range list.Todos {
		if t.ID == id {
			return len(t.Ask) > 0 && string(t.Ask) != "null"
		}
	}
	p.t.Fatalf("to-do %s is not in the list", id)
	return false
}
