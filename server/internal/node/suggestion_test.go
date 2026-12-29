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
	"github.com/nwverse/persona/server/internal/node/nodekit"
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

	got := func() string { return n.noteStatus("s1", "claude", "w1:p1", proto.StatusDone) }
	if s := n.noteStatus("s1", "claude", "w1:p1", proto.StatusWorking); s != "" {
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
	n.suggests.Drop("s1")
	if s := got(); s != "" {
		t.Fatalf("after a send: %q", s)
	}
	if s := n.noteStatus("s1", "claude", "w1:p1", proto.StatusWorking); s != "" {
		t.Fatalf("working: %q", s)
	}
	if s := n.noteStatus("s2", "codex", "w1:p2", proto.StatusDone); s != "" {
		t.Fatalf("codex: %q", s)
	}
}

// TestNativeSuggestionNodeWiring verifies Node-seam fail-closed gating and event wiring across
// Claude stream-json prompt_suggestion, Codex assistant turn/completed (-32601 latch + cancel),
// and Codex remote thread/sample delivery & drop.
func TestNativeSuggestionNodeWiring(t *testing.T) {
	t.Run("claude stream-json gating: unwatched, watched, lifecycle drop, background, pending, guest, disabled", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p := &assistantProc{id: "as-claude-1", agent: "claude", launcher: "claude", cwd: t.TempDir(),
			exited: make(chan struct{}), ready: make(chan struct{}), stdoutDone: nodekit.NewDoneOnce(), promptSuggestions: true}
		n.processes.Register(p.id, "", p)
		n.state.put(p.id, sessionState{Launcher: "claude", Cwd: p.cwd, OriginKnown: true})

		feed := func(line string) { n.readAssistant(p, strings.NewReader(line+"\n")) }
		sug := func() string { return n.suggests.Text(p.id) }

		// Unwatched session ignores prompt_suggestion.
		feed(`{"type":"prompt_suggestion","suggestion":"Run the unit tests","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("unwatched kept %q", got)
		}
		// Watched human turn records cleaned suggestion and surfaces on assistantSessionsIn.
		n.mu.Lock()
		n.watches = map[string]*watch{p.id: {cancel: func() {}}}
		n.mu.Unlock()
		feed(`{"type":"prompt_suggestion","suggestion":"\"Run the unit tests\"","session_id":"as-claude-1"}`)
		if got := sug(); got != "Run the unit tests" {
			t.Fatalf("watched = %q, want Run the unit tests", got)
		}
		var listed proto.Session
		for _, r := range n.assistantSessionsIn(nil) {
			if r.SessionID == p.id {
				listed = r
			}
		}
		if listed.Suggestion != "Run the unit tests" {
			t.Fatalf("assistantSessionsIn Suggestion = %q", listed.Suggestion)
		}
		// command_lifecycle started drops suggestion immediately.
		feed(`{"type":"command_lifecycle","command_uuid":"c1","state":"started"}`)
		if got := sug(); got != "" {
			t.Fatalf("command_lifecycle left %q", got)
		}
		p.mu.Lock()
		p.busy = false
		p.mu.Unlock()
		// Background turn, pending interaction, guest, and disabled next_suggestions each fail closed.
		p.mu.Lock()
		p.lastTurnBackground = true
		p.mu.Unlock()
		feed(`{"type":"prompt_suggestion","suggestion":"Acknowledge update","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("background kept %q", got)
		}
		p.mu.Lock()
		p.lastTurnBackground = false
		p.mu.Unlock()
		n.setPendingInteractionSessions([]string{p.id})
		feed(`{"type":"prompt_suggestion","suggestion":"Blocked","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("pending interaction kept %q", got)
		}
		n.setPendingInteractionSessions(nil)
		p.guest = true
		feed(`{"type":"prompt_suggestion","suggestion":"Guest","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("guest kept %q", got)
		}
		p.guest = false
		feed(`{"type":"prompt_suggestion","suggestion":"Ship it","session_id":"as-claude-1"}`)
		if got := sug(); got != "Ship it" {
			t.Fatalf("before disable = %q", got)
		}
		n.suggests.SetEnabled(false, n)
		if got := sug(); got != "" {
			t.Fatalf("after disable = %q", got)
		}
		feed(`{"type":"prompt_suggestion","suggestion":"Still disabled","session_id":"as-claude-1"}`)
		if got := sug(); got != "" {
			t.Fatalf("while disabled = %q", got)
		}
	})

	t.Run("codex assistant turn/completed samples and turn/started drops", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, c, f := newFakeCodex(t, n, t.TempDir())
		p.id, c.threadID = testThread, testThread
		n.processes.Register(testThread, "", p)
		n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true})
		n.mu.Lock()
		n.watches = map[string]*watch{testThread: {cancel: func() {}}}
		n.mu.Unlock()
		f.mu.Lock()
		f.results["thread/sample"] = map[string]any{"sourceTurnId": "turn-1", "responseId": "resp-1", "text": "Run go test next"}
		f.mu.Unlock()
		p.busy = true
		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"completed"}}`))
		waitFor(t, "codex assistant native suggestion", func() bool { return n.suggests.Text(testThread) == "Run go test next" })
		c.notification("turn/started", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-2","status":"inProgress"}}`))
		if got := n.suggests.Text(testThread); got != "" {
			t.Fatalf("suggestion survived turn/started: %q", got)
		}
		// Node-seam version check on claudePromptSuggestionsWanted.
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
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, c, f := newFakeCodex(t, n, t.TempDir())
		p.id, c.threadID = testThread, testThread
		n.processes.Register(testThread, "", p)
		n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true})
		n.mu.Lock()
		n.watches = map[string]*watch{testThread: {cancel: func() {}}}
		n.mu.Unlock()
		f.mu.Lock()
		f.onCall = func(method string, _ json.RawMessage) (any, *codexError, bool) {
			if method == "thread/sample" {
				return nil, &codexError{Code: -32601, Message: "Method not found"}, true
			}
			return nil, nil, false
		}
		f.mu.Unlock()
		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"completed"}}`))
		waitFor(t, "sampleUnsupported latched", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.sampleUnsupported
		})
		// Second completed turn must synchronously skip thread/sample (Pending stays false, call count stays 1).
		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-2","status":"completed"}}`))
		if n.suggests.Pending(testThread) || len(f.sent("thread/sample")) != 1 {
			t.Fatalf("retried after -32601: pending=%v calls=%d", n.suggests.Pending(testThread), len(f.sent("thread/sample")))
		}
	})

	t.Run("codex remote turn/completed samples and turn/started drops", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		var mu sync.Mutex
		sampleCalls := 0
		wire := &codexConn{n: n, pending: map[int64]chan codexReply{}, ended: make(chan struct{})}
		wire.writeMessage = func(b []byte) error {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(b, &req) == nil && req.Method == "thread/sample" {
				mu.Lock()
				sampleCalls++
				mu.Unlock()
				go wire.receive(codexMessage{ID: req.ID, Result: json.RawMessage(`{"sourceTurnId":"turn-r1","responseId":"resp-r1","text":"Deploy to staging"}`)})
			}
			return nil
		}
		remote := &codexRemote{n: n, wire: wire, ready: true, asks: map[string]*remoteAsk{}, finished: map[string]bool{},
			threads: map[string]remoteThread{"raw-1": {id: "raw-1", publicID: "pub-1", status: proto.StatusWorking, turn: "turn-r1", joined: true}}}
		n.mu.Lock()
		n.watches = map[string]*watch{"pub-1": {cancel: func() {}}}
		n.mu.Unlock()
		remote.message(codexMessage{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"raw-1","turn":{"id":"turn-r1","status":"completed"}}`)})
		waitFor(t, "codex remote native suggestion", func() bool { return n.suggests.Text("pub-1") == "Deploy to staging" })
		mu.Lock()
		got := sampleCalls
		mu.Unlock()
		if got != 1 {
			t.Fatalf("remote sample calls = %d, want 1", got)
		}
		remote.message(codexMessage{Method: "turn/started", Params: json.RawMessage(`{"threadId":"raw-1","turn":{"id":"turn-r2","status":"inProgress"}}`)})
		if s := n.suggests.Text("pub-1"); s != "" {
			t.Fatalf("remote suggestion survived turn/started: %q", s)
		}
	})
}
