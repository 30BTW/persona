package integration_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// owned is a card of conversation side itself, whose result comes to it as a message once side was let go.
func (r *rig) owned() {
	r.fleet = true
	r.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main", "main_machine_id": "server"})
}

// pending is side's own card of tool, once it is saved and waits for the owner.
func (r *rig) pending(tool string) (card proto.Interaction) {
	r.t.Helper()
	r.waitFor("the saved card of "+tool, func() bool {
		list, err := r.pg.Interactions(r.t.Context(), "server", "side", 10)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, rec := range list {
			if rec.Status == "pending" && rec.Interaction.ToolName == tool {
				card = rec.Interaction
			}
		}
		return card.ID != ""
	})
	return card
}

// twice has the owner answer card id, and the result reach side two times: the manager is stopped before it hears
// that side took it, the node restarts, and the transcript shows the line late.
func (r *rig) twice(id, answer string, between func()) {
	r.t.Helper()
	r.node.set(func() {
		r.node.lag = 24 * time.Hour
		r.node.onTaken = func(session, text string) error {
			if session == "side" && strings.Contains(text, id) {
				r.node.set(func() { r.node.onTaken = nil })
				r.p.kill()
			}
			return nil
		}
	})
	if _, err := r.p.svc.Action(r.t.Context(), assistant.Action{Op: "answer", InteractionID: id, Answer: json.RawMessage(answer)}); err != nil {
		r.t.Logf("the owner's answer: %v", err)
	}
	for end := time.Now().Add(40 * time.Second); !r.p.dead.Load() && time.Now().Before(end); {
		r.pass(11 * time.Second)
	}
	if !r.p.dead.Load() {
		r.t.Fatalf("the result never reached side; queued %v", r.queued("side"))
	}
	r.node.restart()
	if between != nil {
		between()
	}
	r.start().run()
	for end := time.Now().Add(40 * time.Second); r.node.arrived("side", id) < 2 && time.Now().Before(end); {
		r.pass(11 * time.Second)
	}
	if n := r.node.arrived("side", id); n != 2 {
		r.t.Fatalf("the result arrived %d time(s), want 2", n)
	}
	r.node.mu.Lock()
	defer r.node.mu.Unlock()
	for _, it := range r.node.took["side"] {
		if strings.Contains(it.Text, id) {
			r.t.Logf("side was given: %.600s", it.Text)
		}
	}
}

// The result of an allowed call arrives twice, both before the first retry, and the conversation retries for each that
// says "retry this call once". Only the first may say so: with an Always answer the same press also leaves a standing
// rule that covers the call, so a second retry would be allowed too (#44214, fault 5).
func TestContinuationArrivesTwice(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct{ name, answer string }{
		{"allowed once", `{"allow":true}`},
		{"always allowed", `{"allow":true,"always":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.owned()
				r.start().run()
				r.pass(0)
				ask := func(id string) <-chan proto.Resolution {
					at := time.Now().UTC()
					out, p := make(chan proto.Resolution, 1), r.p
					go func() {
						reply, err := p.nodeRequest(t.Context(), "interaction.create", map[string]any{"interaction": proto.Interaction{
							ID: id, MachineID: "server", SessionID: "side", Cwd: assistantDir, ExecutionCwd: assistantDir, Kind: proto.IxPermission,
							ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"make ` + mark + `"}`), AlwaysKeys: []string{"make"},
							Detachable: true, Resumable: true, CreatedAt: at, ExpiresAt: at.Add(time.Hour)}})
						res, _ := reply.(proto.Resolution)
						if err != nil && !p.dead.Load() {
							t.Logf("ask %s: %v", id, err)
						}
						out <- res
					}()
					return out
				}
				first := ask("ix_once")
				r.pending("Bash")
				// The owner writes to side, which lets its turn go while the card stays.
				if _, err := r.p.svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "side", Human: true,
					Params: map[string]any{"text": "something else first", "client_msg_id": "owner-1"}}); err != nil {
					t.Fatal(err)
				}
				select {
				case res := <-first:
					if !res.Pending || res.Allow != nil {
						t.Fatalf("the call was not let go: %+v", res)
					}
				case <-time.After(15 * time.Second):
					t.Fatal("the call was never let go")
				}
				r.twice("ix_once", tc.answer, nil)
				allowed := 0
				for n := range r.node.arrived("side", "Retry the same tool now") { // side does as it is told, each time
					id := fmt.Sprintf("ix_retry_%d", n+1)
					out := ask(id)
					select {
					case res := <-out:
						raw, _ := json.Marshal(res)
						t.Logf("NOTE %s %s: %s", t.Name(), id, raw)
						if res.Allow != nil && *res.Allow {
							allowed++
						}
					case <-time.After(3 * time.Second):
						t.Logf("NOTE %s %s: a new card, nothing runs until the owner decides", t.Name(), id)
					}
				}
				r.judge("approval continuation arrived twice/"+tc.name+", the call", once, allowed, "")
			})
		})
	}
}

// An ordinary approval is applied by the manager, and the message only says so. What the owner changed since stays.
func TestAppliedResultArrivesTwice(t *testing.T) {
	needsRunner(t)
	r := newRig(t)
	r.owned()
	p := r.start()
	p.run()
	r.pass(0)
	done := make(chan string, 1)
	go func() {
		res := p.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "side", Name: "persona_settings",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.notes","value":"` + mark + `"}`)})
		done <- res.Content[0].Text
	}()
	card := r.pending("persona_settings")
	select {
	case text := <-done:
		t.Logf("the turn is let go: %.200s", text)
	case <-time.After(100 * time.Second): // approvalInitialWait is 75s
		t.Fatal("the call was never let go")
	}
	notes := func() string {
		var cfg map[string]any
		if _, err := r.pg.Setting(t.Context(), "assistant", &cfg); err != nil {
			t.Fatal(err)
		}
		s, _ := cfg["notes"].(string)
		return s
	}
	applied := 0
	r.twice(card.ID, `{"allow":true}`, func() {
		if notes() == mark {
			applied++
		}
		var cfg map[string]any
		if _, err := r.pg.Setting(t.Context(), "assistant", &cfg); err != nil {
			t.Fatal(err)
		}
		cfg["notes"] = "changed since"
		r.seed("assistant", cfg)
	})
	if notes() != "changed since" {
		applied++
	}
	r.judge("applied approval arrived twice/the change", once, applied, "notes now "+notes())
}
