package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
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

type controlledSampleResult struct {
	text string
	err  error
}

type controlledSampleCall struct {
	reqID     int64
	ctx       context.Context
	turnID    string
	allowOnID chan struct{}
	onIDDone  chan struct{}
	release   chan controlledSampleResult
}

type controlledSampleWire struct {
	mu           sync.Mutex
	nextID       int64
	deferFirstID bool
	calls        chan *controlledSampleCall
	cancels      chan int64
}

func newControlledSampleWire() *controlledSampleWire {
	return &controlledSampleWire{
		calls:   make(chan *controlledSampleCall, 8),
		cancels: make(chan int64, 8),
	}
}

func (w *controlledSampleWire) CallWithID(ctx context.Context, method string, params any, out any, onID func(int64)) error {
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	deferID := w.deferFirstID && id == 1
	w.mu.Unlock()

	switch method {
	case "thread/sample/cancel":
		if m, ok := params.(map[string]any); ok {
			if reqID, ok := m["requestId"].(int64); ok {
				w.cancels <- reqID
			}
		}
		return nil
	case "thread/sample":
		turnID := ""
		if m, ok := params.(map[string]any); ok {
			turnID, _ = m["expectedTurnId"].(string)
		}
		call := &controlledSampleCall{
			reqID:     id,
			ctx:       ctx,
			turnID:    turnID,
			allowOnID: make(chan struct{}),
			onIDDone:  make(chan struct{}),
			release:   make(chan controlledSampleResult, 1),
		}
		if !deferID {
			if onID != nil {
				onID(id)
			}
			close(call.onIDDone)
			w.calls <- call
		} else {
			w.calls <- call
			<-call.allowOnID
			if onID != nil {
				onID(id)
			}
			close(call.onIDDone)
		}
		res := <-call.release
		if res.err != nil {
			return res.err
		}
		raw, err := json.Marshal(codexSampleResponse{
			SourceTurnID: turnID,
			ResponseID:   "resp",
			Text:         &res.text,
		})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	default:
		return nil
	}
}

func (b *NativeSuggestionBook) currentSampleDone(id string) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && e.sample != nil {
		return e.sample.done
	}
	return nil
}

func waitChan[T any](t *testing.T, ch <-chan T, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		var zero T
		return zero
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func TestNativeSuggestionBookCodexSampleReplacementAttempts(t *testing.T) {
	t.Run("same wire earlier sample error finishes before replacement publishes", func(t *testing.T) {
		var b NativeSuggestionBook
		wire := newControlledSampleWire()
		var notifies atomic.Int32
		host := &fakeSuggestionHost{eligible: true, onNotify: func() { notifies.Add(1) }}

		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire.calls, "first sample start")

		b.StartCodexSample("s1", wire, "th-1", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire.calls, "replacement sample start")
		if canceled := waitChan(t, wire.cancels, "cancel for first sample"); canceled != call1.reqID {
			t.Fatalf("canceled reqID=%d, want %d", canceled, call1.reqID)
		}
		waitClosed(t, call1.ctx.Done(), "first sample ctx canceled")

		// Earlier sample returns error after replacement registered; replacement must stay pending.
		call1.release <- controlledSampleResult{err: call1.ctx.Err()}
		waitClosed(t, done1, "first sample goroutine exit")

		if !b.Pending("s1") {
			t.Fatal("replacement sample lost Pending=true after earlier sample cleanup")
		}
		if got := b.Text("s1"); got != "" {
			t.Fatalf("unexpected text before replacement completes: %q", got)
		}
		if got := notifies.Load(); got != 0 {
			t.Fatalf("earlier sample cleanup fired %d unexpected notifications", got)
		}

		call2.release <- controlledSampleResult{text: "Run the node assistant tests"}
		waitClosed(t, done2, "replacement sample goroutine exit")

		if b.Pending("s1") {
			t.Fatal("Pending stayed true after replacement published")
		}
		if got := b.Text("s1"); got != "Run the node assistant tests" {
			t.Fatalf("got %q, want %q", got, "Run the node assistant tests")
		}
		if got := notifies.Load(); got != 1 {
			t.Fatalf("notifies=%d, want 1", got)
		}
	})

	t.Run("same wire earlier sample late reply does not clear replacement", func(t *testing.T) {
		var b NativeSuggestionBook
		wire := newControlledSampleWire()
		var notifies atomic.Int32
		host := &fakeSuggestionHost{eligible: true, onNotify: func() { notifies.Add(1) }}

		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire.calls, "first sample start")

		b.StartCodexSample("s1", wire, "th-1", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire.calls, "replacement sample start")
		waitChan(t, wire.cancels, "cancel for first sample")
		waitClosed(t, call1.ctx.Done(), "first sample ctx canceled")

		// Earlier sample returns a non-error late text payload (hits ctx.Err() != nil cleanup path).
		call1.release <- controlledSampleResult{text: "Stale suggestion"}
		waitClosed(t, done1, "first sample goroutine exit")

		if !b.Pending("s1") || b.Text("s1") != "" || notifies.Load() != 0 {
			t.Fatalf("after stale reply: pending=%v text=%q notifies=%d", b.Pending("s1"), b.Text("s1"), notifies.Load())
		}

		call2.release <- controlledSampleResult{text: "Fresh suggestion"}
		waitClosed(t, done2, "replacement sample goroutine exit")

		if b.Pending("s1") || b.Text("s1") != "Fresh suggestion" || notifies.Load() != 1 {
			t.Fatalf("after replacement reply: pending=%v text=%q notifies=%d", b.Pending("s1"), b.Text("s1"), notifies.Load())
		}
	})

	t.Run("same wire replacement finishes before earlier sample completes", func(t *testing.T) {
		var b NativeSuggestionBook
		wire := newControlledSampleWire()
		var notifies atomic.Int32
		host := &fakeSuggestionHost{eligible: true, onNotify: func() { notifies.Add(1) }}

		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire.calls, "first sample start")

		b.StartCodexSample("s1", wire, "th-1", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire.calls, "replacement sample start")
		waitChan(t, wire.cancels, "cancel for first sample")
		waitClosed(t, call1.ctx.Done(), "first sample ctx canceled")

		// Replacement finishes first.
		call2.release <- controlledSampleResult{text: "Ship the fix"}
		waitClosed(t, done2, "replacement sample goroutine exit")

		if b.Pending("s1") || b.Text("s1") != "Ship the fix" || notifies.Load() != 1 {
			t.Fatalf("after replacement: pending=%v text=%q notifies=%d", b.Pending("s1"), b.Text("s1"), notifies.Load())
		}

		// Earlier sample completes afterward; it must not disturb the published suggestion.
		call1.release <- controlledSampleResult{err: call1.ctx.Err()}
		waitClosed(t, done1, "first sample goroutine exit")

		if b.Pending("s1") || b.Text("s1") != "Ship the fix" || notifies.Load() != 1 {
			t.Fatalf("after earlier completion: pending=%v text=%q notifies=%d", b.Pending("s1"), b.Text("s1"), notifies.Load())
		}
	})

	t.Run("same wire replacement remains cancelable after earlier sample finishes", func(t *testing.T) {
		var b NativeSuggestionBook
		wire := newControlledSampleWire()
		host := &fakeSuggestionHost{eligible: true}

		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire.calls, "first sample start")

		b.StartCodexSample("s1", wire, "th-1", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire.calls, "replacement sample start")
		if canceled := waitChan(t, wire.cancels, "cancel for first sample"); canceled != call1.reqID {
			t.Fatalf("canceled reqID=%d, want %d", canceled, call1.reqID)
		}

		call1.release <- controlledSampleResult{err: context.Canceled}
		waitClosed(t, done1, "first sample goroutine exit")

		if !b.Pending("s1") {
			t.Fatal("replacement not pending before Drop")
		}
		b.Drop("s1")
		waitClosed(t, call2.ctx.Done(), "replacement ctx canceled")
		if canceled := waitChan(t, wire.cancels, "cancel for replacement sample"); canceled != call2.reqID {
			t.Fatalf("canceled replacement reqID=%d, want %d", canceled, call2.reqID)
		}
		call2.release <- controlledSampleResult{err: call2.ctx.Err()}
		waitClosed(t, done2, "replacement goroutine exit")

		if b.Pending("s1") || b.Text("s1") != "" {
			t.Fatalf("after Drop: pending=%v text=%q", b.Pending("s1"), b.Text("s1"))
		}
	})

	t.Run("same wire late onID from earlier sample does not overwrite replacement request ID", func(t *testing.T) {
		var b NativeSuggestionBook
		wire := newControlledSampleWire()
		wire.deferFirstID = true
		host := &fakeSuggestionHost{eligible: true}

		b.StartCodexSample("s1", wire, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire.calls, "first sample start before onID")

		b.StartCodexSample("s1", wire, "th-1", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire.calls, "replacement sample start")
		waitClosed(t, call1.ctx.Done(), "first sample ctx canceled")

		// Release the deferred onID callback on the earlier attempt after replacement registered.
		close(call1.allowOnID)
		waitClosed(t, call1.onIDDone, "first sample deferred onID")
		call1.release <- controlledSampleResult{err: call1.ctx.Err()}
		waitClosed(t, done1, "first sample goroutine exit")

		b.DropNative("s1")
		waitClosed(t, call2.ctx.Done(), "replacement ctx canceled")
		if canceled := waitChan(t, wire.cancels, "cancel for replacement sample"); canceled != call2.reqID {
			t.Fatalf("canceled reqID=%d, want replacement reqID %d", canceled, call2.reqID)
		}
		call2.release <- controlledSampleResult{err: call2.ctx.Err()}
		waitClosed(t, done2, "replacement goroutine exit")
	})

	t.Run("new connection cancels previous wire and publishes replacement", func(t *testing.T) {
		var b NativeSuggestionBook
		wire1 := newControlledSampleWire()
		wire2 := newControlledSampleWire()
		var notifies atomic.Int32
		host := &fakeSuggestionHost{eligible: true, onNotify: func() { notifies.Add(1) }}

		b.StartCodexSample("s1", wire1, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire1.calls, "wire1 sample start")

		b.StartCodexSample("s1", wire2, "th-2", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire2.calls, "wire2 sample start")
		if canceled := waitChan(t, wire1.cancels, "wire1 cancel"); canceled != call1.reqID {
			t.Fatalf("wire1 canceled reqID=%d, want %d", canceled, call1.reqID)
		}
		waitClosed(t, call1.ctx.Done(), "wire1 sample ctx canceled")

		call1.release <- controlledSampleResult{err: call1.ctx.Err()}
		waitClosed(t, done1, "wire1 sample goroutine exit")

		if !b.Pending("s1") || notifies.Load() != 0 {
			t.Fatalf("after wire1 cleanup: pending=%v notifies=%d", b.Pending("s1"), notifies.Load())
		}

		call2.release <- controlledSampleResult{text: "Check the new connection"}
		waitClosed(t, done2, "wire2 sample goroutine exit")

		if b.Pending("s1") || b.Text("s1") != "Check the new connection" || notifies.Load() != 1 {
			t.Fatalf("after wire2 publish: pending=%v text=%q notifies=%d", b.Pending("s1"), b.Text("s1"), notifies.Load())
		}
	})

	t.Run("new connection replacement can be canceled on the new wire", func(t *testing.T) {
		var b NativeSuggestionBook
		wire1 := newControlledSampleWire()
		wire2 := newControlledSampleWire()
		host := &fakeSuggestionHost{eligible: true}

		b.StartCodexSample("s1", wire1, "th-1", "turn-1", nil, func() bool { return true }, host)
		done1 := b.currentSampleDone("s1")
		call1 := waitChan(t, wire1.calls, "wire1 sample start")

		b.StartCodexSample("s1", wire2, "th-2", "turn-2", nil, func() bool { return true }, host)
		done2 := b.currentSampleDone("s1")
		call2 := waitChan(t, wire2.calls, "wire2 sample start")
		waitChan(t, wire1.cancels, "wire1 cancel")

		call1.release <- controlledSampleResult{err: context.Canceled}
		waitClosed(t, done1, "wire1 sample goroutine exit")

		b.Drop("s1")
		waitClosed(t, call2.ctx.Done(), "wire2 sample ctx canceled")
		if canceled := waitChan(t, wire2.cancels, "wire2 cancel"); canceled != call2.reqID {
			t.Fatalf("wire2 canceled reqID=%d, want %d", canceled, call2.reqID)
		}
		call2.release <- controlledSampleResult{err: call2.ctx.Err()}
		waitClosed(t, done2, "wire2 sample goroutine exit")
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
	if !CodexAppServerSuggestionEligible("", "app-server", "app-server", proto.StatusDone) ||
		!CodexAppServerSuggestionEligible("", "app-server", "app-server", proto.StatusIdle) {
		t.Fatal("expected idle/done Codex app-server session without suggestion to be eligible")
	}
	for _, tc := range []struct {
		name, cur, route, status string
	}{
		{"already has suggestion", "existing", "app-server", proto.StatusDone},
		{"non-app-server route", "", "tui", proto.StatusDone},
		{"working status", "", "app-server", proto.StatusWorking},
		{"blocked status", "", "app-server", proto.StatusBlocked},
	} {
		if CodexAppServerSuggestionEligible(tc.cur, tc.route, "app-server", tc.status) {
			t.Fatalf("CodexAppServerSuggestionEligible unexpectedly returned true for %s", tc.name)
		}
	}
}
