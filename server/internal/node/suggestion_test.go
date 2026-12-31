package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A turn that ends reads the screen and keeps Claude's grey suggestion until the agent works again or input goes in.
func TestSuggestionAfterATurn(t *testing.T) {
	screen, err := filepath.Abs("../screen/testdata/claude-2.1.312-suggestion-171.ansi")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "herdr")
	reads := filepath.Join(dir, "reads")
	script := "#!/bin/sh\necho x >> " + shellQuote(reads) + "\ncat " + shellQuote(screen) + "\n" // a checkout path may hold spaces
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := suggestReads
	suggestReads = []time.Duration{0, 50 * time.Millisecond}
	t.Cleanup(func() { suggestReads = old })
	n := &Node{hosts: herdrHosts(&herdr.Client{Bin: bin})}
	got := func() string { return n.noteStatus("s1", "w1:p1", proto.StatusDone) }
	if s := n.noteStatus("s1", "w1:p1", proto.StatusWorking); s != "" {
		t.Fatalf("first sight: %q", s)
	}
	if s := got(); s != "" { // the reads start; nothing yet
		t.Fatalf("at once: %q", s)
	}
	deadline := time.Now().Add(3 * time.Second)
	for got() == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s := got(); s != "add all three to the README" {
		t.Fatalf("suggestion %q", s)
	}
	if b, _ := os.ReadFile(reads); len(b) != 2 { // found on the first read: no more
		t.Fatalf("read the screen %d times", len(b)/2)
	}
	n.listPolicy.Suggestions().Drop("s1")
	if s := got(); s != "" {
		t.Fatalf("after a send: %q", s)
	}
	if s := n.noteStatus("s1", "w1:p1", proto.StatusWorking); s != "" {
		t.Fatalf("working: %q", s)
	}
	n.listPolicy.Suggestions().Set("s2", "Run the tests", nil)
	for route, want := range map[string]string{codexdaemon.RouteTerminal: "", codexdaemon.RouteAppServer: "Run the tests"} {
		r := &listedPane{listedPanes: &listedPanes{n: n}, id: "s2", a: host.Agent{Agent: "codex", PaneID: "w1:p2"}, s: proto.Session{Status: proto.StatusDone, CodexRoute: route}}
		if n.cli("codex").live(r).settled(); r.s.Suggestion != want {
			t.Fatalf("codex on %s: %q", route, r.s.Suggestion)
		}
	}
}

func suggestionClaudeProc(t *testing.T, id string, guest bool) *nodeassistant.Process {
	t.Helper()
	p := procNow{ProcessStart: agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude", Cwd: t.TempDir(), PromptSuggestions: true, Guest: guest}}.proc()
	return p
}

// TestNativeSuggestionNodeWiring verifies Node-seam fail-closed gating and event wiring across the Claude, Codex
// assistant and Codex remote entry points.
func TestNativeSuggestionNodeWiring(t *testing.T) {
	t.Run("claude stream-json gating", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p := suggestionClaudeProc(t, "as-claude-1", false)
		id := p.ID()
		n.processes.Register(id, "", p)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: p.StartedWith().Cwd, OriginKnown: true})
		guest := suggestionClaudeProc(t, "as-claude-guest", true)
		gid := guest.ID()
		n.mu.Lock()
		n.processes.Register(gid, "", guest)
		n.mu.Unlock()
		recordtest.Put(n.state, gid, recordtest.Row{Launcher: "claude", Cwd: guest.StartedWith().Cwd, OriginKnown: true})
		feed := func(line string) { n.readAssistant(p, strings.NewReader(line+"\n")) }
		sug := func() string { return n.listPolicy.Suggestions().Text(id) }
		feed(`{"type":"prompt_suggestion","suggestion":"Run the unit tests","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("unwatched kept %q", got)
		}
		n.mu.Lock()
		n.watchBook.ReplaceActive(map[string]*watch{id: {cancel: func() {}}})
		n.mu.Unlock()
		feed(`{"type":"prompt_suggestion","suggestion":"\"Run the unit tests\"","session_id":"as-claude-1"}`)
		if got := sug(); got != "Run the unit tests" {
			t.Fatalf("watched = %q, want Run the unit tests", got)
		}
		var listed proto.Session
		for _, r := range n.assistantSessionsIn(nil) {
			if r.SessionID == id {
				listed = r
			}
		}
		if listed.Suggestion != "Run the unit tests" {
			t.Fatalf("assistantSessionsIn Suggestion = %q", listed.Suggestion)
		}
		feed(`{"type":"command_lifecycle","command_uuid":"c1","state":"started"}`)
		if got := sug(); got != "" {
			t.Fatalf("command_lifecycle left %q", got)
		}
		p.ResultRead(agentexec.TurnResult{}, nil, nil)
		p.SetTurnBackgroundFromInput("", true)
		feed(`{"type":"prompt_suggestion","suggestion":"Acknowledge update","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("background kept %q", got)
		}
		p.SetTurnBackgroundFromInput("", false)
		n.setPendingInteractionSessions([]string{id})
		feed(`{"type":"prompt_suggestion","suggestion":"Blocked","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("pending interaction kept %q", got)
		}
		n.setPendingInteractionSessions(nil)
		n.mu.Lock()
		n.watchBook.SetActive(gid, &watch{cancel: func() {}})
		n.mu.Unlock()
		n.readAssistant(guest, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Guest","session_id":"as-claude-guest"}`+"\n"))
		if got := n.listPolicy.Suggestions().Text(gid); got != "" {
			t.Fatalf("guest kept %q", got)
		}
		feed(`{"type":"prompt_suggestion","suggestion":"Ship it","session_id":"as-claude-1"}`)
		if got := sug(); got != "Ship it" {
			t.Fatalf("before disable = %q", got)
		}
		n.listPolicy.Suggestions().SetEnabled(false, n)
		if got := sug(); got != "" {
			t.Fatalf("after disable = %q", got)
		}
		feed(`{"type":"prompt_suggestion","suggestion":"Still disabled","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("while disabled = %q", got)
		}
	})

	codexSetup := func(t *testing.T) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
		t.Helper()
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread})
		p.Named(testThread)
		n.processes.Register(testThread, "", p)
		recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true})
		n.mu.Lock()
		n.watchBook.ReplaceActive(map[string]*watch{testThread: {cancel: func() {}}})
		n.mu.Unlock()
		return n, p, c, f
	}
	completed := func(n *Node, c *nodeassistant.CodexConn, turn string) {
		n.codexNotified(c, "turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"`+turn+`","status":"completed"}}`))
	}

	t.Run("codex assistant turn/completed samples and turn/started drops", func(t *testing.T) {
		n, _, c, f := codexSetup(t)
		f.mu.Lock()
		f.results["thread/sample"] = map[string]any{"sourceTurnId": "turn-1", "responseId": "resp-1", "text": "Run go test next"}
		f.mu.Unlock()
		completed(n, c, "turn-1")
		waitFor(t, "codex assistant native suggestion", func() bool { return n.listPolicy.Suggestions().Text(testThread) == "Run go test next" })
		n.codexNotified(c, "turn/started", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-2","status":"inProgress"}}`))
		if got := n.listPolicy.Suggestions().Text(testThread); got != "" {
			t.Fatalf("suggestion survived turn/started: %q", got)
		}
		n.claudeV.set("2.1.50")
		if n.claudePromptSuggestionsWanted(nil, "claude", "", false, false, false, false, spawnRound{}, modelExecution{}) {
			t.Fatal("wanted --prompt-suggestions on 2.1.50")
		}
		n.claudeV.set("2.1.318")
		if !n.claudePromptSuggestionsWanted(nil, "claude", "", false, false, false, false, spawnRound{}, modelExecution{}) {
			t.Fatal("expected --prompt-suggestions on 2.1.318")
		}
	})

	t.Run("codex assistant -32601 unsupported latch runs once and skips second turn", func(t *testing.T) {
		n, _, c, f := codexSetup(t)
		f.mu.Lock()
		f.onCall = func(method string, _ json.RawMessage) (any, *nodekit.CodexError, bool) {
			if method == "thread/sample" {
				return nil, &nodekit.CodexError{Code: -32601, Message: "Method not found"}, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()
		completed(n, c, "turn-1")
		waitFor(t, "the first sample refused", func() bool {
			return len(f.sent("thread/sample")) == 1 && !n.listPolicy.Suggestions().Pending(testThread)
		})
		completed(n, c, "turn-2")
		if n.listPolicy.Suggestions().Pending(testThread) || len(f.sent("thread/sample")) != 1 {
			t.Fatalf("retried after -32601: pending=%v calls=%d", n.listPolicy.Suggestions().Pending(testThread), len(f.sent("thread/sample")))
		}
	})

	t.Run("codex remote turn/completed samples and turn/started drops", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		var mu sync.Mutex
		sampleCalls := 0
		var wire *nodeassistant.CodexConn
		wire = nodeassistant.NewCodexWire(make(chan struct{}), func(b []byte) error {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(b, &req) == nil && req.Method == "thread/sample" {
				mu.Lock()
				sampleCalls++
				mu.Unlock()
				go wire.Receive(agentexec.CodexMessage{ID: agentexec.CodexRequestID(req.ID), Result: agentexec.CodexPayload(json.RawMessage(`{"sourceTurnId":"turn-r1","responseId":"resp-r1","text":"Deploy to staging"}`))})
			}
			return nil
		}, nil)
		remote := &codexRemote{n: n, wire: wire, ready: true, asks: map[string]*remoteAsk{}, finished: map[string]bool{},
			threads: map[string]remoteThread{"raw-1": {id: "raw-1", publicID: "pub-1", status: proto.StatusWorking, turn: "turn-r1", joined: true}}}
		n.mu.Lock()
		n.watchBook.ReplaceActive(map[string]*watch{"pub-1": {cancel: func() {}}})
		n.mu.Unlock()
		msg := func(turn string) {
			remote.message(agentexec.CodexMessage{Method: "turn/completed", Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"raw-1","turn":{"id":"` + turn + `","status":"completed"}}`))})
		}
		msg("turn-r1")
		waitFor(t, "codex remote native suggestion", func() bool { return n.listPolicy.Suggestions().Text("pub-1") == "Deploy to staging" })
		mu.Lock()
		got := sampleCalls
		mu.Unlock()
		if got != 1 {
			t.Fatalf("remote sample calls = %d, want 1", got)
		}
		remote.message(agentexec.CodexMessage{Method: "turn/started", Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"raw-1","turn":{"id":"turn-r2","status":"inProgress"}}`))})
		if s := n.listPolicy.Suggestions().Text("pub-1"); s != "" {
			t.Fatalf("remote suggestion survived turn/started: %q", s)
		}
	})
}
