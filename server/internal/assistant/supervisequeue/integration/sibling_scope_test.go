package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// stopCopy is the task's stop as a manager keeps it while it waits to be told, raised at at.
func (w *scopeWorld) stopCopy(at time.Time) map[string]any {
	return map[string]any{"Todo": stopTask, "Kind": "idle", "Key": w.work.Format(time.RFC3339Nano), "At": at.UTC(), "Detail": stopReason, "Unfinished": true}
}

// A report and a stop of one turn are siblings: once one was told, the other, no later, is not told as well. That is
// kept by agent (#49012's review): what the supervisor was told of one agent makes nothing the task's other agent
// said a late sibling, and a stop nobody can place (the ledger keeps no turn it is of) is no agent's sibling either.
// The agent's own late sibling stays untold, as before.
func TestWhatWasToldOfOneAgentIsNoSiblingOfTheOthers(t *testing.T) {
	for _, c := range []struct {
		name      string
		bare      bool   // no turn on the ledger: the stop is nobody's; else it is stopAgent's
		stopFirst bool   // the stop is told first, then the report; else the report first
		reporter  string // who made the report
		late      int    // how often the later one is told
	}{
		{"the other agent's earlier report after the stop", false, true, scopeOther, 1},
		{"an agent's earlier report after a stop nobody can place", true, true, scopeOther, 1},
		{"a stop nobody can place after an agent's later report", true, false, scopeOther, 1},
		{"the agent's own earlier report after its stop", false, true, stopAgent, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()
				w := newScopeWorld(t)
				if c.bare {
					w = bareScopeWorld(t)
					w.work = w.born.Add(-10 * time.Minute)
				}
				report := w.kept(c.reporter, "question", w.born.Add(-time.Second))
				first, then := report.copy(), w.stopCopy(w.born.Add(-2*time.Second))
				firstWords, thenWords := report.words, stopReason
				if c.stopFirst {
					first, then = w.stopCopy(w.born), report.copy()
					firstWords, thenWords = stopReason, report.words
				}
				w.raise(first)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				if got, early := w.told(firstWords), w.told(thenWords); got != 1 || early != 0 {
					t.Fatalf("the first of the two was told %d times and the second %d, want once and not yet: %q", got, early, w.sentSince(0))
				}
				w.raise(then)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				if got := w.told(thenWords); got != c.late {
					t.Errorf("the one that came later was told %d times, want %d", got, c.late)
				}
				if got := w.told(firstWords); got != 1 {
					t.Errorf("the first of the two was told %d times in the end, want once", got)
				}
				if t.Failed() {
					t.Fatalf("the supervisor got %q", w.sentSince(0))
				}
			})
		})
	}
}

// resumeHub is the hub of a computer that resumes a stopped agent with a first message, and says when it did.
type resumeHub struct {
	assistant.Hub
	agent string
	books *stalledBooks
	took  *int
}

func (h resumeHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	var to struct {
		Resume string `json:"resume_session_id"`
		Prompt string `json:"prompt"`
	}
	if call.Method == assistant.DeviceDevicesList { // a computer the manager reaches: only such a one resumes an agent
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "server", Online: true, Reachable: true}}, "complete": true})
	}
	if _ = json.Unmarshal(call.Params, &to); call.Method != assistant.DeviceSessionStart || to.Resume != h.agent {
		return h.Hub.DeviceCall(ctx, call)
	}
	if to.Prompt != "" && h.books != nil {
		*h.took++
		h.books.armed.Store(true)
	}
	return json.Marshal(map[string]any{"session": proto.Session{SessionID: h.agent, MachineID: "server", Agent: "codex", Cwd: "/code/app",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now().UTC()}})
}

// stopped lists agent as stopped (its computer says the assistant may resume it) or, when it is not, at rest.
func (w *scopeWorld) stopped(agent string, is bool) {
	w.hub.mu.Lock()
	defer w.hub.mu.Unlock()
	for i := range w.hub.sessions {
		if c := &w.hub.sessions[i]; c.SessionID == agent && is {
			c.Status, c.State, c.Capabilities = proto.StatusOffline, proto.StateOffline, &proto.SessionCapabilities{StopCause: proto.StopTaskCompleted}
		} else if c.SessionID == agent {
			c.Status, c.State, c.Capabilities = proto.StatusIdle, proto.StateIdle, nil
		}
	}
}

// resumes is the supervisor resuming agent, which its computer lists as stopped, with a message: the words go with
// the start of its session. It runs again afterwards.
func (w *scopeWorld) resumes(svc *assistant.Service, agent string) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"machine": "server", "session_id": agent, "text": "Go on with the next step.", "resume": true, "resume_why": "The next step needs the existing context"})
	if res := svc.Tool(w.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: rewoundChat, Name: "agent_send", Arguments: raw}); res.IsError {
		w.t.Fatal(toolResultText(res))
	}
	synctest.Wait()
	w.stopped(agent, false)
}

// resumeStore is the store whose first read after the computer's answer is where the manager is held: what it does
// with the answer of a start before the send's bookkeeping begins.
type resumeStore struct {
	stalledStore
	at *string // what the manager was at when it was held
}

func (s resumeStore) held(at string) {
	if s.books.armed.CompareAndSwap(true, false) {
		*s.at = at
		s.books.then()
	}
}

// The store keeps deleted conversations in rows of their own, as Postgres does: the manager then asks it whether the
// session of a start it was just answered still exists, before anything else is done with the answer.
func (s resumeStore) PutConversationDeletion(context.Context, string, string, json.RawMessage) error {
	return nil
}

func (s resumeStore) ConversationDeletion(_ context.Context, _, id string) (json.RawMessage, bool, error) {
	s.held("ask for the deletion of " + id)
	return nil, false, nil
}

func (s resumeStore) ConversationDeletedID(_ context.Context, id string) (bool, error) {
	s.held("ask whether " + id + " was deleted")
	return false, nil
}

// The supervisor resumes a stopped agent with a message: the words go with the start of the session, not with a send
// to it. The cutoff of what that message dealt with is the moment the agent's computer answered the start, as it is
// for a send: a report the resumed turn makes while the bookkeeping of the answer is still under way is told.
func TestAReportMadeWhileAResumeIsBookedIsToldAfterTheMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w := newScopeWorld(t)
		w.stopped(stopAgent, true)
		books, took, heldAt := &stalledBooks{}, 0, ""
		w.with = func(o assistant.Options) assistant.Options {
			o.Hub = resumeHub{o.Hub, stopAgent, books, &took}
			store := o.Store
			o.Store = func() assistant.Store { return resumeStore{stalledStore{store().(keptStore), books}, &heldAt} }
			return o
		}
		w.waiting(true, [2]string{stopAgent, "blocked"})
		before := w.said[0]
		var during scopeReport
		books.then = func() {
			time.Sleep(time.Millisecond) // sleep-ok: the bookkeeping takes a millisecond of the synctest virtual clock
			during = w.kept(stopAgent, "question", time.Now())
		}
		w.life(func(svc *assistant.Service) {
			raw, _ := json.Marshal(map[string]any{"machine": "server", "session_id": stopAgent, "text": "Go on with the next step.", "resume": true, "resume_why": "The next step needs the existing context"})
			if res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: rewoundChat, Name: "agent_send", Arguments: raw}); res.IsError {
				t.Fatal(toolResultText(res))
			}
			synctest.Wait()
		})
		if took != 1 {
			t.Fatalf("the message went with %d starts of the session, want one", took)
		}
		if during.words == "" {
			t.Fatal("the manager read nothing after the computer answered the resume: nothing was held")
		}
		if !strings.HasPrefix(heldAt, "ask ") {
			t.Fatalf("the manager was held at %q, want its first read after the start was answered", heldAt)
		}
		w.more(during.copy())
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(before.words); got != 0 {
			t.Errorf("the report from before the message was told %d times, want it dealt with", got)
		}
		if got := w.told(during.words); got != 1 {
			t.Errorf("the report made while the resume was booked was told %d times, want once", got)
		}
		if t.Failed() {
			t.Fatalf("the supervisor got %q", w.sentSince(0))
		}
	})
}

// scopeNeighbour is a second task of the same supervisor, with its own agent.
const (
	scopeNeighbour      = "todo_neighbour"
	scopeNeighbourAgent = "neighbour"
)

// One message that waits in the queue of a supervisor in a turn tells of two tasks. The supervisor writes to the agent
// of one: its report is dealt with and the message is struck. What the message told of the other task was told to
// nobody: it is gathered again and told, once, whatever kind of signal it is.
func TestADirectiveLeavesWhatAStruckMessageToldOfAnotherTask(t *testing.T) {
	for name, kind := range map[string][2]string{"its blocked report": {"report", "blocked"}, "its stop": {"idle", ""}, "its interrupted turn": {"interrupted", ""}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()
				w := &scopeWorld{stopWorld: &stopWorld{rewoundWorld: newRewoundWorld(t, map[string]string{stopTask: "", scopeNeighbour: ""})}, born: time.Now().UTC()}
				w.fails = map[string]bool{}
				w.agent(stopTask, stopAgent, "")
				w.agent(scopeNeighbour, scopeNeighbourAgent, "")
				own := w.kept(stopAgent, "question", w.born.Add(-2*time.Millisecond))
				const words = "the neighbour task waits for a missing key"
				at := w.born.Add(-time.Millisecond)
				w.raise(own.copy(), map[string]any{"Todo": scopeNeighbour, "Kind": kind[0], "Report": kind[1], "Key": at.Format(time.RFC3339Nano), "At": at,
					"Machine": "server", "Session": scopeNeighbourAgent, "Detail": words, "Unfinished": kind[0] == "idle"})
				w.busy(true)
				w.life(func(svc *assistant.Service) {
					w.passes(svc)
					if queueLenFor(w.st, rewoundChat) == 0 {
						t.Fatalf("nothing waits in the supervisor's queue: %s", w.st.rawSetting(relaySettingKey))
					}
					w.writes(svc, stopAgent)
				})
				w.busy(false)
				if got := w.about(scopeNeighbour, 0) + w.told(own.words); got != 0 {
					t.Fatalf("something went out before the message did: %q", w.sentSince(0))
				}
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				if got := w.told(own.words); got != 0 {
					t.Errorf("the question of the agent written to was told %d times, want it dealt with", got)
				}
				if got := w.about(scopeNeighbour, 0); got != 1 {
					t.Errorf("the other task was told of %d times, want once", got)
				}
				if t.Failed() {
					t.Fatalf("the supervisor got %q", w.sentSince(0))
				}
			})
		})
	}
}

// Withdrawing a queued message that carried one Agent's undelivered notice releases only that Agent's slot and turn
// sibling marker so the notice can be sent again, while preserving another Agent's already-delivered history on the
// same task so its late sibling is still suppressed.
func TestWithdrawingOneAgentsQueuedNoticeKeepsAnotherAgentsDeliveredHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w := newScopeWorld(t)
		w.st.todos = append(w.st.todos, db.TodoRow{ID: scopeNeighbour, Title: "Title of " + scopeNeighbour, Origin: rewoundChat, CreatedAt: w.born, UpdatedAt: w.born})
		w.st.supervision = append(w.st.supervision, db.TodoSupervisionRow{TodoID: scopeNeighbour, Supervisor: rewoundChat, SupervisorSource: "plan", UpdatedAt: w.born})
		w.agent(scopeNeighbour, scopeNeighbourAgent, "")
		// Step 1: Agent A's stop is delivered while the supervisor is idle.
		w.raise(w.stopCopy(w.born))
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(stopReason); got != 1 {
			t.Fatalf("Agent A's stop was told %d times, want once: %q", got, w.sentSince(0))
		}
		// Step 2: While the supervisor is busy, Agent B's report queues alongside another task's report, then a
		// directive to the other task withdraws the queued message before delivery.
		reportB := w.kept(scopeOther, "blocked", w.born.Add(time.Second))
		neighbourAt := w.born.Add(2 * time.Second)
		neighbourWords := "neighbour agent waits for direction"
		w.raise(reportB.copy(), map[string]any{
			"Todo": scopeNeighbour, "Kind": "report", "Report": "question",
			"Key": neighbourAt.Format(time.RFC3339Nano), "At": neighbourAt,
			"Machine": "server", "Session": scopeNeighbourAgent, "Detail": neighbourWords,
		})
		w.busy(true)
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			if queueLenFor(w.st, rewoundChat) != 1 {
				t.Fatalf("want one queued message waiting for the supervisor, got %d", queueLenFor(w.st, rewoundChat))
			}
			w.writes(svc, scopeNeighbourAgent)
		})
		// Step 3: Agent B's withdrawn report is gathered again and delivered once when the supervisor is idle.
		w.busy(false)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(reportB.words); got != 1 {
			t.Errorf("Agent B's withdrawn report was told %d times, want once", got)
		}
		if got := w.told(neighbourWords); got != 0 {
			t.Errorf("the dealt-with neighbour report was told %d times, want 0", got)
		}
		// Step 4: Agent A's late sibling report from the already-delivered stop turn must remain suppressed.
		lateA := w.kept(stopAgent, "question", w.born.Add(-time.Second))
		w.raise(lateA.copy())
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(lateA.words); got != 0 {
			t.Errorf("Agent A's late sibling report was told %d times after Agent B's withdrawal, want 0", got)
		}
		if got := w.told(stopReason); got != 1 {
			t.Errorf("Agent A's stop was told %d times in the end, want once", got)
		}
		if t.Failed() {
			t.Fatalf("the supervisor got %q", w.sentSince(0))
		}
	})
}

// Single-agent tasks keep whole-task sibling markers; withdrawing an undelivered queued message releases both the
// slot and the whole-task sibling marker so the notice is redelivered cleanly without a stale blocker, and once
// delivered its late sibling is still suppressed.
func TestSingleAgentWithdrawnNoticeReleasesMarkerForRedelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w := &scopeWorld{stopWorld: newStopWorld(t), born: time.Now().UTC()}
		w.st.todos = append(w.st.todos, db.TodoRow{ID: scopeNeighbour, Title: "Title of " + scopeNeighbour, Origin: rewoundChat, CreatedAt: w.born, UpdatedAt: w.born})
		w.st.supervision = append(w.st.supervision, db.TodoSupervisionRow{TodoID: scopeNeighbour, Supervisor: rewoundChat, SupervisorSource: "plan", UpdatedAt: w.born})
		w.agent(scopeNeighbour, scopeNeighbourAgent, "")
		// Queue single-agent stop alongside neighbour report, then withdraw via directive to neighbour.
		neighbourAt := w.born.Add(time.Second)
		neighbourWords := "single-agent neighbour waits"
		w.raise(w.stopCopy(w.born), map[string]any{
			"Todo": scopeNeighbour, "Kind": "report", "Report": "question",
			"Key": neighbourAt.Format(time.RFC3339Nano), "At": neighbourAt,
			"Machine": "server", "Session": scopeNeighbourAgent, "Detail": neighbourWords,
		})
		w.busy(true)
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
			if queueLenFor(w.st, rewoundChat) != 1 {
				t.Fatalf("want one queued message, got %d", queueLenFor(w.st, rewoundChat))
			}
			w.writes(svc, scopeNeighbourAgent)
		})
		// Unblock supervisor: the single-agent stop is redelivered once cleanly.
		w.busy(false)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(stopReason); got != 1 {
			t.Errorf("single-agent withdrawn stop was told %d times, want once", got)
		}
		if got := w.told(neighbourWords); got != 0 {
			t.Errorf("dealt-with neighbour report was told %d times, want 0", got)
		}
		// After delivery, a late sibling report from that same turn is still suppressed.
		late := w.kept(stopAgent, "question", w.born.Add(-time.Second))
		w.raise(late.copy())
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if got := w.told(late.words); got != 0 {
			t.Errorf("single-agent late sibling report after delivery was told %d times, want 0", got)
		}
		if t.Failed() {
			t.Fatalf("the supervisor got %q", w.sentSince(0))
		}
	})
}
