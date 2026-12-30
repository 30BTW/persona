package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// What may happen to a supervised task with two agents, one letter each. The first agent's turn on the task ended and
// was judged (round 1), and it stays open; the second is linked the first time it starts (#42817).
const (
	roundOpStartFirst  = 'a' // the first agent starts a turn
	roundOpEndFirst    = 'A' // the first agent's turn ends cleanly, and the manager hears it
	roundOpCutFirst    = 'i' // the first agent is interrupted and stays open; the manager hears it
	roundOpStartSecond = 'b' // the second agent starts a turn
	roundOpEndSecond   = 'B' // the second agent's turn ends cleanly, and the manager hears it
	roundOpCutSecond   = 'j' // the second agent is interrupted and stays open; the manager hears it
	roundOpStopSecond  = 'k' // the second agent is interrupted and its runtime ends: only the sweep sees it at rest
	roundOpQuietSecond = 'q' // the second agent's turn ends cleanly, unheard: only the sweep sees it
	roundOpSweep       = 'p' // time passes: the manager's sweep comes by
	roundOpRework      = 'r' // the supervisor sends the judged round back for rework
	roundOpRestart     = 'x' // the manager ends and another starts on the same database
	roundOps           = "aAibBjkqpr"

	roundStep  = 2 * time.Second  // what an event's own handling takes at most: the settle delay, the gathering of its message
	roundSweep = 31 * time.Second // the manager's sweep comes by once
)

// roundModel is what must have become of the task's rounds, worked out from what happened alone: it knows nothing of
// the manager's ledger, its record of where a round starts or what it read of a transcript. A round opens when an
// agent starts after a judgment, and only an end from that round ends it: once every agent rests, a turn that ended
// cleanly within the round is judged, and an interruption with no such turn beside it leaves the round open and is
// told.
//
// How often it is told is the manager's rule for what it says of an agent's stop, not this model's own: what was said
// last of one agent's interruption is kept for as long as the task is open, until its words or its state change
// (supervisequeue.IsKeptUntilChange, kind "interrupted"), and a new turn, a later round and time are no change (the
// fingerprint in supervise_dedup.go leaves them out on purpose: "a new turn or a periodic sweep is not new
// information when the last summary is unchanged"). An interruption here always has the same words. So each agent's
// interruption is told once, the first time it is an open round's last word (the end that came last, with every
// agent at rest), and the number of messages must be exactly the number of agents that happened to.
type roundModel struct {
	open    bool    // a round is open: an agent started since the last judgment
	pending bool    // the last round was judged, and its review is not answered
	working [2]bool // the agent is in a turn
	clean   [2]bool // its last turn ended cleanly within the open round
	cut     [2]bool // its last turn was interrupted within the open round
	halted  [2]bool // its last turn was interrupted in a round that the other agent's clean end closed (can)
	judged  int     // rounds judged since round 1
	last    int     // the agent whose turn ended last
	said    string  // agents in the order their interruptions were first told ("a" or "b" for each)
	// unseen: the open round's interruption is that of an agent left alone (the other one was halted, and is no
	// agent of the task's rounds any more) whose runtime ended with nobody hearing it. No older agent's turn stands
	// beside it, so nothing here says who is told: the round is held open, as it was before #42817.
	unseen bool
}

// can reports whether op can happen now: an agent in a turn does not start one, one at rest ends none, and only a
// judged round is sent back. An agent that was interrupted in a round the other agent's clean end closed does not
// start again here: what its next start opens is another question than which work a round is judged by (found by
// the property below, as the manager was before #42817: no round opens), and this model does not answer it.
func (m *roundModel) can(op rune) bool {
	switch op {
	case roundOpStartFirst:
		return !m.working[0] && !m.halted[0]
	case roundOpEndFirst, roundOpCutFirst:
		return m.working[0]
	case roundOpStartSecond:
		return !m.working[1] && !m.halted[1]
	case roundOpEndSecond, roundOpCutSecond, roundOpStopSecond, roundOpQuietSecond:
		return m.working[1]
	case roundOpRework:
		return m.pending && !m.open
	}
	return true
}

func (m *roundModel) starts(i int) {
	m.open, m.pending, m.working[i], m.clean[i], m.cut[i], m.unseen = true, false, true, false, false, false
}

func (m *roundModel) ends(i int, clean bool) {
	m.working[i], m.clean[i], m.cut[i], m.last = false, clean, !clean, i
}

// looked is the manager having looked at the task with every event handled.
func (m *roundModel) looked() {
	switch {
	case !m.open || m.working[0] || m.working[1]:
	case m.clean[0] || m.clean[1]:
		m.judged++
		m.halted[0], m.halted[1] = m.halted[0] || m.cut[0], m.halted[1] || m.cut[1]
		m.open, m.pending, m.clean, m.cut = false, true, [2]bool{}, [2]bool{}
	case !m.cut[m.last] || m.unseen:
	default:
		if agent := "ab"[m.last : m.last+1]; !strings.Contains(m.said, agent) {
			m.said += agent
		}
	}
}

// interrupted reports whether the open round's last word is an interruption.
func (m *roundModel) interrupted() bool {
	return m.open && !m.working[0] && !m.working[1] && !m.clean[0] && !m.clean[1] && (m.cut[0] || m.cut[1])
}

// olderAgentFirstRow is the first agent's row: open and idle since at.
func olderAgentFirstRow(id string, at time.Time, rev int64) proto.Session {
	return proto.Session{
		SessionID: id, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: at, Rev: rev,
	}
}

// roundJudge is the model the manager asks for its judgments. It lives outside the tests' fake time, and closes each
// connection after its answer so that no connection is left waiting where the fake clock cannot pass.
type roundJudge struct {
	srv   *httptest.Server
	key   string
	calls atomic.Int32
}

func newRoundJudge(t *testing.T) *roundJudge {
	t.Helper()
	j := &roundJudge{key: filepath.Join(t.TempDir(), "judge.key")}
	if err := os.WriteFile(j.key, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	j.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), "verdict") {
			j.calls.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []any{map[string]any{"type": "text", "text": `{"verdict":"done","reason":"all criteria verified"}`}},
			"stop_reason": "end_turn",
		})
	}))
	j.srv.Config.SetKeepAlivesEnabled(false)
	j.srv.Start()
	t.Cleanup(j.srv.Close)
	// The resolver keeps one process-wide channel, made at its first lookup: made here, it belongs to no fake time.
	_, _ = net.DefaultResolver.LookupIPAddr(context.Background(), "localhost")
	return j
}

// hub is a hub of this package's kind whose model is the judge.
func (j *roundJudge) hub() *rrHub {
	h := &settleIntegrationHub{
		resumeFakeHub: newResumeFakeHub(),
		itemsBySess:   map[string][]proto.Item{},
		errMachines:   map[string]error{},
		connected:     map[string]time.Time{},
	}
	for _, machine := range []string{"server", "box", "box2"} {
		h.connected[machine] = time.Now().Add(-time.Hour)
	}
	h.hello.Models.AI = ai.Config{BaseURL: j.srv.URL, APIKeyFile: j.key, Model: "fake"}
	return &rrHub{settleIntegrationHub: h, retainedMachine: map[string]bool{}}
}

// roundAgent is one agent of the world: its row as its computer lists it and its transcript.
type roundAgent struct {
	machine string
	row     proto.Session
	items   []proto.Item
	skew    time.Duration // how far its computer's clock is from the manager's
	at      time.Time     // its computer's clock at its latest event
	linked  bool
}

// roundWorld is a supervised task and its two agents on a manager with an in-memory store, in fake time.
type roundWorld struct {
	t      *testing.T
	s      *assistant.Service
	hub    *rrHub
	judge  *roundJudge
	store  assistant.Store
	todoID string
	agents [2]*roundAgent
	turns  int
	end    func() // ends the manager now running
}

// supervisorTakesHub is a hub whose supervisor conversation writes what is sent to it into its transcript, as a
// runtime does with a message it took: the manager counts a supervision message as delivered once it reads it there,
// and holds what comes after it until then.
type supervisorTakesHub struct {
	*rrHub
	mu   sync.Mutex
	said []proto.Item
}

func (h *supervisorTakesHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	out, err := h.rrHub.DeviceCall(ctx, p)
	if err == nil && (p.Method == assistantwire.DeviceSessionSendOnce || p.Method == assistantwire.DeviceAssistantSend) {
		var m struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		raw, _ := json.Marshal(p.Params)
		if json.Unmarshal(raw, &m) == nil && m.SessionID == "main0001" {
			h.mu.Lock()
			h.said = append(h.said, proto.Item{ID: fmt.Sprintf("said-%d", len(h.said)), Role: "user", Kind: proto.KindText, Text: m.Text, TS: time.Now().UTC()})
			h.rrHub.setItems("main0001", h.said...)
			h.mu.Unlock()
		}
	}
	return out, err
}

// newRoundWorld is a task the main conversation handed to the first agent, whose turn on it ended and was judged
// (round 1), with the manager's own loop running. The second agent lives on machine, whose clock is skew away from
// the manager's. It may only be called in fake time.
func newRoundWorld(t *testing.T, judge *roundJudge, store assistant.Store, machine string, skew time.Duration) *roundWorld {
	t.Helper()
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "assistant.task_turns", map[string]any{"since": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	hub := judge.hub()
	hub.devices = append(hub.devices, assistant.Device{ID: "box2", Name: "Box2", Online: true, Reachable: true})
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	firstID := "01a27900-parent"
	w := &roundWorld{t: t, hub: hub, judge: judge, store: store}
	now := time.Now().UTC()
	w.agents[0] = &roundAgent{machine: "box", at: now, linked: true, row: olderAgentFirstRow(firstID, now, 10)}
	w.agents[0].items = closedCodexItems(now, "turn-1", "Round 1 done.") // as the task was handed over
	second := olderAgentFirstRow("01a27903-second-agent", now.Add(skew), 1)
	second.MachineID, second.Title = machine, "Round 2 worker"
	w.agents[1] = &roundAgent{machine: machine, skew: skew, at: now.Add(skew), row: second}
	hub.setItems(firstID, w.agents[0].items...)
	w.manager()
	w.publish()
	if _, err := runToolOn(t, w.s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": firstID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, w.s, http.MethodGet, "/api/v1/todos", nil)
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); code != http.StatusOK || err != nil || len(list.Todos) != 1 {
		t.Fatalf("GET /api/v1/todos = %d with %d to-dos: %v", code, len(list.Todos), err)
	}
	w.todoID = list.Todos[0].ID
	w.publish()
	w.runs()
	w.spend(roundStep)
	w.starts(0)
	w.spend(roundStep)
	w.ends(0, true, false, true)
	w.spend(roundStep)
	w.sweeps()
	if state := readStaleTodo(t, w.s, w.todoID).Supervision.State; state != "pending_review" || judge.calls.Load() == 0 {
		t.Fatalf("round 1 was not judged: state %q", state)
	}
	return w
}

// manager starts a manager on the world's hub and store.
func (w *roundWorld) manager() {
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: w.hub.settleIntegrationHub}
	w.s = newService(assistant.Options{
		Hub:     &supervisorTakesHub{rrHub: w.hub},
		Devices: &rrDevices{settleIntegrationDevices: base, rr: w.hub},
		Store:   func() assistant.Store { return w.store },
		Logf:    safeTestLogf(w.t),
	})
}

// runs starts the loop of the world's manager, which sweeps the supervised tasks at its start and every 30 seconds.
func (w *roundWorld) runs() {
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	svc := w.s
	go func() { defer close(done); svc.Run(ctx) }()
	w.end = func() {
		cancel()
		<-done
		svc.Close()
	}
}

// spend lets d of the fake time pass, and what comes due in it finish.
func (w *roundWorld) spend(d time.Duration) {
	time.Sleep(d) // sleep-ok: advances only the synctest virtual clock
	synctest.Wait()
}

// publish lists the linked agents' rows on their computers, as the hub lists them and as the nodes report them.
func (w *roundWorld) publish() {
	rows := map[string][]proto.Session{"box": nil}
	for _, a := range w.agents {
		if a.linked {
			rows[a.machine] = append(rows[a.machine], a.row)
		}
	}
	for machine, list := range rows {
		w.hub.setSessions(machine, list...)
		rr5NodeSessions(w.s, machine, list...)
	}
}

func (w *roundWorld) ref(i int) assistant.SessionRef {
	return assistant.SessionRef{MachineID: w.agents[i].machine, SessionID: w.agents[i].row.SessionID}
}

// tick moves agent i's row on: a later time on its computer's clock and a higher revision.
func (w *roundWorld) tick(i int, status, state string) {
	a := w.agents[i]
	if now := time.Now().UTC().Add(a.skew); now.After(a.at) {
		a.at = now
	} else {
		a.at = a.at.Add(time.Millisecond)
	}
	a.row.Status, a.row.State, a.row.UpdatedAt, a.row.Rev = status, state, a.at, a.row.Rev+1
}

// starts is agent i starting a turn; the second agent is linked the first time.
func (w *roundWorld) starts(i int) {
	w.t.Helper()
	a := w.agents[i]
	if a.row.Status == proto.StatusOffline { // its runtime had ended: the session is resumed
		rev := a.row.Rev
		a.row = olderAgentFirstRow(a.row.SessionID, a.at, rev)
		a.row.MachineID, a.row.Title = a.machine, "Round 2 worker"
	}
	w.tick(i, proto.StatusWorking, proto.StateWorking)
	if !a.linked {
		a.linked = true
		w.publish()
		if code, body := resumeHTTPJSON(w.t, w.s, http.MethodPut, "/api/v1/todos/"+w.todoID+"/agents/"+a.machine+"/"+a.row.SessionID, nil); code != http.StatusOK {
			w.t.Fatalf("PUT link the second agent = %d: %s", code, body)
		}
	}
	w.publish()
	w.s.TurnStarted(w.t.Context(), w.ref(i))
}

// ends is agent i's turn ending: cleanly or interrupted, its runtime ended with it or not, heard by the manager or not.
func (w *roundWorld) ends(i int, clean, stopped, heard bool) {
	w.t.Helper()
	a := w.agents[i]
	w.turns++
	w.tick(i, proto.StatusIdle, proto.StateIdle)
	id := fmt.Sprintf("world-%d", w.turns)
	if clean {
		a.items = append(a.items, closedCodexItems(a.at, id, "Reply "+id)...)
	} else {
		a.items = append(a.items, abortedCodexItems(a.at, id, "Interrupted "+id)...)
	}
	w.hub.setItems(a.row.SessionID, a.items...)
	if stopped {
		a.row = stoppedRow(a.machine, a.row.SessionID, a.row.Title, "codex", false, "", a.at, a.row.Rev)
	}
	w.publish()
	if heard {
		w.s.TurnEnded(w.t.Context(), w.ref(i))
	}
}

// sweeps lets the manager's sweep pass over the task once more.
func (w *roundWorld) sweeps() { w.spend(roundSweep) }

// restarts ends the manager and starts another on the same store; the nodes report their rows to it.
func (w *roundWorld) restarts() {
	w.t.Helper()
	w.end()
	w.manager()
	w.publish()
	w.runs()
	w.spend(roundStep)
}

// toldInterrupted names each interruption's agent in delivery order. Both agents can share a computer.
func (w *roundWorld) toldInterrupted() (said string) {
	w.hub.resumeFakeHub.mu.Lock()
	defer w.hub.resumeFakeHub.mu.Unlock()
	for _, m := range w.hub.resumeFakeHub.sends {
		text := fmt.Sprint(m["text"])
		if m["session_id"] != "main0001" || !strings.Contains(text, w.todoID) || !strings.Contains(text, "signal=interrupted") {
			continue
		}
		switch {
		case strings.Contains(text, "session_id="+w.ref(0).SessionID[:8]):
			said += "a"
		case strings.Contains(text, "session_id="+w.ref(1).SessionID[:8]):
			said += "b"
		default:
			said += "?"
		}
	}
	return said
}

// interruptedReceipts checks both parts of the run identity, including when a sweep found its end.
func (w *roundWorld) interruptedReceipts() (counts [2]int) {
	rows, err := w.store.Feed(w.t.Context(), "", time.Time{}, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, row := range rows {
		if row.Kind != "receipt" || row.Ref != w.todoID {
			continue
		}
		var body struct {
			assistant.SessionRef
			State string
		}
		if err := json.Unmarshal(row.Body, &body); err != nil {
			w.t.Fatal(err)
		}
		if body.State == "interrupted" {
			switch body.SessionRef {
			case w.ref(0):
				counts[0]++
			case w.ref(1):
				counts[1]++
			default:
				w.t.Fatalf("interrupted receipt for unknown run %s/%s", body.MachineID, body.SessionID)
			}
		}
	}
	return counts
}

// playRounds plays ops on a world whose second agent lives on machine, with its clock skew away from the manager's,
// and returns how the task's rounds differ from what roundModel has of them; ops that cannot happen are passed over.
// onDatabase keeps the manager's state in a database, which a restart needs (the test is skipped without one).
func playRounds(t *testing.T, judge *roundJudge, ops, machine string, skew time.Duration, onDatabase bool) error {
	t.Helper()
	_, err := playRoundsTold(t, judge, ops, machine, skew, onDatabase)
	return err
}

// playRoundsTold also counts each agent's interrupted receipts in the in-memory feed.
func playRoundsTold(t *testing.T, judge *roundJudge, ops, machine string, skew time.Duration, onDatabase bool) (receipts [2]int, err error) {
	t.Helper()
	if onDatabase && os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set") // skipped in fake time, the test would count as passed
	}
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		var store assistant.Store = newResumeFakeStore()
		if onDatabase {
			time.Sleep(time.Until(now)) // sleep-ok: the database's own clock is the real one
			store = openIsolatedManagerDB(t)
		}
		w := newRoundWorld(t, judge, store, machine, skew)
		defer func() { w.end() }()
		m, base := &roundModel{}, judge.calls.Load()
		if !onDatabase {
			defer func() { receipts = w.interruptedReceipts() }()
		}
		check := func(i int, op rune) error {
			cur := readStaleTodo(t, w.s, w.todoID)
			judged, told := int(judge.calls.Load()-base), w.toldInterrupted()
			switch {
			case judged != m.judged:
				return fmt.Errorf("%q on %s, step %d (%c): %d round(s) judged since round 1, want %d (%+v)", ops, machine, i, op, judged, m.judged, *m)
			case cur.DoneAt != nil || cur.Supervision == nil || (cur.Supervision.ResumedAt != nil) != m.open:
				return fmt.Errorf("%q on %s, step %d (%c): the round is open: %v, want %v (%+v)", ops, machine, i, op, !m.open, m.open, *m)
			case m.pending && cur.Supervision.State != "pending_review":
				return fmt.Errorf("%q on %s, step %d (%c): the judged round is %q, want it to wait for its review", ops, machine, i, op, cur.Supervision.State)
			case told != m.said:
				return fmt.Errorf("%q on %s, step %d (%c): the supervisor was told of interruptions %q, want %q (%+v)", ops, machine, i, op, told, m.said, *m)
			}
			return nil
		}
		for i, op := range ops {
			if !m.can(op) {
				continue
			}
			switch op {
			case roundOpStartFirst, roundOpStartSecond:
				agent := map[rune]int{roundOpStartFirst: 0, roundOpStartSecond: 1}[op]
				m.starts(agent)
				w.starts(agent)
			case roundOpEndFirst, roundOpCutFirst:
				m.ends(0, op == roundOpEndFirst)
				w.ends(0, op == roundOpEndFirst, false, true)
			case roundOpEndSecond, roundOpQuietSecond:
				m.ends(1, true)
				w.ends(1, true, false, op == roundOpEndSecond)
			case roundOpCutSecond, roundOpStopSecond:
				m.ends(1, false)
				m.unseen = op == roundOpStopSecond && m.halted[0]
				w.ends(1, false, op == roundOpStopSecond, op == roundOpCutSecond)
			case roundOpRework:
				m.pending = false
				if _, err = runToolOn(t, w.s, "server", "main0001", "task_review", map[string]any{
					"todo_id": w.todoID, "verdict": "rework", "note": "Please cover the edge cases",
				}); err != nil {
					err = fmt.Errorf("%q on %s, step %d: the rework was refused: %w", ops, machine, i, err)
					return
				}
			case roundOpRestart:
				w.restarts()
			}
			w.spend(roundStep)
			w.sweeps()
			m.looked()
			if err = check(i, op); err != nil {
				return
			}
		}
		for range 4 { // nothing else comes of it later: the looks that were put off have their turn
			w.sweeps()
		}
		if err = check(len(ops), roundOpSweep); err != nil || !m.interrupted() {
			return
		}
		if acceptTask(t, w.s, w.todoID) == nil {
			err = fmt.Errorf("%q on %s: a round whose last word is an interruption was accepted", ops, machine)
		} else if cur := readStaleTodo(t, w.s, w.todoID); cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
			err = fmt.Errorf("%q on %s: the refused acceptance closed the task or its round", ops, machine)
		}
	})
	return receipts, err
}

// roundTimings shortens what the manager waits before it tells its supervisor, for the length of the test, and keeps
// the manager's loop off the internet: a minute after its start it reads the public model prices, and a connection
// left open for that would wait where the fake clock cannot pass. The read goes to a proxy nobody listens on.
func roundTimings(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
}

// The sequences the issue names (#42817, case 1), the ones around them that must go on working, and the ones the
// property below found. Each runs with the second agent on the first agent's computer and on another one.
func TestARoundIsJudgedOnlyByWorkFromThatRoundKnownSequences(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, tc := range []struct{ ops, what string }{
		{"bk", "the second agent is interrupted and its runtime ends; only the sweep sees it: the first agent's earlier turn does not end the round"},
		{"bj", "the same with the second agent left open, and the interrupted end heard"},
		{"bkpp", "nor does a later sweep end it"},
		{"bkaA", "the first agent then works in the round itself: its new end is judged"},
		{"bjaA", "the same beside a second agent left open"},
		{"bkbB", "the second agent goes on and ends its turn: judged"},
		{"bjbj", "interrupted a second time: still open"},
		{"bjbk", "interrupted again with its runtime gone: what was said of that agent's stop is kept, nothing new is told"},
		{"bjbBbj", "nor when the same agent is interrupted in a later round"},
		{"bjai", "the first agent is then interrupted in the same round: told as well"},
		{"aibj", "in the other order"},
		{"bjaibj", "and no third time for an agent that was told"},
		{"abji", "both are interrupted in one round: the one whose end came last is told"},
		{"abij", "in the other order"},
		{"abjibj", "and the other one once its interruption is the last word"},
		{"abik", "the last end is the second agent's, with its runtime gone"},
		{"aA", "the same agent does the next round"},
		{"bB", "the second agent does the next round"},
		{"bq", "and its end is found by the sweep alone"},
		{"raA", "rework sent back to the first agent"},
		{"bBraA", "rework after the second agent's round goes back to the first"},
		{"bBrbk", "rework that the second agent takes and is interrupted in: the judged round does not end the new one"},
		{"abAB", "both work in the round: judged once, when both rest"},
		{"abBA", "in the other order"},
		{"abjA", "one is interrupted while the other works on: the clean end is judged"},
		{"abAj", "the clean end first, then the other is interrupted: the round's clean end stands"},
		{"abkA", "the same with the interrupted one's runtime gone"},
		{"abBi", "the clean end first, then the first agent is interrupted (found by the property below)"},
		{"abBibk", "the first agent is no agent of the next round: the second one, alone, is held open (found by the property below)"},
		{"abBibj", "the same, heard, with the second agent left open: told"},
		{"abBibkbB", "and the second agent's own end after it is judged"},
		// #43445: the first agent's interruption belongs to the previous round. The second agent starts the next
		// round and its native end is settled without hearing it; the old interruption must not be told again.
		{"abaiBqibrk", "the first agent was interrupted before the second agent's new round: its old native end is not this round's last word"},
		{"abaiBqibxk", "the same shape replayed after a manager restart, from the rapid fail sample"},
		{"abaiBqibrkbB", "the old abort is looked at, and the second agent's own end in its new round is still judged"},
		{"abaiBqibrj", "the second agent's own interrupt is heard and told once after the old abort is skipped"},
		{"ai", "the first agent itself is interrupted in the next round"},
		{"aibB", "and the second agent finishes it"},
		{"aibkx", "a restart after both interruptions does not repeat either message"},
		{"abikx", "a restart after a stopped interruption beside an earlier idle one does not repeat either"},
		{"abkix", "a restart after a heard interruption beside an earlier stopped one does not repeat either"},
		{"aibxk", "the second agent stops after the manager restarts"},
		{"abjibxk", "the second agent works again before restart and stops afterwards"},
		{"baijbxk", "restart does not repeat an interruption already told for the second agent"},
		{"bkx", "a restart after the interruption: the next manager does not judge the round either"},
		{"bjxp", "the same with the second agent left open"},
		{"bxk", "a restart while the second agent works, then the interruption"},
		{"bkxaA", "after a restart the first agent's own work in the round is judged"},
		{"bBx", "a judged round is not judged again by the next manager"},
		{"bxq", "a clean end the next manager finds is judged once"},
		{"abxAB", "a restart while both work"},
	} {
		for _, machine := range []string{"box", "box2"} {
			t.Run(tc.ops+"/"+machine, func(t *testing.T) {
				if err := playRounds(t, judge, tc.ops, machine, 0, strings.ContainsRune(tc.ops, roundOpRestart)); err != nil {
					t.Fatalf("%s: %v", tc.what, err)
				}
			})
		}
	}
}

// The second agent's runtime dies while no manager runs and leaves no end of its turn, so the next manager finds no
// interruption within the round to put before the first agent's, which is from the round before: that one is not told
// for the new round (#43445), also when a rework had the sweep keep it as seen (abBir), and what the second agent does
// next is told or judged as ever.
func TestAnEarlierInterruptionIsNotToldWhenTheRoundsAgentDiedUnheard(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, tc := range []struct {
		before, machine string
		skew            time.Duration // the first agent's row is to be the later one
	}{{"abiB", "box", 0}, {"abiB", "box2", 0}, {"abBir", "box2", time.Hour}} {
		for _, clean := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/clean=%v", tc.before, tc.machine, clean), func(t *testing.T) {
				now := time.Now()
				synctest.Test(t, func(t *testing.T) {
					time.Sleep(time.Until(now)) // sleep-ok: the database's own clock is the real one
					w := newRoundWorld(t, judge, openIsolatedManagerDB(t), tc.machine, tc.skew)
					defer func() { w.end() }()
					for _, op := range tc.before + "b" {
						switch op {
						case roundOpStartFirst:
							w.starts(0)
						case roundOpStartSecond:
							w.starts(1)
						case roundOpCutFirst:
							w.ends(0, false, false, true)
						case roundOpEndSecond:
							w.ends(1, true, false, true)
						case roundOpRework:
							if _, err := runToolOn(t, w.s, "server", "main0001", "task_review", map[string]any{
								"todo_id": w.todoID, "verdict": "rework", "note": "Please cover the edge cases",
							}); err != nil {
								t.Fatal(err)
							}
						}
						w.spend(roundStep)
						w.sweeps()
					}
					judged := judge.calls.Load()
					w.end()
					w.tick(1, proto.StatusIdle, proto.StateIdle)
					a := w.agents[1]
					a.row = stoppedRow(a.machine, a.row.SessionID, a.row.Title, "codex", false, "", a.at, a.row.Rev)
					w.publish()
					w.manager()
					w.publish()
					w.runs()
					w.spend(roundStep)
					w.sweeps()
					w.sweeps()
					if told := w.toldInterrupted(); told != "" {
						t.Fatalf("the supervisor was told of an interruption from the round before: %q", told)
					}
					if cur := readStaleTodo(t, w.s, w.todoID); judge.calls.Load() != judged || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
						t.Fatal("the round of the agent that died was judged or closed")
					}
					w.starts(1)
					w.spend(roundStep)
					w.sweeps()
					w.ends(1, clean, false, true)
					w.spend(roundStep)
					w.sweeps()
					told, more := w.toldInterrupted(), judge.calls.Load()-judged
					if clean && (told != "" || more != 1) || !clean && (told != "b" || more != 0) {
						t.Fatalf("after its next turn (clean %v) the supervisor was told of interruptions %q and %d round(s) were judged", clean, told, more)
					}
				})
			})
		}
	}
}

// When both agents were interrupted, the last end is the one to report, even when only the sweep
// saw it (#48428). A later heard turn may have its own receipt but must not repeat the message (#48429).
func TestWhatIsToldOfAnInterruptionInTheKnownGaps(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, tc := range []struct {
		ops      string
		receipts [2]int
	}{
		{"aibk", [2]int{1, 1}},
		{"abjibk", [2]int{1, 1}},
		{"aibkbj", [2]int{1, 2}},
		{"abik", [2]int{0, 1}},
		{"baijbk", [2]int{0, 1}},
		{"abikbj", [2]int{0, 2}},
		{"abikaibj", [2]int{1, 2}},
		{"abki", [2]int{1, 0}},
	} {
		for _, machine := range []string{"box", "box2"} {
			skews := []time.Duration{0}
			if machine == "box2" {
				skews = append(skews, -time.Hour, -time.Minute, time.Minute, time.Hour)
			}
			for _, skew := range skews {
				t.Run(fmt.Sprintf("%s/%s/%s", tc.ops, machine, skew), func(t *testing.T) {
					receipts, err := playRoundsTold(t, judge, tc.ops, machine, skew, false)
					if err != nil {
						t.Fatal(err)
					}
					if receipts != tc.receipts {
						t.Fatalf("interrupted receipts by agent = %v, want %v", receipts, tc.receipts)
					}
				})
			}
		}
	}
}

// TestUnheardAndMissedStartInterruptionsBesideCoveredPeer verifies two edge cases beside an
// already-receipted interruption in the same round:
//   - when a stopped peer's interruption is already receipted, a later unheard interruption on the
//     open agent is recorded and told rather than diverted back to the stopped peer;
//   - when one agent's interruption is receipted and the peer later runs a turn whose start was
//     never observed (missed start) and ends interrupted, that turn is still recovered and told.
func TestUnheardAndMissedStartInterruptionsBesideCoveredPeer(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, tc := range []struct {
		name     string
		setup    func(*roundWorld)
		step     func(*roundWorld)
		wantSaid string
		wantRec  [2]int
		skews    []time.Duration
	}{
		{
			name: "unheard first agent after receipted stopped peer",
			setup: func(w *roundWorld) {
				w.starts(0)
				w.spend(roundStep)
				w.starts(1)
				w.spend(roundStep)
				w.ends(0, false, false, true)
				w.spend(roundStep)
				w.ends(1, false, true, false)
				w.sweeps()
			},
			step: func(w *roundWorld) {
				w.starts(0)
				w.spend(roundStep)
				w.ends(0, false, false, false) // unheard interruption on A after B is receipted
				w.sweeps()
			},
			wantSaid: "ba",
			wantRec:  [2]int{1, 1},
			skews:    []time.Duration{0, -time.Hour, time.Hour},
		},
		{
			name: "repeated unheard first agent does not resurrect covered stopped peer",
			setup: func(w *roundWorld) {
				w.starts(0)
				w.spend(roundStep)
				w.ends(0, false, false, true)
				w.spend(roundStep)
				w.starts(1)
				w.spend(roundStep)
				w.ends(1, false, true, false)
				w.sweeps()
				w.starts(0)
				w.spend(roundStep)
				w.ends(0, false, false, false)
				w.sweeps()
			},
			step: func(w *roundWorld) {
				w.ends(0, false, false, false) // missed start + unheard interruption on A
				w.sweeps()
			},
			wantSaid: "ab",
			wantRec:  [2]int{3, 1},
			skews:    []time.Duration{0, -time.Hour, time.Hour},
		},
		{
			name: "missed start idle peer after receipted interruption",
			setup: func(w *roundWorld) {
				w.starts(0)
				w.spend(roundStep)
				w.starts(1)
				w.spend(roundStep)
				w.ends(1, false, false, true)
				w.spend(roundStep)
				w.sweeps() // advance past linkedAt so a behind-clock peer's later turn stays after linkedAt
				w.ends(0, false, false, true)
				w.spend(roundStep)
			},
			step: func(w *roundWorld) {
				w.ends(1, false, false, false) // missed start + unheard idle interruption on B
				w.sweeps()
			},
			wantSaid: "ab",
			wantRec:  [2]int{1, 1},
			skews:    []time.Duration{0, -20 * time.Second, time.Hour},
		},
		{
			name: "missed start stopped peer after receipted interruption",
			setup: func(w *roundWorld) {
				w.starts(0)
				w.spend(roundStep)
				w.starts(1)
				w.spend(roundStep)
				w.ends(1, false, false, true)
				w.spend(roundStep)
				w.ends(0, false, false, true)
				w.spend(roundStep)
				w.sweeps()
			},
			step: func(w *roundWorld) {
				w.ends(1, false, true, false) // missed start + unheard stopped interruption on B
				w.sweeps()
			},
			wantSaid: "ab",
			wantRec:  [2]int{1, 1},
			skews:    []time.Duration{0, -time.Hour, time.Hour},
		},
	} {
		for _, machine := range []string{"box", "box2"} {
			skews := []time.Duration{0}
			if machine == "box2" {
				skews = tc.skews
			}
			for _, skew := range skews {
				t.Run(fmt.Sprintf("%s/%s/%s", tc.name, machine, skew), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						w := newRoundWorld(t, judge, newResumeFakeStore(), machine, skew)
						defer func() { w.end() }()
						tc.setup(w)
						tc.step(w)
						if got := w.toldInterrupted(); got != tc.wantSaid {
							t.Fatalf("told interruptions = %q, want %q", got, tc.wantSaid)
						}
						if got := w.interruptedReceipts(); got != tc.wantRec {
							t.Fatalf("interrupted receipts = %v, want %v", got, tc.wantRec)
						}
					})
				})
			}
		}
	}
}

type inboxSeedStore struct {
	*resumeFakeStore
	armMu  sync.Mutex
	events map[string]any
}

func (s *inboxSeedStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == "assistant.task_turns" {
		s.armMu.Lock()
		events := s.events
		s.events = nil
		s.armMu.Unlock()
		if events != nil {
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			var doc map[string]any
			if err := json.Unmarshal(b, &doc); err != nil {
				return err
			}
			doc["inbox_events"] = events
			if err := s.resumeFakeStore.PutSetting(ctx, key, doc); err != nil {
				return err
			}
			return fmt.Errorf("reload turn ledger with seeded inbox events")
		}
	}
	return s.resumeFakeStore.PutSetting(ctx, key, v)
}

// TestCoveredPeerInboxEventStillReconciles verifies that an Inbox-pinned no-output settlement
// does not mark an unhandled stopped peer covered and suppress that peer's unheard interruption
// report, and that an idle peer with a pending Inbox event still reconciles beside a receipted
// interruption.
func TestCoveredPeerInboxEventStillReconciles(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	seedInboxEvent := func(t *testing.T, st *inboxSeedStore, w *roundWorld, eventID string, agentIdx int, prompt string) {
		t.Helper()
		ref := w.ref(agentIdx)
		st.armMu.Lock()
		st.events = map[string]any{
			eventID: map[string]any{
				"id":      eventID,
				"key":     "pr-review-" + eventID,
				"todo":    w.todoID,
				"machine": ref.MachineID,
				"session": ref.SessionID,
				"prompt":  prompt,
				"inbox": map[string]any{
					"item":    "item-" + eventID,
					"summary": "Review update " + eventID,
				},
			},
		}
		st.armMu.Unlock()
		// A rework review records a turn directive in assistant.task_turns, triggering the one-shot reload.
		if _, err := runToolOn(t, w.s, "server", "main0001", "task_review", map[string]any{
			"todo_id": w.todoID, "verdict": "rework", "note": "Handle incoming review",
		}); err != nil {
			t.Fatalf("task_review rework: %v", err)
		}
		w.spend(roundStep)
	}
	endSilentClosed := func(w *roundWorld, i int, prompt string, heard bool) {
		a := w.agents[i]
		w.turns++
		w.tick(i, proto.StatusIdle, proto.StateIdle)
		id := fmt.Sprintf("silent-%d", w.turns)
		a.items = append(a.items,
			proto.Item{ID: "u-" + id, Role: "user", Kind: proto.KindText, Text: prompt, TS: a.at.Add(-2 * time.Second)},
			proto.Item{ID: "d-" + id, Role: "system", Kind: "turn_duration", TS: a.at,
				TurnDuration: &proto.TurnDuration{DurationMS: 1200, Source: "codex_task_complete", TurnID: id}},
		)
		w.hub.setItems(a.row.SessionID, a.items...)
		w.publish()
		if heard {
			w.s.TurnEnded(w.t.Context(), w.ref(i))
		}
	}
	sentToSession := func(w *roundWorld, sid, substr string) int {
		w.hub.resumeFakeHub.mu.Lock()
		defer w.hub.resumeFakeHub.mu.Unlock()
		n := 0
		for _, m := range w.hub.resumeFakeHub.sends {
			if m["session_id"] == sid && strings.Contains(fmt.Sprint(m["text"]), substr) {
				n++
			}
		}
		return n
	}

	t.Run("inbox-pinned no-output settlement does not suppress unhandled stopped peer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &inboxSeedStore{resumeFakeStore: newResumeFakeStore()}
			w := newRoundWorld(t, judge, st, "box", 0)
			defer func() { w.end() }()
			prompt := "Handle review comment ev-first"
			seedInboxEvent(t, st, w, "ev-first", 0, prompt)
			w.starts(0)
			w.spend(roundStep)
			w.starts(1)
			w.spend(roundStep)
			w.ends(1, false, true, false)       // unheard stopped abort on B
			endSilentClosed(w, 0, prompt, true) // heard no-output inbox settlement on A (retries A, sends no interruption notice)
			w.spend(roundStep)
			w.sweeps()
			w.sweeps()
			if got := sentToSession(w, w.ref(0).SessionID, prompt); got != 1 {
				t.Fatalf("redeliveries to inbox recipient A = %d, want 1", got)
			}
			if got := w.toldInterrupted(); got != "b" {
				t.Fatalf("told interruptions = %q, want %q", got, "b")
			}
			if got := w.interruptedReceipts(); got != [2]int{1, 1} {
				t.Fatalf("interrupted receipts = %v, want [1 1]", got)
			}
		})
	})

	t.Run("idle peer with pending inbox event reconciles beside receipted interruption", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := &inboxSeedStore{resumeFakeStore: newResumeFakeStore()}
			w := newRoundWorld(t, judge, st, "box", 0)
			defer func() { w.end() }()
			prompt := "Handle review comment ev-idle"
			seedInboxEvent(t, st, w, "ev-idle", 1, prompt)
			w.starts(0)
			w.spend(roundStep)
			w.starts(1)
			w.spend(roundStep)
			endSilentClosed(w, 1, prompt, false) // unheard no-output turn on B
			w.ends(0, false, false, true)        // heard interruption on A
			w.spend(roundStep)
			w.sweeps()
			if got := sentToSession(w, w.ref(1).SessionID, prompt); got != 1 {
				t.Fatalf("redeliveries to inbox recipient B = %d, want 1", got)
			}
		})
	})
}

// Which round an end belongs to is not read from a clock: with the second agent's computer an hour behind or ahead of
// the manager, the first agent's earlier turn still does not end the round the second agent was interrupted in.
func TestAnInterruptedRoundStaysOpenWhateverTheOtherComputersClockSays(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, skew := range []time.Duration{-time.Hour, -time.Minute, time.Minute, time.Hour} {
		for _, ops := range []string{"bk", "bj", "bkaA"} {
			t.Run(fmt.Sprintf("%s/%s", skew, ops), func(t *testing.T) {
				if err := playRounds(t, judge, ops, "box2", skew, false); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// Whatever two agents of a task do (start, end a turn cleanly, heard or not, get interrupted with their runtime left
// open or gone), whenever the manager's sweep comes by, the supervisor sends a round back or the manager restarts, a
// round is judged exactly when a turn from that round ended cleanly and every agent rests, and never on a turn from
// before it: an interruption with no such turn beside it leaves the round open, is told, and is not accepted.
func TestARoundIsJudgedOnlyByWorkFromThatRound(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	alphabet, onDatabase := roundOps, os.Getenv(dbtest.Env) != ""
	if onDatabase {
		alphabet += string(roundOpRestart) // a restart needs the manager's state in a database
	}
	rapid.Check(t, func(rt *rapid.T) {
		ops := rapid.StringOfN(rapid.RuneFrom([]rune(alphabet)), 1, 10, -1).Draw(rt, "ops")
		machine := rapid.SampledFrom([]string{"box", "box2"}).Draw(rt, "machine")
		if err := playRounds(t, judge, ops, machine, 0, onDatabase); err != nil {
			rt.Fatal(err)
		}
	})
}
