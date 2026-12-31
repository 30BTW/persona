//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func staleCodexNode(t *testing.T, quiet time.Duration, started ...func(*procNow)) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn) {
	t.Helper()
	n := assistantNode(t)
	p := procNow{ProcessStart: agentexec.ProcessStart{ID: "codex-stale-1", Agent: "codex", Stdin: &frameSink{}, Born: time.Now().Add(-quiet)}, ProcessRun: agentexec.ProcessRun{Busy: true}}.proc(started...)
	n.seat().Connects(p)
	c := nodeassistant.NewCodexConn(p, agentexec.CodexLink{Thread: p.ID(), Turn: "turn-1"}, nil)
	redirectFrames(p, func([]byte) error { return errors.New("wedged pipe") })
	n.processes.Register(p.ID(), "", p)
	return n, p, c
}

func TestCodexStaleTurnReconcilesWhenThreadReadShowsIdle(t *testing.T) {
	n, p, c := staleCodexNode(t, 5*time.Minute)
	var probed atomic.Int32
	redirectFrames(p, func(frame []byte) error {
		var req agentexec.CodexMessage
		if err := json.Unmarshal(frame, &req); err != nil {
			return err
		}
		if req.Method == "thread/read" {
			probed.Add(1)
			c.Receive(agentexec.CodexMessage{ID: req.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"thread":{"id":"` + p.ID() + `","status":{"type":"idle"},"turns":[]}}`))})
			return nil
		}
		return errors.New("wedged pipe")
	})
	n.reconcileStaleTurn(p)

	waitFor(t, "codex stale turn cleared", func() bool {
		return !p.Turning()
	})
	if probed.Load() != 1 {
		t.Fatalf("expected 1 codex probe, got %d", probed.Load())
	}
	if got := c.Turn(); got != "" {
		t.Fatalf("expected c.turnID to be cleared, got %q", got)
	}
	if got := rowStatus(t, n, p.ID()); got != proto.StatusDone {
		t.Fatalf("row status = %q, want done", got)
	}
}

func TestCodexStaleTurnRespectsPendingPhoneApproval(t *testing.T) {
	n, p, c := staleCodexNode(t, 20*time.Minute)
	var probed atomic.Int32
	redirectFrames(p, func([]byte) error {
		probed.Add(1)
		return errors.New("unexpected probe")
	})
	pendingAsk(c, "req-1")

	n.reconcileStaleTurn(p)
	busy, probing := p.Turning(), probing()
	if probing || probed.Load() != 0 {
		t.Fatalf("expected no probe while a phone approval ask is pending, probing=%v probed=%d", probing, probed.Load())
	}
	if !busy {
		t.Fatal("turn with pending phone approval must remain busy")
	}
}

func TestCodexStaleTurnTimesOutAndRecyclesWedgedProcess(t *testing.T) {
	timing := nodeassistant.NewStaleTurnTiming(
		nodeassistant.DefaultStaleTurnQuiet,
		nodeassistant.DefaultStaleTurnRecheck,
		nodeassistant.DefaultCodexStaleTimeout,
		250*time.Millisecond,
	)

	n := remoteTestNode(t)
	cwd := identity.AssistantDir(n.home)
	dir := filepath.Join(n.codexHome(), "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T01-00-00-"+testThread+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"codex_sdk_ts"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, conn, server := newStaleCodexPipe(t, n, cwd, 15*time.Minute, "stale task")
	recordtest.Put(n.state, p.ID(), recordtest.Row{Launcher: "codex", Cwd: cwd, Tasks: []string{"stale task"}})
	server.mu.Lock()
	server.beforeReply = func(m agentexec.CodexMessage) bool { return m.Method != "thread/read" }
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
	server.mu.Unlock()
	n.reconcileStaleTurnWith(p, timing, (*Node).claudeSessionFileTurn)
	awaitStaleCodexPipeProbe(t, p, server)

	if !p.Stopped() || conn.Turn() != "" || len(server.sent("thread/backgroundTerminals/list")) != 1 {
		t.Fatal("the watchdog did not stop the original process after observing an empty inventory")
	}
	rows := n.codexAssistantsAtRestIn(nil, nil)
	if len(rows) != 1 || rows[0].SessionID != p.ID() || rows[0].Status != proto.StatusOffline ||
		rows[0].TurnError != "Codex turn timed out after inactivity" || rows[0].TurnErrorKind != proto.TurnErrorTransient {
		t.Fatalf("offline Codex row lost the transient timeout: %+v", rows)
	}
	if state, _ := recordtest.Get(n.state, p.ID()); len(state.Tasks) != 0 {
		t.Fatalf("recycled process retained task ledger %v", state.Tasks)
	}
}

func newStaleCodexPipe(t *testing.T, n *Node, cwd string, quiet time.Duration, tasks ...string) (*nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	p, c, server := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread, Turn: "turn-1"}, func(s *procNow) { s.ID = testThread }, func(v *procNow) {
		v.Born = time.Now().Add(-quiet)
		v.Busy = true
		v.Tasks, v.TasksObserved = tasks, tasks != nil
	})
	n.mu.Lock()
	n.processes.Register(p.ID(), "", p)
	n.mu.Unlock()
	return p, c, server
}

// probing: a watchdog probe of a quiet turn is under way, from the moment it is asked for.
func probing() bool {
	return goroutineAt("", "created by github.com/nwverse/persona/server/internal/node.(*Node).maybeProbeStaleCodexTurn")
}

func awaitStaleCodexPipeProbe(t *testing.T, p *nodeassistant.Process, server *fakeAppServer) {
	t.Helper()
	waitFor(t, "Codex thread/read sent and its watchdog probe finished", func() bool {
		if len(server.sent("thread/read")) != 1 {
			return false
		}
		return !probing()
	})
}

func TestCodexStaleTurnPipePaginatedNoticeLeavesQuiet(t *testing.T) {
	n := assistantNode(t)
	p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
	server.mu.Lock()
	server.beforeReply = func(m agentexec.CodexMessage) bool {
		if m.Method == "thread/read" {
			if err := server.push(json.RawMessage(`{"method":"deprecationNotice","params":{"summary":"Full-history hydration is deprecated for paginated threads"}}`)); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	server.results["thread/read"] = json.RawMessage(`{"thread":{"id":"` + p.ID() + `","historyMode":"paginated","status":{"type":"idle"},"turns":[]}}`)
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
	server.mu.Unlock()
	beforeOut := p.LastOut()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)
	if got := p.LastOut(); got != beforeOut {
		t.Fatalf("pagination notice reset lastOut from %d to %d", beforeOut, got)
	}
	if conn.Turn() != "" || rowStatus(t, n, p.ID()) != proto.StatusDone || p.Stopped() {
		t.Fatal("idle paginated thread did not settle after its protocol notice")
	}
	waitFor(t, "post-turn task sync", func() bool {
		return nowOf(p).TasksObserved && taskReader(p) == nil
	})
}

func TestCodexStaleTurnPipeRefreshesAnEmptyTaskCache(t *testing.T) {
	n := assistantNode(t)
	p, _, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
	hub := map[string]recordtest.Row{}
	recordtest.Put(n.state, p.ID(), recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd})
	tasksHub(t, n, hub)
	server.mu.Lock()
	server.results["thread/read"] = json.RawMessage(`{"thread":{"id":"` + p.ID() + `","status":{"type":"idle"},"turns":[]}}`)
	server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[{"command":"watch new build"}]}`)
	server.mu.Unlock()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)
	waitFor(t, "background terminal discovered after reconciliation", func() bool {
		return !p.Turning() && nowOf(p).TasksObserved && taskReader(p) == nil
	})
	if got := len(server.sent("thread/backgroundTerminals/list")); got != 1 {
		t.Fatalf("watchdog sent %d list requests, want one", got)
	}
	assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：watch new build"}, true, 1)
}

func TestCodexStaleTurnPipeLegacyThreadRead(t *testing.T) {
	// Exhaustive 16-case legacy thread/read protocol matrix lives in internal/node/assistant/stale_turn_test.go;
	// keep representative pipe integration checks here.
	legacy := func(fields string) json.RawMessage {
		return json.RawMessage(`{"thread":{"id":"` + testThread + `",` + fields + `}}`)
	}
	for _, tc := range []struct {
		name      string
		reply     json.RawMessage
		reconcile bool
	}{
		{"completed", legacy(`"turns":[{"id":"turn-1","status":"completed"}]`), true},
		{"still in progress", legacy(`"turns":[{"id":"turn-1","status":"inProgress"}]`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 5*time.Minute)
			server.mu.Lock()
			server.results["thread/read"] = tc.reply
			server.results["thread/backgroundTerminals/list"] = json.RawMessage(`{"data":[]}`)
			server.mu.Unlock()
			n.reconcileStaleTurn(p)
			awaitStaleCodexPipeProbe(t, p, server)
			busy, done := p.Turning(), taskReader(p)
			if busy == tc.reconcile || (conn.Turn() == "") != tc.reconcile || p.Stopped() {
				t.Fatalf("reconcile=%t, got busy=%t turn=%q stopped=%t", tc.reconcile, busy, conn.Turn(), p.Stopped())
			}
			if done != nil {
				awaitCodexTaskSync(t, done)
			}
		})
	}
}

func TestCodexStaleTurnPipeLogsProbeErrorsAtRecheckCadence(t *testing.T) {
	n := assistantNode(t)
	var logs bytes.Buffer
	n.logger = log.New(&logs, "", 0)
	p, conn, server := newStaleCodexPipe(t, n, t.TempDir(), 15*time.Minute)
	server.mu.Lock()
	server.errors = map[string]string{"thread/read": "thread history unavailable"}
	server.mu.Unlock()
	n.reconcileStaleTurn(p)
	awaitStaleCodexPipeProbe(t, p, server)

	n.reconcileStaleTurn(p)
	busy, probing := p.Turning(), probing()
	if !busy || probing || p.Stopped() || conn.Turn() != "turn-1" || len(server.sent("thread/backgroundTerminals/list")) != 0 {
		t.Fatal("the probe retried before its recheck or treated the RPC error as a timeout")
	}
	if got := logs.String(); strings.Count(got, "thread/read failed during stale-turn probe") != 1 ||
		!strings.Contains(got, "thread history unavailable") {
		t.Fatalf("missing or duplicate watchdog diagnostic: %q", got)
	}
}

// End-to-end pipe test: verifies that the watchdog's own thread/read RPC reply traversing
// nodeassistant.CodexConn.receive() does NOT advance p.lastOut, so a missed turn/completed is reconciled cleanly in production.
func TestCodexStaleTurnPipeReconcilesMissedCompletion(t *testing.T) {
	n := assistantNode(t)
	p, c, server := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: "codex-pipe-idle", Turn: "turn-1"}, func(s *procNow) { s.ID = "codex-pipe-idle" }, func(s *procNow) { s.Born = time.Now().Add(-5 * time.Minute) }, func(v *procNow) {
		v.Busy, v.Tasks, v.TasksObserved = true, []string{"finished background command"}, true
	})
	n.mu.Lock()
	n.processes.Register(p.ID(), "", p)
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"id": p.ID(), "status": map[string]any{"type": "idle"},
			"turns": []any{},
		},
	}
	server.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{}}
	server.mu.Unlock()

	beforeOut := p.LastOut()
	n.reconcileStaleTurn(p)

	waitFor(t, "pipe codex stale turn cleared after thread/read reply", func() bool {
		_, none := p.TasksNone()
		return !p.Turning() && none
	})
	if got := len(server.sent("thread/read")); got != 1 {
		t.Fatalf("expected 1 thread/read RPC over pipe, got %d", got)
	}
	if got := p.LastOut(); got != beforeOut {
		t.Fatalf("thread/read RPC reply must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if got := c.Turn(); got != "" {
		t.Fatalf("expected c.turnID cleared, got %q", got)
	}
	if p.Stopped() || len(server.sent("turn/interrupt")) != 0 || len(server.sent("thread/backgroundTerminals/clean")) != 0 {
		t.Fatal("idle reconciliation took destructive action")
	}
}

func TestCodexStaleTurnPipeActiveRepliesKeepTheProcessWithoutResettingQuiet(t *testing.T) {
	n := assistantNode(t)
	p, c, server := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: "codex-pipe-wedged", Turn: "turn-wedged"}, func(s *procNow) { s.ID = "codex-pipe-wedged" }, func(v *procNow) { v.Born, v.Busy = time.Now().Add(-3*time.Minute), true }) // 3m quiet (> 2m stale probe, < 10m timeout)
	n.mu.Lock()
	n.processes.Register(p.ID(), "", p)
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"id": p.ID(), "status": map[string]any{"type": "active"},
			"turns": []any{},
		},
	}
	server.mu.Unlock()

	beforeOut := p.LastOut()
	n.reconcileStaleTurn(p)

	waitFor(t, "first inProgress thread/read probe finishes", func() bool {
		if len(server.sent("thread/read")) < 1 {
			return false
		}
		return !probing()
	})
	if got := p.LastOut(); got != beforeOut {
		t.Fatalf("inProgress thread/read RPC reply reset p.lastOut: before=%d after=%d", beforeOut, got)
	}
	stillBusy := nowOf(p).Busy
	if !stillBusy {
		t.Fatal("inProgress turn below DefaultCodexStaleTimeout must remain busy")
	}

	// Now cross the hard inactivity ceiling, lowered to under those 3m, and run the next watchdog cycle.
	usual := nodeassistant.DefaultStaleTurnTiming()
	next := nodeassistant.NewStaleTurnTiming(usual.Quiet(), 0, usual.Quiet(), usual.ProbeTimeout()) // a recheck later
	n.reconcileStaleTurnWith(p, next, (*Node).claudeSessionFileTurn)

	waitFor(t, "active thread rechecked after timeout threshold", func() bool {
		if len(server.sent("thread/read")) != 2 {
			return false
		}
		return !probing()
	})
	if p.Stopped() || c.Turn() != "turn-wedged" || len(server.sent("turn/interrupt")) != 0 {
		t.Fatal("watchdog stopped an active Codex thread")
	}
	if got := p.LastOut(); got != beforeOut {
		t.Fatalf("thread/read RPC replies must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
}

func TestCodexStaleTurnRejectsUnsafeRecycleEvidence(t *testing.T) {
	// Protocol-only unsafe thread/read reply cases live in internal/node/assistant/stale_turn_test.go;
	// keep background-terminal inventory and representative thread/read wiring checks here.
	for _, test := range []struct {
		name      string
		thread    string
		inventory string
		cached    []string
		observed  bool
	}{
		{name: "running background terminal", inventory: `{"data":[{"command":"build"}]}`, cached: []string{"build"}, observed: true},
		{name: "empty cache but live terminal", inventory: `{"data":[{"command":"build"}]}`, observed: true},
		{name: "list times out", cached: []string{"build"}, observed: true},
		{name: "list returns null", inventory: `{"data":null}`},
		{name: "waiting for approval", thread: `{"thread":{"id":"codex-stale-1","status":{"type":"active","activeFlags":["waitingOnApproval"]},"turns":[]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			n, p, conn := staleCodexNode(t, 15*time.Minute, func(v *procNow) { v.Tasks, v.TasksObserved = test.cached, test.observed })
			var listCalls, interruptCalls atomic.Int32
			redirectFrames(p, func(frame []byte) error {
				var req agentexec.CodexMessage
				if err := json.Unmarshal(frame, &req); err != nil {
					return err
				}
				result := ""
				switch req.Method {
				case "thread/read":
					result = test.thread
				case "thread/backgroundTerminals/list":
					listCalls.Add(1)
					result = test.inventory
				default:
					interruptCalls.Add(1)
					return errors.New("watchdog attempted a destructive RPC")
				}
				if result == "" {
					return context.DeadlineExceeded
				}
				conn.Receive(agentexec.CodexMessage{ID: req.ID, Result: agentexec.CodexPayload(json.RawMessage(result))})
				return nil
			})
			n.probeStaleCodexTurn(p, agentexec.QuietTurn{ID: agentexec.TurnID(conn.Turn()), Out: p.LastOut()})
			wantLists := int32(0)
			if test.thread == "" {
				wantLists = 1
			}
			if listCalls.Load() != wantLists || interruptCalls.Load() != 0 || p.Stopped() ||
				n.processes.Session(p.ID()) != p || !nowOf(p).Busy || conn.Turn() != "turn-1" {
				t.Fatalf("unsafe evidence changed original turn: lists=%d want=%d destructive=%d stopped=%t busy=%t turn=%q",
					listCalls.Load(), wantLists, interruptCalls.Load(), p.Stopped(), nowOf(p).Busy, conn.Turn())
			}
		})
	}
}

func TestCodexStaleTurnRecycleChecksOriginalProcess(t *testing.T) {
	n, p, conn := staleCodexNode(t, 15*time.Minute, func(v *procNow) { v.TasksObserved = true })
	requests := captureCodexTaskRequests(p)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.recycleQuietCodexTurn(p, agentexec.QuietTurn{ID: agentexec.TurnID(conn.Turn()), Out: p.LastOut()})
	}()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	replacement := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())})
	n.mu.Lock()
	n.processes.Register(p.ID(), "", replacement)
	n.mu.Unlock()
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
	awaitCodexTaskSync(t, done)
	if n.processes.Session(p.ID()) != replacement || p.Stopped() || replacement.Stopped() {
		t.Fatal("watchdog stopped a process after the original was replaced")
	}
}

func TestCodexReceiveUpdatesLastOutOnlyForCurrentMainTurn(t *testing.T) {
	n, p, c := staleCodexNode(t, 20*time.Minute)
	beforeOut := p.LastOut()

	// Pure JSON-RPC reply frame (Method == "") must NOT advance p.lastOut.
	redirectFrames(p, func(frame []byte) error {
		var call agentexec.CodexMessage
		if err := json.Unmarshal(frame, &call); err != nil {
			return err
		}
		c.Receive(agentexec.CodexMessage{ID: call.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
		return nil
	})
	if err := c.Call(t.Context(), "thread/read", nil, nil); err != nil {
		t.Fatal("the reply did not reach the call: ", err)
	}
	if got := p.LastOut(); got != beforeOut {
		t.Fatalf("JSON-RPC reply frame must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if p.Quiet() < 10*time.Minute {
		t.Fatalf("expected quiet >= 10m after reply frame, got %s", p.Quiet())
	}

	for _, test := range []struct {
		name, thread, turn string
		advances           bool
	}{
		{name: "subagent thread", thread: "subagent", turn: c.Turn()},
		{name: "old turn", thread: p.ID(), turn: "old-turn"},
		{name: "unknown thread", turn: c.Turn()},
		{name: "thread only", thread: p.ID()},
		{name: "current main turn", thread: p.ID(), turn: c.Turn(), advances: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			params, err := json.Marshal(map[string]string{"threadId": test.thread, "turnId": test.turn, "delta": "thinking"})
			if err != nil {
				t.Fatal(err)
			}
			beforeOut := p.LastOut()
			n.readAssistant(p, strings.NewReader(`{"method":"item/reasoning/textDelta","params":`+string(params)+"}\n"))
			if changed := p.LastOut() != beforeOut; changed != test.advances {
				t.Fatalf("notification advanced last output = %t, want %t", changed, test.advances)
			}
			beforeOut = p.LastOut()
			n.readAssistant(p, strings.NewReader(`{"id":7,"method":"item/unknown/request","params":`+string(params)+"}\n")) // refused at once, nobody is asked
			if changed := p.LastOut() != beforeOut; changed != test.advances {
				t.Fatalf("request advanced last output = %t, want %t", changed, test.advances)
			}
		})
	}
}
