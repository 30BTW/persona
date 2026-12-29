package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const mark = "MSG-X"

// kind is a sort of message: how it comes to wait, through what an app, an Agent or a script really calls.
type kind struct {
	name  string
	class string // what the drill's brief allows: once, atLeastOnce
	to    string // the conversation it waits for, at work until the drill says otherwise
	runs  bool   // it needs what a manager does on its own
	prep  func(r *rig)
	send  func(r *rig)
	// again is the same thing asked for once more after a crash, for a caller that got no answer.
	again func(r *rig)
	// retold: the caller is told that it failed, so nothing arriving is no silent loss, and again counts too.
	retold bool
	// decide answers each of the n notices of a card and returns how often its operation was allowed.
	decide func(r *rig, n int) int
}

func (r *rig) tool(session, name, args string) string {
	r.t.Helper()
	res := r.p.svc.Tool(r.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: session, Name: name, Arguments: json.RawMessage(args)})
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	if res.IsError {
		r.t.Fatalf("%s: %s", name, text)
	}
	return text
}

func (r *rig) card(tool string) (card proto.Interaction) {
	r.t.Helper()
	r.waitFor("the card of "+tool, func() bool {
		r.node.mu.Lock()
		defer r.node.mu.Unlock()
		for _, ix := range r.node.cards {
			if ix.ToolName == tool {
				card = ix
			}
		}
		return card.ID != ""
	})
	return card
}

const ownerQuestion = `{"wait":false,"decision_scope":"owner","why_owner":"priority","prior_decision":"none","new_context":"Tests passed","questions":[{"question":"Ship ` + mark + ` now?","recommend":"Ship","options":[{"label":"Ship"},{"label":"Wait"}]}]}`

func (r *rig) answers(id string) error {
	_, err := r.p.svc.Action(r.t.Context(), assistant.Action{Op: "answer", InteractionID: id, Answer: json.RawMessage(`{"answers":{"Ship ` + mark + ` now?":"Ship"}}`)})
	return err
}

func (r *rig) deployFailed(fingerprint string) string {
	r.t.Helper()
	raw, _ := json.Marshal(assistantwire.DeploymentFailure{Batch: "batch", Stage: "verify", Log: "/tmp/deploy.log", Fingerprint: fingerprint,
		Summary: "failure " + fingerprint, Target: assistantwire.DeploymentFailureTargetMain})
	reply, _, err := r.p.svc.NodeAnswer(r.t.Context(), "server", assistantwire.MethodDeploymentFailure, raw)
	if err != nil {
		return err.Error()
	}
	out, _ := reply.(map[string]string)
	return out["status"]
}

// supervised makes a task that waits for the main conversation's review.
func (r *rig) supervised() {
	at := time.Now().UTC().Add(-7 * time.Hour)
	if err := r.pg.CreateTodo(r.t.Context(), db.TodoRow{ID: "todo_1", Title: "Check " + mark, CreatedAt: at, UpdatedAt: at}); err != nil {
		r.t.Fatal(err)
	}
	r.review("pending_review")
}

func (r *rig) review(state string) {
	at := time.Now().UTC().Add(-7 * time.Hour)
	if err := r.pg.PutTodoSupervision(r.t.Context(), db.TodoSupervisionRow{TodoID: "todo_1", Supervisor: "conv_main", State: state, UpdatedAt: at}); err != nil {
		r.t.Fatal(err)
	}
}

var (
	conversationMessage = kind{name: "message from another conversation", class: atLeastOnce, to: "side", send: func(r *rig) {
		args, _ := json.Marshal(map[string]string{"id": "side", "text": mark})
		if res := r.p.svc.Tool(r.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "conversation_send", Arguments: args}); res.IsError {
			r.t.Logf("the sender is told that it was not sent: %+v", res.Content)
		}
	}}
	approvalResult = kind{name: "approval result", class: once, to: "side", runs: true, prep: func(r *rig) { r.approval(mark) }, send: func(*rig) {}}
	questionAnswer = kind{name: "answer to a question", class: once, to: "side", runs: true, retold: true,
		send: func(r *rig) {
			r.node.status("side", "idle")
			r.tool("side", "ask_user", ownerQuestion)
			r.seen = r.card("ask_user").ID
			r.node.status("side", "working")
			r.pass(0)
			if err := r.answers(r.seen); err != nil {
				r.toldFailed = true
				r.t.Logf("the owner is told that the answer failed: %v", err)
			}
		},
		again: func(r *rig) {
			err := r.answers(r.seen)
			for end := time.Now().Add(5 * time.Second); err != nil && r.toldFailed && time.Now().Before(end); time.Sleep(50 * time.Millisecond) { // sleep-ok: a new manager puts the question back when it publishes
				err = r.answers(r.seen)
			}
			if err != nil {
				r.t.Logf("the answer given once more: %v", err)
			}
		}}
	// The notice of a card may repeat (restoreRoute tells it again on purpose); the answer to it may not.
	routedCard = kind{name: "card handed over", class: atLeastOnce, to: "conv_main",
		decide: func(r *rig, n int) int {
			for i := range n {
				text, failed := r.reviews(true)
				if failed != (i > 0) || failed && !strings.Contains(text, "already answered") {
					r.t.Errorf("answer %d of the reviewer: %q", i+1, text)
				}
				r.quiet()
			}
			return int(r.allowed.Load())
		},
		prep: func(r *rig) {
			r.fleet = true
			r.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main", "main_machine_id": "server", "agent_card_supervision": "all"})
			r.node.set(func() {
				r.node.sessions = append(r.node.sessions, proto.Session{SessionID: "worker", MachineID: "server", Title: "worker", Agent: "claude", Cwd: "/code/app", Status: proto.StatusWorking, UpdatedAt: r.clock.Now()})
			})
		},
		send: func(r *rig) {
			// An Agent's permission card, asked by a hook that connects again after a restart. It goes to the main
			// conversation, which decides it.
			at := time.Now().UTC()
			r.seen = "ix_card"
			r.hookCard = proto.Interaction{ID: r.seen, MachineID: "server", SessionID: "worker", Kind: proto.IxPermission, ToolName: "Bash", Summary: mark,
				ToolInput: json.RawMessage(`{"command":"make ` + mark + `"}`), Resumable: true, CreatedAt: at, ExpiresAt: at.Add(time.Hour)}
			r.hookAsks()
		}}
	quietWake = kind{name: "quiet message woken on time", class: atLeastOnce, to: "side", runs: true,
		prep: func(r *rig) {
			old := keptwatch.MinWakeBy
			keptwatch.MinWakeBy = time.Millisecond
			r.t.Cleanup(func() { keptwatch.MinWakeBy = old })
		},
		send: func(r *rig) {
			r.tool("conv_main", "conversation_send", `{"id":"side","text":"`+mark+`","wake":false,"wake_by":"100ms"}`)
		}}
	supervision = kind{name: "supervision that still holds", class: atLeastOnce, to: "conv_main", prep: (*rig).supervised,
		send: func(r *rig) {
			at := time.Now().UTC().Add(-time.Hour)
			raw, _ := json.Marshal([]map[string]any{{"Todo": "todo_1", "Kind": "review", "Key": "key-1", "At": at}})
			if _, err := r.p.svc.QueueWake(r.t.Context(), "conv_main", "supervise", "Supervision", "supervise", "", "digest "+mark, at, string(raw)); err != nil {
				r.t.Logf("the watch is told that the signal is not queued: %v", err)
			}
		}}
	deployFailure = kind{name: "deployment failure", class: once, to: "conv_main",
		send:  func(r *rig) { r.t.Logf("report: %s", r.deployFailed(mark)) },
		again: func(r *rig) { r.t.Logf("report once more: %s", r.deployFailed(mark)) }}
)

// reviews is the main conversation deciding the card handed to it, and what it is told.
func (r *rig) reviews(allow bool) (text string, failed bool) {
	r.t.Helper()
	args, _ := json.Marshal(map[string]any{"machine": "server", "session_id": "worker", "interaction_id": r.seen, "allow": allow, "reason": "decided"})
	res := r.p.svc.Tool(r.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "interaction_answer", Arguments: args})
	return res.Content[0].Text, res.IsError
}

func (r *rig) begin(k kind) {
	r.t.Helper()
	if k.prep != nil {
		k.prep(r)
	}
	r.node.status(k.to, "working")
	r.launch(k, r.start)
}

func (r *rig) launch(k kind, start func() *process) {
	p := start()
	if k.runs {
		p.run()
	}
	if r.hookCard.ID != "" {
		r.hookAsks()
	}
	r.pass(0)
}

// waits sends k and leaves it saved in the queue.
func (r *rig) waits(k kind) {
	r.t.Helper()
	r.begin(k)
	k.send(r)
	r.waitFor("the message to be saved", func() bool { return len(r.queued(k.to)) == 1 })
	r.quiet()
}

// goes has the receiver free, and waits until the manager stopped.
func (r *rig) goes(k kind) {
	r.t.Helper()
	r.node.status(k.to, "idle")
	r.pass(0)
	r.waitFor("the manager to stop", r.p.dead.Load)
}

// hookAsks is the Agent's hook asking for r.hookCard, as it does again when its manager comes back. It returns once that
// manager has the card, or turned the hook away: before, nobody can answer it.
func (r *rig) hookAsks() {
	p, ix := r.p, r.hookCard
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if reply, err := p.nodeRequest(ctx, "interaction.create", map[string]any{"interaction": ix}); ctx.Err() == nil && !p.dead.Load() {
			raw, _ := json.Marshal(reply)
			if res, ok := reply.(proto.Resolution); ok && res.Allow != nil && *res.Allow {
				r.allowed.Add(1)
			}
			r.t.Logf("NOTE the Agent's hook is answered: %s, %v", raw, err)
		}
	}()
	r.t.Cleanup(func() { stop(); <-done })
	r.waitFor("the manager to have the card of the hook", func() bool {
		select {
		case <-done: // the hook was turned away
			return true
		default:
			return strings.Contains(r.tool("conv_main", "agents_list", `{}`), ix.ID)
		}
	})
}

// cutTaken stops the manager once side has taken k, before it hears so.
func (r *rig) cutTaken(k kind) {
	r.node.set(func() {
		r.node.onTaken = func(session, text string) error {
			if session == k.to && strings.Contains(text, mark) {
				r.node.set(func() { r.node.onTaken = nil })
				r.p.kill()
			}
			return nil
		}
	})
}

// told waits until k's notice came as often as it does today in cell, so that no answer goes ahead of the last one. A
// notice that does not come is for judge to report.
func (r *rig) told(k kind, cell string) {
	times, noted := today[cell]
	if !noted {
		times = 1
	}
	for end := time.Now().Add(15 * time.Second); r.node.arrived(k.to, mark) < times && time.Now().Before(end); {
		r.pass(0)
	}
	r.quiet()
}

// queues says whether a saved value has k waiting in the queue, in either layout.
func queues(value any) bool {
	raw, _ := json.Marshal(value)
	var doc struct {
		Queue json.RawMessage `json:"queue"`
	}
	_ = json.Unmarshal(raw, &doc)
	return strings.Contains(string(doc.Queue), mark)
}

// queueKey is the setting that holds the queue of conversation id in the layout under test.
func queueKey(id string) string {
	if os.Getenv("PERSONA_RELAY_ROW_WRITES") == "1" {
		return rowPrefix + id
	}
	return relayKey
}

// failSave makes hook: the saves of k's queue go as how while still says so. It counts them in r.failed.
func (r *rig) failSave(k kind, how string, still func(value any) bool) func(string, any) string {
	return func(key string, value any) string {
		if key != queueKey(k.to) || !still(value) {
			return ""
		}
		r.failed.Add(1)
		return how
	}
}

// removal is a save that takes k off the queue after it went in.
func (r *rig) removal(k kind) func(any) bool {
	return func(value any) bool { return r.node.arrived(k.to, mark) > 0 && !queues(value) }
}

func (r *rig) failsOnce(still func(any) bool) func(any) bool {
	return func(value any) bool { return r.failed.Load() == 0 && still(value) }
}

// unsaved sends k while its queue cannot be saved, and stops the manager.
func (r *rig) unsaved(k kind, how string) {
	r.t.Helper()
	r.hook = r.failSave(k, how, queues)
	r.begin(k)
	k.send(r)
	r.waitFor("the save to fail", func() bool { return r.failed.Load() > 0 })
	r.quiet()
	r.p.kill()
	r.launch(k, r.start)
}

// points are the moments a manager is stopped at. Each leaves the rig with a new manager, and k's message where that left it.
var points = []struct {
	name string
	do   func(r *rig, k kind)
}{
	{"1 queued, not sent", func(r *rig, k kind) {
		r.waits(k)
		r.p.kill()
		r.launch(k, r.start)
	}},
	{"2a answer lost, node up", func(r *rig, k kind) {
		r.waits(k)
		r.cutTaken(k)
		r.goes(k)
		r.launch(k, r.start)
	}},
	{"2b answer lost, node restarted", func(r *rig, k kind) {
		r.waits(k)
		r.cutTaken(k)
		r.goes(k)
		r.node.restart()
		r.launch(k, r.start)
	}},
	{"2c answer lost, node restarted, transcript 60s late", func(r *rig, k kind) {
		r.waits(k)
		r.cutTaken(k)
		r.node.set(func() { r.node.lag = time.Minute })
		r.goes(k)
		r.node.restart()
		r.launch(k, r.start)
	}},
	{"2d stopped before the node took it", func(r *rig, k kind) {
		r.waits(k)
		r.node.set(func() {
			r.node.onSend = func(session, text string) bool {
				if session != k.to || !strings.Contains(text, mark) {
					return true
				}
				r.node.set(func() { r.node.onSend = nil })
				r.p.kill()
				return false
			}
		})
		r.goes(k)
		r.launch(k, r.start)
	}},
	{"3 delivered, removal not saved", func(r *rig, k kind) {
		r.waits(k)
		r.p.onSave(r.failSave(k, saveCut, r.removal(k)))
		r.goes(k)
		r.launch(k, r.start)
	}},
	{"4a removal refused by the database, manager lives", func(r *rig, k kind) {
		r.waits(k)
		r.p.onSave(r.failSave(k, saveRefused, r.failsOnce(r.removal(k))))
	}},
	{"4b removal saved, answer lost, manager lives", func(r *rig, k kind) {
		r.waits(k)
		r.p.onSave(r.failSave(k, saveUnheard, r.failsOnce(r.removal(k))))
	}},
	{"4c queueing refused by the database, manager stopped", func(r *rig, k kind) {
		r.unsaved(k, saveRefused)
	}},
	{"4d queued, answer lost, manager stopped", func(r *rig, k kind) {
		r.unsaved(k, saveUnheard)
	}},
	{"6 restart after everything was saved", func(r *rig, k kind) {
		r.waits(k)
		r.node.status(k.to, "idle")
		r.pass(0)
		r.recover(k.to, time.Minute)
		r.p.kill()
		r.launch(k, r.start)
	}},
	{"5 lease handed over during the send", func(r *rig, k kind) {
		if k.prep != nil {
			k.prep(r)
		}
		r.node.status(k.to, "working")
		r.launch(k, func() *process { return r.lead("first") })
		k.send(r)
		r.waitFor("the message to be saved", func() bool { return len(r.queued(k.to)) == 1 })
		r.quiet()
		taken, answer := make(chan struct{}), make(chan struct{})
		r.node.set(func() {
			r.node.onTaken = func(session, text string) error {
				if session == k.to && strings.Contains(text, mark) {
					r.node.set(func() { r.node.onTaken = nil })
					close(taken)
					<-answer
				}
				return nil
			}
		})
		old := r.p
		r.node.status(k.to, "idle")
		old.svc.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.node.list()})
		<-taken
		r.launch(k, func() *process { return r.lead("second") })
		close(answer) // the first manager hears that it went in only now, and may write nothing any more
		r.pass(0)
		old.kill()
	}},
}

// The quiet message is saved in the queue first and taken off its own table after that. The manager stops in between. The
// next one must not queue it a second time: with a row per conversation that copy blocked the queue (#44214).
func TestQuietWakeCutBetweenItsTwoSaves(t *testing.T) {
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		k := quietWake
		r.hook = func(key string, _ any) string {
			if key == "later" && len(r.queued(k.to)) > 0 {
				r.failed.Add(1)
				return saveCut
			}
			return ""
		}
		r.begin(k)
		k.send(r)
		r.waitFor("the manager to stop between the saves", r.p.dead.Load)
		r.launch(k, r.start)
		r.node.status(k.to, "idle")
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
			r.pass(0)
		}
		if left := len(r.queued(k.to)); left != 0 {
			t.Errorf("%d left in the queue after the restart, want 0", left)
		}
		if _, err := r.p.svc.QueueWake(t.Context(), k.to, "conv_main", "Main", "conversation_send", "", "LATER", time.Now()); err != nil {
			t.Fatal(err)
		}
		for range 6 {
			r.pass(11 * time.Second)
		}
		if n, left := r.node.arrived(k.to, "LATER"), len(r.queued(k.to)); n != 1 || left != 0 {
			t.Errorf("a message queued behind it arrived %d time(s) in 66s with %d left, want 1 with 0", n, left)
		}
		r.judge("quiet message woken on time/3b queue saved, quiet message not removed", k.class, r.node.arrived(k.to, mark), "")
	})
}

// sample is the part of TestMatrix that runs without the runner.
var sample = map[string]bool{
	"approval result/2b answer lost, node restarted":                            true,
	"answer to a question/4c queueing refused by the database, manager stopped": true,
}

func TestMatrix(t *testing.T) {
	for _, k := range []kind{approvalResult, questionAnswer, routedCard, quietWake, supervision, conversationMessage, deployFailure} {
		for _, at := range points {
			if !full && !sample[k.name+"/"+at.name] {
				continue
			}
			t.Run(k.name+"/"+at.name, func(t *testing.T) {
				layouts(t, func(t *testing.T) {
					r := newRig(t)
					at.do(r, k)
					r.node.status(k.to, "idle")
					if k.name == quietWake.name { // a wake that failed is tried again after 5s
						for end := time.Now().Add(12 * time.Second); time.Now().Before(end) && r.node.arrived(k.to, mark) == 0 && len(r.queued(k.to)) == 0; {
							r.pass(0)
						}
					}
					took := r.recover(k.to, 5*time.Minute)
					if strings.HasPrefix(at.name, "3") || strings.HasPrefix(at.name, "4") {
						if r.failed.Load() == 0 {
							t.Fatal("the drill never made a save fail")
						}
					}
					note := fmt.Sprintf("from a receipt %d, still queued %d, settled in %s", r.node.repeats, len(r.queued(k.to)), took)
					if k.decide != nil {
						r.told(k, k.name+"/"+at.name)
					}
					n := r.node.arrived(k.to, mark)
					if k.again != nil {
						k.again(r)
						r.recover(k.to, 5*time.Minute)
						note += fmt.Sprintf(", %d once the caller tried again", r.node.arrived(k.to, mark))
					}
					class := k.class
					if r.toldFailed && n == 0 {
						class = onceOrShown
					}
					r.judge(k.name+"/"+at.name, class, n, note)
					if k.retold {
						r.judge(k.name+"/"+at.name+", answered again", k.class, r.node.arrived(k.to, mark), "")
					}
					if k.decide != nil && n > 0 {
						r.judge(k.name+"/"+at.name+", the answer", once, k.decide(r, n), fmt.Sprintf("answered %d time(s)", n))
					}
				})
			})
		}
	}
}
