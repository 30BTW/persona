package assistant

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

type fakeSampleWire struct {
	mu          sync.Mutex
	nextID      int64
	sampleCalls []map[string]any
	cancelIDs   []int64
	cancelCh    chan int64
	onSample    func(ctx context.Context, reqID int64, params map[string]any, out any) error
}

func (w *fakeSampleWire) CallWithID(ctx context.Context, method string, params any, out any, onID func(int64)) error {
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	switch method {
	case "thread/sample":
		if m, ok := params.(map[string]any); ok {
			w.sampleCalls = append(w.sampleCalls, m)
		}
	case "thread/sample/cancel":
		if m, ok := params.(map[string]any); ok {
			if reqID, ok := m["requestId"].(int64); ok {
				w.cancelIDs = append(w.cancelIDs, reqID)
				if w.cancelCh != nil {
					select {
					case w.cancelCh <- reqID:
					default:
					}
				}
			}
		}
	}
	cb := w.onSample
	w.mu.Unlock()
	if onID != nil {
		onID(id)
	}
	if method == "thread/sample" && cb != nil {
		return cb(ctx, id, params.(map[string]any), out)
	}
	return nil
}

type fakeSuggestionHost struct {
	eligible bool
	onNotify func()
	paused   []bool
}

func (h *fakeSuggestionHost) SuggestionEligible(string) bool { return h.eligible }
func (h *fakeSuggestionHost) NotifySuggestionsChanged() {
	if h.onNotify != nil {
		h.onNotify()
	}
}
func (h *fakeSuggestionHost) PauseClaudePromptSuggestions(p bool) { h.paused = append(h.paused, p) }
func (h *fakeSuggestionHost) LogSuggestion(string, ...any)        {}

func TestClaudePromptSuggestionsWantedGating(t *testing.T) {
	if !ClaudePromptSuggestionsWanted(true, "claude", "", false, false, false, false, false, assistantwire.SupervisionRoleNone, "", "2.1.318") {
		t.Fatal("expected enabled supported human chat to want --prompt-suggestions")
	}
	type spec struct {
		enabled                                      bool
		launcher, origin, routine, version           string
		isolated, router, spare, tui, hasRoundAnchor bool
		role                                         assistantwire.SupervisionRole
	}
	base := spec{enabled: true, launcher: "claude", version: "2.1.318"}
	for _, tc := range []struct {
		name string
		mod  func(*spec)
	}{
		{"switch off", func(s *spec) { s.enabled = false }},
		{"unknown version", func(s *spec) { s.version = "" }},
		{"old version", func(s *spec) { s.version = "2.1.50" }},
		{"isolated", func(s *spec) { s.isolated = true }},
		{"router", func(s *spec) { s.router = true }},
		{"spare", func(s *spec) { s.spare = true }},
		{"tui", func(s *spec) { s.tui = true }},
		{"round", func(s *spec) { s.hasRoundAnchor = true }},
		{"inbox", func(s *spec) { s.origin = "inbox" }},
		{"task", func(s *spec) { s.origin = "task" }},
		{"subagent", func(s *spec) { s.origin = "subagent" }},
		{"background role", func(s *spec) { s.role = assistantwire.SupervisionRoleBackground }},
		{"routine", func(s *spec) { s.routine = "morning" }},
		{"external", func(s *spec) { s.launcher = proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.mod(&s)
			if ClaudePromptSuggestionsWanted(s.enabled, s.launcher, s.origin, s.isolated, s.router, s.spare, s.tui, s.hasRoundAnchor, s.role, s.routine, s.version) {
				t.Fatalf("unexpectedly wanted --prompt-suggestions for %s", tc.name)
			}
		})
	}
}

func TestNativeSuggestionBookLifecycleAndPause(t *testing.T) {
	var b NativeSuggestionBook
	notified := 0
	host := &fakeSuggestionHost{onNotify: func() { notified++ }}

	if b.Set("s1", "Run the unit tests", host) || b.Text("s1") != "" {
		t.Fatal("ineligible session kept suggestion")
	}

	host.eligible = true
	if !b.Set("s1", `"Run the unit tests"`, host) || b.Text("s1") != "Run the unit tests" || notified != 1 {
		t.Fatalf("got text=%q notified=%d", b.Text("s1"), notified)
	}
	if b.Set("s1", "NONE", host) || b.Text("s1") != "Run the unit tests" {
		t.Fatalf("NONE should not replace valid suggestion: %q", b.Text("s1"))
	}

	b.SetEnabled(false, host)
	if b.Text("s1") != "" || len(host.paused) != 1 || !host.paused[0] {
		t.Fatalf("after disable: text=%q paused=%v", b.Text("s1"), host.paused)
	}
	if b.Set("s1", "Ship it", host) || b.Text("s1") != "" {
		t.Fatal("accepted suggestion while disabled")
	}

	b.SetEnabled(true, host)
	if len(host.paused) != 2 || host.paused[1] {
		t.Fatalf("after re-enable: paused=%v", host.paused)
	}
	if !b.Set("s1", "Ship it", host) || b.Text("s1") != "Ship it" {
		t.Fatalf("after re-enable text=%q", b.Text("s1"))
	}
	b.Drop("s1")
	if b.Text("s1") != "" {
		t.Fatalf("after Drop text=%q", b.Text("s1"))
	}
}

func TestNativeSuggestionBookCodexSampleSuccessCancelAndFallback(t *testing.T) {
	t.Run("success populates cache-friendly params", func(t *testing.T) {
		var b NativeSuggestionBook
		done := make(chan struct{}, 1)
		wire := &fakeSampleWire{
			onSample: func(_ context.Context, _ int64, _ map[string]any, out any) error {
				raw := `{"sourceTurnId":"turn-1","responseId":"resp-1","text":"Run go test next","inputTokens":1200,"cachedInputTokens":1100,"outputTokens":5}`
				return json.Unmarshal([]byte(raw), out)
			},
		}
		host := &fakeSuggestionHost{eligible: true, onNotify: func() { done <- struct{}{} }}
		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for sample")
		}
		if got := b.Text("s1"); got != "Run go test next" {
			t.Fatalf("got %q, want %q", got, "Run go test next")
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		if len(wire.sampleCalls) != 1 {
			t.Fatalf("sample calls = %d, want 1", len(wire.sampleCalls))
		}
		p := wire.sampleCalls[0]
		if p["threadId"] != "th-1" || p["expectedTurnId"] != "turn-1" || p["disableMcp"] != true || p["stream"] != false || p["allowInProgressTurn"] != false || p["effort"] != CodexSampleEffort || p["threadSource"] != CodexSampleThreadSource || p["turnTrigger"] != CodexSampleTurnTrigger {
			t.Fatalf("unexpected params: %+v", p)
		}
		if prompt, _ := p["prompt"].(string); !strings.Contains(prompt, "<persona-context>") || !strings.Contains(prompt, "NONE") {
			t.Fatalf("unexpected prompt: %q", prompt)
		}
	})

	t.Run("unsupported -32601 triggers markUnsupported", func(t *testing.T) {
		var b NativeSuggestionBook
		marked := make(chan struct{}, 1)
		wire := &fakeSampleWire{
			onSample: func(context.Context, int64, map[string]any, any) error {
				return &nodekit.CodexError{Code: -32601, Message: "Method not found"}
			},
		}
		b.StartCodexSample("s1", wire, "th-1", "turn-1", func() { marked <- struct{}{} }, func() bool { return true }, &fakeSuggestionHost{eligible: true})
		select {
		case <-marked:
		case <-time.After(3 * time.Second):
			t.Fatal("markUnsupported not called")
		}
		if got := b.Text("s1"); got != "" {
			t.Fatalf("unexpected text %q", got)
		}
	})

	t.Run("Drop sends thread/sample/cancel and ignores late reply", func(t *testing.T) {
		var b NativeSuggestionBook
		started := make(chan int64, 1)
		release := make(chan struct{})
		finished := make(chan struct{})
		wire := &fakeSampleWire{
			cancelCh: make(chan int64, 1),
			onSample: func(ctx context.Context, id int64, _ map[string]any, out any) error {
				defer close(finished)
				started <- id
				select {
				case <-release:
					return json.Unmarshal([]byte(`{"sourceTurnId":"turn-1","responseId":"r1","text":"Late"}`), out)
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}
		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, &fakeSuggestionHost{eligible: true})
		reqID := <-started
		if !b.Pending("s1") {
			t.Fatal("in-flight sample did not report Pending=true")
		}
		b.Drop("s1")
		select {
		case got := <-wire.cancelCh:
			if got != reqID {
				t.Fatalf("canceled reqID=%d, want %d", got, reqID)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("thread/sample/cancel not sent for reqID=%d", reqID)
		}
		close(release)
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Fatal("sample goroutine did not exit")
		}
		if b.Text("s1") != "" || b.Pending("s1") {
			t.Fatalf("after drop: text=%q pending=%v", b.Text("s1"), b.Pending("s1"))
		}
	})

	t.Run("ArmClaudeWait clears pending on timeout and notifies fallback", func(t *testing.T) {
		var b NativeSuggestionBook
		notified := make(chan struct{}, 2)
		host := &fakeSuggestionHost{eligible: true, onNotify: func() {
			select {
			case notified <- struct{}{}:
			default:
			}
		}}
		b.ArmClaudeWait("s1", 10*time.Millisecond, host)
		if !b.Pending("s1") {
			t.Fatal("ArmClaudeWait did not mark Pending=true")
		}
		select {
		case <-notified:
		case <-time.After(3 * time.Second):
			t.Fatal("ArmClaudeWait timeout did not notify")
		}
		if b.Pending("s1") {
			t.Fatal("Pending stayed true after ArmClaudeWait expired")
		}
	})

	t.Run("upstream plural composer_predictions constants", func(t *testing.T) {
		if CodexSampleThreadSource != "composer_predictions" || CodexSampleTurnTrigger != "composer_predictions" {
			t.Fatalf("got source=%q trigger=%q, want composer_predictions", CodexSampleThreadSource, CodexSampleTurnTrigger)
		}
	})
}

func TestClaudePromptSuggestionEligibleFailClosedBoundaries(t *testing.T) {
	if !ClaudePromptSuggestionEligible(false, false, false, "", false, false, false, assistantwire.SupervisionRoleNone, false, "", time.Time{}) {
		t.Fatal("expected clean idle human turn to be eligible")
	}
	if !ClaudePromptSuggestionEligible(false, false, false, "", false, false, false, assistantwire.SupervisionRoleNone, false, "", time.Now().Add(-31*time.Second)) {
		t.Fatal("expected turn interrupted >30s ago to be eligible")
	}
	type args struct {
		guest, visitor, round bool
		origin                string
		busy, compacting, sup bool
		role                  assistantwire.SupervisionRole
		bgTurn                bool
		turnError             string
		interruptedAt         time.Time
	}
	for _, tc := range []struct {
		name string
		mod  func(*args)
	}{
		{"guest", func(a *args) { a.guest = true }},
		{"visitor", func(a *args) { a.visitor = true }},
		{"round", func(a *args) { a.round = true }},
		{"origin=inbox", func(a *args) { a.origin = "inbox" }},
		{"origin=task", func(a *args) { a.origin = "task" }},
		{"origin=subagent", func(a *args) { a.origin = "subagent" }},
		{"busy", func(a *args) { a.busy = true }},
		{"compacting", func(a *args) { a.compacting = true }},
		{"supervision", func(a *args) { a.sup = true }},
		{"background role", func(a *args) { a.role = assistantwire.SupervisionRoleBackground }},
		{"bgTurn", func(a *args) { a.bgTurn = true }},
		{"turnError", func(a *args) { a.turnError = "API Error: 500" }},
		{"recent interrupt (<30s)", func(a *args) { a.interruptedAt = time.Now().Add(-5 * time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a args
			tc.mod(&a)
			if ClaudePromptSuggestionEligible(a.guest, a.visitor, a.round, a.origin, a.busy, a.compacting, a.sup, a.role, a.bgTurn, a.turnError, a.interruptedAt) {
				t.Fatalf("ClaudePromptSuggestionEligible unexpectedly returned true for %s", tc.name)
			}
		})
	}
}

func TestCodexAssistantSampleEligibleFailClosedBoundaries(t *testing.T) {
	if !CodexAssistantSampleEligible(true, "th-1", "turn-1", false, false, false, "", false, false, false, assistantwire.SupervisionRoleNone, false, "", false, false) {
		t.Fatal("expected clean completed Codex assistant turn to be eligible")
	}
	type args struct {
		turnOK                bool
		threadID, turnID      string
		guest, visitor, round bool
		origin                string
		busy, compacting, sup bool
		role                  assistantwire.SupervisionRole
		bgTurn                bool
		turnError             string
		unsupported, hasAsks  bool
	}
	base := args{turnOK: true, threadID: "th-1", turnID: "turn-1"}
	for _, tc := range []struct {
		name string
		mod  func(*args)
	}{
		{"!turnOK", func(a *args) { a.turnOK = false }},
		{"empty threadID", func(a *args) { a.threadID = "" }},
		{"empty turnID", func(a *args) { a.turnID = "" }},
		{"unsupported", func(a *args) { a.unsupported = true }},
		{"hasAsks", func(a *args) { a.hasAsks = true }},
		{"guest", func(a *args) { a.guest = true }},
		{"visitor", func(a *args) { a.visitor = true }},
		{"round", func(a *args) { a.round = true }},
		{"origin=inbox", func(a *args) { a.origin = "inbox" }},
		{"origin=task", func(a *args) { a.origin = "task" }},
		{"origin=subagent", func(a *args) { a.origin = "subagent" }},
		{"busy", func(a *args) { a.busy = true }},
		{"compacting", func(a *args) { a.compacting = true }},
		{"supervision", func(a *args) { a.sup = true }},
		{"background role", func(a *args) { a.role = assistantwire.SupervisionRoleBackground }},
		{"bgTurn", func(a *args) { a.bgTurn = true }},
		{"turnError", func(a *args) { a.turnError = "boom" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			tc.mod(&a)
			if CodexAssistantSampleEligible(a.turnOK, a.threadID, a.turnID, a.guest, a.visitor, a.round, a.origin, a.busy, a.compacting, a.sup, a.role, a.bgTurn, a.turnError, a.unsupported, a.hasAsks) {
				t.Fatalf("CodexAssistantSampleEligible unexpectedly returned true for %s", tc.name)
			}
		})
	}
}

func TestCodexAppServerSuggestionEligibleBoundaries(t *testing.T) {
	if !CodexAppServerSuggestionEligible("", "codex", "app-server", "app-server", proto.StatusDone) ||
		!CodexAppServerSuggestionEligible("", "codex", "app-server", "app-server", proto.StatusIdle) {
		t.Fatal("expected idle/done Codex app-server session without suggestion to be eligible")
	}
	for _, tc := range []struct {
		name, cur, agent, route, status string
	}{
		{"already has suggestion", "existing", "codex", "app-server", proto.StatusDone},
		{"non-codex agent", "", "claude", "app-server", proto.StatusDone},
		{"non-app-server route", "", "codex", "tui", proto.StatusDone},
		{"working status", "", "codex", "app-server", proto.StatusWorking},
		{"blocked status", "", "codex", "app-server", proto.StatusBlocked},
	} {
		if CodexAppServerSuggestionEligible(tc.cur, tc.agent, tc.route, "app-server", tc.status) {
			t.Fatalf("CodexAppServerSuggestionEligible unexpectedly returned true for %s", tc.name)
		}
	}
}
