//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudePromptSuggestionStreamLifecycleAndGating(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)

	p := &assistantProc{
		id:                "as-claude-1",
		agent:             "claude",
		launcher:          "claude",
		cwd:               t.TempDir(),
		exited:            make(chan struct{}),
		ready:             make(chan struct{}),
		stdoutDone:        nodekit.NewDoneOnce(),
		promptSuggestions: true,
	}
	n.processes.Register(p.id, "", p)
	n.state.put(p.id, sessionState{Launcher: "claude", Cwd: p.cwd, OriginKnown: true})

	// Unwatched session ignores prompt_suggestion.
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Run the unit tests","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("unwatched session kept suggestion %q", got)
	}

	// Watched human turn records cleaned suggestion and surfaces on assistantSessionsIn.
	n.mu.Lock()
	if n.watches == nil {
		n.watches = map[string]*watch{}
	}
	n.watches[p.id] = &watch{cancel: func() {}}
	n.mu.Unlock()

	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"\"Run the unit tests\"","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "Run the unit tests" {
		t.Fatalf("watched suggestion = %q, want %q", got, "Run the unit tests")
	}
	rows := n.assistantSessionsIn(nil)
	var listed proto.Session
	for _, r := range rows {
		if r.SessionID == p.id {
			listed = r
		}
	}
	if listed.Suggestion != "Run the unit tests" {
		t.Fatalf("assistantSessionsIn Suggestion = %q, want %q", listed.Suggestion, "Run the unit tests")
	}

	// New turn start via command_lifecycle drops suggestion immediately.
	n.readAssistant(p, strings.NewReader(`{"type":"command_lifecycle","command_uuid":"c1","state":"started"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("command_lifecycle started left suggestion %q", got)
	}
	// End the synthetic turn so subsequent post-turn prompt_suggestion checks run while idle.
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()

	// Background / supervision turn discards prompt_suggestion.
	noteAssistantTurnBackground(p, "supervision wake", true)
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Acknowledge update","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("background turn kept suggestion %q", got)
	}

	// Reset to human turn, verify pending interaction blocks suggestion.
	noteAssistantTurnBackground(p, "Fix the bug", false)
	n.setPendingInteractionSessions([]string{p.id})
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Should be blocked","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("pending interaction kept suggestion %q", got)
	}
	n.setPendingInteractionSessions(nil)

	// Guest / visitor / task / inbox processes never record suggestions.
	p.guest = true
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Guest hint","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("guest kept suggestion %q", got)
	}
	p.guest = false

	// Turning next_suggestions off via node.configure clears existing suggestion and blocks new ones.
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Ship it","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "Ship it" {
		t.Fatalf("before disable = %q", got)
	}
	n.setNextSuggestionsEnabled(false)
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("after disable = %q", got)
	}
	n.readAssistant(p, strings.NewReader(`{"type":"prompt_suggestion","suggestion":"Still disabled","session_id":"as-claude-1"}`+"\n"))
	if got := n.nativeSuggestionOf(p.id); got != "" {
		t.Fatalf("while disabled = %q", got)
	}
}

func TestClaudePromptSuggestionsFlagVersionAndRoleGating(t *testing.T) {
	n := codexTestNode(t)
	ctx := context.Background()

	// Unknown version -> false (safe fallback for older/mock CLIs).
	if n.claudePromptSuggestionsWanted(ctx, "claude", "", false, false, false, false, spawnRound{}, modelExecution{}) {
		t.Fatal("wanted --prompt-suggestions with unknown version")
	}

	// Old version -> false.
	n.claudeV.set("2.1.50")
	if n.claudePromptSuggestionsWanted(ctx, "claude", "", false, false, false, false, spawnRound{}, modelExecution{}) {
		t.Fatal("wanted --prompt-suggestions on older Claude CLI 2.1.50")
	}

	// Supported version -> true for normal user chat.
	n.claudeV.set("2.1.318")
	if !n.claudePromptSuggestionsWanted(ctx, "claude", "", false, false, false, false, spawnRound{}, modelExecution{}) {
		t.Fatal("expected --prompt-suggestions on Claude CLI 2.1.318")
	}

	// Blocked for isolated (guest/visitor), router, spare, TUI, supervision round, background role, task/inbox origin, external launcher, or switch off.
	for _, tc := range []struct {
		name     string
		launcher string
		origin   string
		isolated bool
		router   bool
		spare    bool
		tui      bool
		round    spawnRound
		exec     modelExecution
		disable  bool
	}{
		{name: "isolated", launcher: "claude", isolated: true},
		{name: "router", launcher: "claude", router: true},
		{name: "spare", launcher: "claude", spare: true},
		{name: "tui", launcher: "claude", tui: true},
		{name: "round", launcher: "claude", round: spawnRound{anchor: "a1"}},
		{name: "inbox", launcher: "claude", origin: originInbox},
		{name: "task", launcher: "claude", origin: "task"},
		{name: "subagent", launcher: "claude", origin: "subagent"},
		{name: "background role", launcher: "claude", exec: modelExecution{SupervisionRole: assistantwire.SupervisionRoleBackground}},
		{name: "external launcher", launcher: proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef", origin: ""},
		{name: "switch off", launcher: "claude", disable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n.setNextSuggestionsEnabled(!tc.disable)
			defer n.setNextSuggestionsEnabled(true)
			if n.claudePromptSuggestionsWanted(ctx, tc.launcher, tc.origin, tc.isolated, tc.router, tc.spare, tc.tui, tc.round, tc.exec) {
				t.Fatalf("unexpectedly wanted --prompt-suggestions for %s", tc.name)
			}
		})
	}
}

func TestCodexAssistantThreadSampleSuccessCancelAndFallback(t *testing.T) {
	t.Run("success with cache-friendly parameters", func(t *testing.T) {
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
		f.results["thread/sample"] = map[string]any{
			"sourceTurnId":      "turn-1",
			"responseId":        "resp-1",
			"text":              "Run go test next",
			"inputTokens":       1200,
			"cachedInputTokens": 1100,
			"outputTokens":      6,
		}
		f.mu.Unlock()

		p.busy = true
		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"completed"}}`))

		waitFor(t, "codex assistant native suggestion", func() bool {
			return n.nativeSuggestionOf(testThread) == "Run go test next"
		})

		sent := f.sent("thread/sample")
		if len(sent) != 1 {
			t.Fatalf("thread/sample calls = %d, want 1", len(sent))
		}
		var params map[string]any
		if err := json.Unmarshal(sent[0].Params, &params); err != nil {
			t.Fatal(err)
		}
		if params["threadId"] != testThread || params["expectedTurnId"] != "turn-1" {
			t.Fatalf("unexpected ids: %+v", params)
		}
		if params["disableMcp"] != true || params["stream"] != false || params["allowInProgressTurn"] != false {
			t.Fatalf("unexpected cache/stream flags: %+v", params)
		}
		if params["effort"] != codexSampleEffort || params["threadSource"] != codexSampleThreadSource || params["turnTrigger"] != codexSampleTurnTrigger {
			t.Fatalf("unexpected effort/source/trigger: %+v", params)
		}
		if prompt, _ := params["prompt"].(string); !strings.Contains(prompt, "<persona-context>") || !strings.Contains(prompt, "NONE") {
			t.Fatalf("unexpected prompt: %q", prompt)
		}

		// Starting a new turn drops the suggestion immediately.
		c.notification("turn/started", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-2","status":"inProgress"}}`))
		if got := n.nativeSuggestionOf(testThread); got != "" {
			t.Fatalf("suggestion survived turn/started: %q", got)
		}
	})

	t.Run("unsupported method records capability and does not retry", func(t *testing.T) {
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
		if got := n.nativeSuggestionOf(testThread); got != "" {
			t.Fatalf("unsupported app-server left suggestion %q", got)
		}

		// Second completed turn must skip thread/sample once marked unsupported.
		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-2","status":"completed"}}`))
		time.Sleep(30 * time.Millisecond)
		if got := len(f.sent("thread/sample")); got != 1 {
			t.Fatalf("thread/sample retried after -32601: got %d calls, want 1", got)
		}
	})

	t.Run("cancels in-flight sample with thread/sample/cancel on drop", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, c, f := newFakeCodex(t, n, t.TempDir())
		p.id, c.threadID = testThread, testThread
		n.processes.Register(testThread, "", p)
		n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd, OriginKnown: true})
		n.mu.Lock()
		n.watches = map[string]*watch{testThread: {cancel: func() {}}}
		n.mu.Unlock()

		sampleStarted := make(chan int64, 1)
		releaseSample := make(chan struct{})
		var cancelMu sync.Mutex
		var canceledID int64

		origWrite := c.writeMessage
		c.writeMessage = func(b []byte) error {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(b, &req) == nil {
				if req.Method == "thread/sample" {
					sampleStarted <- req.ID
					go func(id int64) {
						<-releaseSample
						c.receive(codexMessage{ID: json.RawMessage(jsonNumber(id)), Result: json.RawMessage(`{"sourceTurnId":"turn-1","responseId":"r1","text":"Late reply"}`)})
					}(req.ID)
					return nil
				}
				if req.Method == "thread/sample/cancel" {
					var p struct {
						RequestID int64 `json:"requestId"`
					}
					_ = json.Unmarshal(req.Params, &p)
					cancelMu.Lock()
					canceledID = p.RequestID
					cancelMu.Unlock()
					c.receive(codexMessage{ID: json.RawMessage(jsonNumber(req.ID)), Result: json.RawMessage(`{}`)})
					return nil
				}
			}
			if origWrite != nil {
				return origWrite(b)
			}
			return p.write(b)
		}
		_ = f

		c.notification("turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"completed"}}`))
		var reqID int64
		select {
		case reqID = <-sampleStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("thread/sample never started")
		}

		n.dropSuggestion(testThread)
		waitFor(t, "thread/sample/cancel sent", func() bool {
			cancelMu.Lock()
			defer cancelMu.Unlock()
			return canceledID == reqID
		})
		close(releaseSample)
		time.Sleep(30 * time.Millisecond)
		if got := n.nativeSuggestionOf(testThread); got != "" {
			t.Fatalf("late sample populated suggestion %q after cancel", got)
		}
	})
}

func jsonNumber(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestCodexRemoteThreadSamplePopulatesAndDrops(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)

	var mu sync.Mutex
	var sampleCalls int
	wire := &codexConn{
		n:       n,
		pending: map[int64]chan codexReply{},
		ended:   make(chan struct{}),
	}
	wire.writeMessage = func(b []byte) error {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(b, &req) == nil && req.Method == "thread/sample" {
			mu.Lock()
			sampleCalls++
			mu.Unlock()
			go wire.receive(codexMessage{
				ID:     json.RawMessage(jsonNumber(req.ID)),
				Result: json.RawMessage(`{"sourceTurnId":"turn-r1","responseId":"resp-r1","text":"Deploy to staging"}`),
			})
		}
		return nil
	}

	remote := &codexRemote{
		n:     n,
		wire:  wire,
		ready: true,
		threads: map[string]remoteThread{
			"raw-1": {id: "raw-1", publicID: "pub-1", status: proto.StatusWorking, turn: "turn-r1", joined: true},
		},
		asks:     map[string]*remoteAsk{},
		finished: map[string]bool{},
	}
	n.mu.Lock()
	n.watches = map[string]*watch{"pub-1": {cancel: func() {}}}
	n.mu.Unlock()

	remote.message(codexMessage{
		Method: "turn/completed",
		Params: json.RawMessage(`{"threadId":"raw-1","turn":{"id":"turn-r1","status":"completed"}}`),
	})

	waitFor(t, "codex remote native suggestion", func() bool {
		return n.nativeSuggestionOf("pub-1") == "Deploy to staging"
	})
	mu.Lock()
	gotCalls := sampleCalls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("remote thread/sample calls = %d, want 1", gotCalls)
	}

	// Next turn started clears it immediately.
	remote.message(codexMessage{
		Method: "turn/started",
		Params: json.RawMessage(`{"threadId":"raw-1","turn":{"id":"turn-r2","status":"inProgress"}}`),
	})
	if got := n.nativeSuggestionOf("pub-1"); got != "" {
		t.Fatalf("remote suggestion survived turn/started: %q", got)
	}
}
