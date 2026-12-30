package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Native cache-reusing next-message predictions (#49310):
//   - Claude Code headless (`claude -p`): starts with `--prompt-suggestions` when the installed CLI supports it
//     and `next_suggestions` is enabled, consumes stream-json `prompt_suggestion` events, pauses or discards
//     during background/automated/unwatched turns, and drops immediately when a new turn starts or input goes in.
//   - Codex app-server (`assistant_codex*` and `codex_remote`): after a completed non-background watched turn,
//     issues one cache-friendly `thread/sample` RPC (`expectedTurnId`, `disableMcp: true`, low effort, `stream: false`,
//     `allowInProgressTurn: false`, `threadSource`, `turnTrigger`), cancels in-flight sampling via `thread/sample/cancel`
//     on new input or turn start, and remembers unsupported app-servers so the hub's `suggest.next` fallback handles them.

const (
	NativeSuggestionMaxRunes = 200
	ClaudeSuggestionGrace    = 4 * time.Second
	CodexSampleTimeout       = 20 * time.Second
	CodexSampleCancelTimeout = 3 * time.Second
	CodexSampleThreadSource  = "composer_predictions"
	CodexSampleTurnTrigger   = "composer_predictions"
	CodexSampleEffort        = "low"
)

var claudePromptSuggestionsMinVer = [3]int{2, 1, 200}

// SampleWire abstracts a Codex app-server JSON-RPC connection for `thread/sample` and `thread/sample/cancel`.
type SampleWire interface {
	CallWithID(ctx context.Context, method string, params any, out any, onID func(int64)) error
}

// NativeSuggestionHost connects NativeSuggestionBook to node-side watch, interaction, pause, and notification hooks.
type NativeSuggestionHost interface {
	SuggestionEligible(id string) bool
	NotifySuggestionsChanged()
	PauseClaudePromptSuggestions(paused bool)
	LogSuggestion(format string, args ...any)
}

type codexSampleResponse struct {
	SourceTurnID      string  `json:"sourceTurnId"`
	ResponseID        string  `json:"responseId"`
	Text              *string `json:"text"`
	InputTokens       *int64  `json:"inputTokens,omitempty"`
	CachedInputTokens *int64  `json:"cachedInputTokens,omitempty"`
	OutputTokens      *int64  `json:"outputTokens,omitempty"`
}

// ClaudePromptSuggestionsWanted reports whether a headless Claude process should start with `--prompt-suggestions`.
func ClaudePromptSuggestionsWanted(enabled bool, launcher, origin string, isolated, router, spare, tui, hasRoundAnchor bool, role assistantwire.SupervisionRole, routine, version string) bool {
	if !enabled || isolated || router || spare || tui || hasRoundAnchor || proto.IsExternalLauncher(launcher) {
		return false
	}
	if origin == "inbox" || origin == "task" || origin == "subagent" {
		return false
	}
	if role == assistantwire.SupervisionRoleBackground || routine != "" {
		return false
	}
	return termhost.VersionAtLeast(version, claudePromptSuggestionsMinVer)
}

// IsBackgroundInputText reports whether user-role input text is an automated/injected turn rather than owner input.
func IsBackgroundInputText(text string) bool {
	in := prompts.ParseInjected(text)
	return in != nil && !prompts.ContinuesOwnWork(in)
}

// CodexSampleUnsupported reports whether an app-server error indicates that `thread/sample` is unsupported.
func CodexSampleUnsupported(err error) bool {
	var ce *nodekit.CodexError
	if errors.As(err, &ce) {
		if ce.Code == -32601 {
			return true
		}
		low := strings.ToLower(ce.Message)
		return strings.Contains(low, "unknown method") || strings.Contains(low, "method not found") || strings.Contains(low, "unsupported")
	}
	return false
}

// CodexSampleParams builds the cache-friendly JSON-RPC parameters for `thread/sample`.
func CodexSampleParams(threadID, expectedTurnID string) map[string]any {
	return map[string]any{
		"threadId":            threadID,
		"expectedTurnId":      expectedTurnID,
		"allowInProgressTurn": false,
		"prompt":              prompts.RenderCodexThreadSamplePrompt(),
		"stream":              false,
		"effort":              CodexSampleEffort,
		"threadSource":        CodexSampleThreadSource,
		"turnTrigger":         CodexSampleTurnTrigger,
		"disableMcp":          true,
	}
}

// CleanNativeSuggestion normalizes a native engine prediction: single line, unquoted, bounded length,
// returning "" for empty or explicit NONE replies.
func CleanNativeSuggestion(out string) string {
	t := strings.TrimSpace(out)
	if strings.ContainsAny(t, "\r\n") {
		return ""
	}
	// i18n-ignore: quote marks a model may wrap its answer in, matched and stripped, never shown
	for _, q := range [][2]string{{`"`, `"`}, {"“", "”"}, {"「", "」"}, {"'", "'"}, {"`", "`"}} {
		if len(t) >= len(q[0])+len(q[1]) && strings.HasPrefix(t, q[0]) && strings.HasSuffix(t, q[1]) {
			t = strings.TrimSpace(t[len(q[0]) : len(t)-len(q[1])])
		}
	}
	// i18n-ignore: full stops a model may end its "NONE" with, matched and stripped, never shown
	if t == "" || strings.EqualFold(strings.Trim(t, ".。 "), "none") || utf8.RuneCountInString(t) > NativeSuggestionMaxRunes {
		return ""
	}
	return t
}

type codexSampleAttempt struct {
	stop context.CancelFunc
	wire SampleWire
	req  int64
	done chan struct{}
}

type nativeSuggestionEntry struct {
	text         string // terminal screen-read suggestion (Claude Code in pane)
	status       string // last status seen for terminal screen-read transitions
	scanned      context.CancelFunc
	native       string // headless Claude --prompt-suggestions or Codex thread/sample
	nativeWaiter *time.Timer
	sample       *codexSampleAttempt
}

type cancelTarget struct {
	stop context.CancelFunc
	wire SampleWire
	req  int64
}

// NativeSuggestionBook owns per-session terminal screen-read suggestions, native suggestions,
// and in-flight Codex `thread/sample` requests. Its zero value is ready for use with next_suggestions enabled.
type NativeSuggestionBook struct {
	off     atomic.Bool
	mu      sync.Mutex
	entries map[string]*nativeSuggestionEntry
}

// NoteTerminalStatus follows a terminal Claude session's status: when a turn ends it schedules screen reads
// at reads via readPane, and when a turn starts it clears the terminal suggestion.
func (b *NativeSuggestionBook) NoteTerminalStatus(id, pane, status string, reads []time.Duration, readPane func(context.Context, string) (string, error), poke func()) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]*nativeSuggestionEntry{}
	}
	st := b.entries[id]
	if st == nil {
		b.entries[id] = &nativeSuggestionEntry{status: status}
		return ""
	}
	prev := st.status
	st.status = status
	switch {
	case status == proto.StatusWorking:
		st.text = ""
		if st.scanned != nil {
			st.scanned()
			st.scanned = nil
		}
	case (prev == proto.StatusWorking || prev == proto.StatusBlocked) && (status == proto.StatusIdle || status == proto.StatusDone):
		if st.scanned != nil {
			st.scanned()
		}
		ctx, cancel := context.WithCancel(context.Background())
		st.scanned = cancel
		go b.readTerminal(ctx, id, pane, reads, readPane, poke)
	}
	return st.text
}

func (b *NativeSuggestionBook) readTerminal(ctx context.Context, id, pane string, reads []time.Duration, readPane func(context.Context, string) (string, error), poke func()) {
	start := time.Now()
	for _, at := range reads {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(start.Add(at))):
		}
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		text, err := readPane(rctx, pane)
		cancel()
		if err != nil {
			continue
		}
		in := screen.ClaudeInput(text)
		if in.Draft {
			return
		}
		if in.Suggestion != "" {
			b.mu.Lock()
			if st := b.entries[id]; st != nil && ctx.Err() == nil {
				st.text = in.Suggestion
			}
			b.mu.Unlock()
			if poke != nil {
				poke()
			}
			return
		}
	}
}

// Enabled reports whether `next_suggestions` is currently enabled (default true).
func (b *NativeSuggestionBook) Enabled() bool {
	return b != nil && !b.off.Load()
}

// SetEnabled updates `next_suggestions`, clearing stored native suggestions, canceling in-flight samples,
// and pausing/unpausing live Claude headless processes when toggled.
func (b *NativeSuggestionBook) SetEnabled(on bool, h NativeSuggestionHost) {
	if b == nil {
		return
	}
	prevOff := b.off.Swap(!on)
	var dropped bool
	var toCancel []cancelTarget
	if !on {
		b.mu.Lock()
		for _, e := range b.entries {
			if e.native != "" {
				e.native = ""
				dropped = true
			}
			if e.nativeWaiter != nil {
				e.nativeWaiter.Stop()
				e.nativeWaiter = nil
				dropped = true
			}
			if e.sample != nil {
				toCancel = append(toCancel, cancelTarget{stop: e.sample.stop, wire: e.sample.wire, req: e.sample.req})
				e.sample = nil
				dropped = true
			}
		}
		b.mu.Unlock()
	}
	for _, t := range toCancel {
		runCancelTarget(t)
	}
	if prevOff != !on {
		if h != nil {
			h.PauseClaudePromptSuggestions(!on)
			if dropped {
				h.NotifySuggestionsChanged()
			}
		}
	}
}

// Text returns the stored native suggestion for session id, or "" if disabled or absent.
func (b *NativeSuggestionBook) Text(id string) string {
	if b == nil || id == "" || !b.Enabled() {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil {
		return e.native
	}
	return ""
}

// Pending reports whether session id is currently awaiting an asynchronous native prediction
// (Claude headless `--prompt-suggestions` grace window or an in-flight Codex `thread/sample` RPC).
func (b *NativeSuggestionBook) Pending(id string) bool {
	if b == nil || id == "" || !b.Enabled() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && e.native == "" {
		return e.nativeWaiter != nil || e.sample != nil
	}
	return false
}

// ArmClaudeWait marks id as awaiting a Claude stream-json `prompt_suggestion` frame for up to grace
// (default ClaudeSuggestionGrace when <= 0). If no frame arrives in time, pending clears and NotifySuggestionsChanged fires.
func (b *NativeSuggestionBook) ArmClaudeWait(id string, grace time.Duration, h NativeSuggestionHost) {
	if b == nil || id == "" || !b.Enabled() || (h != nil && !h.SuggestionEligible(id)) {
		return
	}
	if grace <= 0 {
		grace = ClaudeSuggestionGrace
	}
	b.mu.Lock()
	if b.entries == nil {
		b.entries = map[string]*nativeSuggestionEntry{}
	}
	e := b.entries[id]
	if e == nil {
		e = &nativeSuggestionEntry{}
		b.entries[id] = e
	}
	if e.native != "" {
		b.mu.Unlock()
		return
	}
	if e.nativeWaiter != nil {
		e.nativeWaiter.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(grace, func() {
		b.mu.Lock()
		cleared := false
		if cur := b.entries[id]; cur == e && cur.nativeWaiter == timer {
			cur.nativeWaiter = nil
			cleared = true
		}
		b.mu.Unlock()
		if cleared && h != nil {
			h.NotifySuggestionsChanged()
		}
	})
	e.nativeWaiter = timer
	b.mu.Unlock()
}

// Set records a cleaned native suggestion for id when eligible and notifies on change.
func (b *NativeSuggestionBook) Set(id, raw string, h NativeSuggestionHost) bool {
	if b == nil || id == "" || !b.Enabled() {
		return false
	}
	clean := CleanNativeSuggestion(raw)
	if h != nil && !h.SuggestionEligible(id) {
		return false
	}
	b.mu.Lock()
	if b.entries == nil {
		b.entries = map[string]*nativeSuggestionEntry{}
	}
	e := b.entries[id]
	if e == nil {
		e = &nativeSuggestionEntry{}
		b.entries[id] = e
	}
	wasWaiting := e.nativeWaiter != nil
	if e.nativeWaiter != nil {
		e.nativeWaiter.Stop()
		e.nativeWaiter = nil
	}
	changed := false
	if clean != "" {
		changed = e.native != clean
		e.native = clean
	}
	b.mu.Unlock()
	if (changed || wasWaiting) && h != nil {
		h.NotifySuggestionsChanged()
	}
	return changed
}

// Drop forgets id's terminal and native suggestions and cancels any in-flight screen scan or Codex `thread/sample`.
func (b *NativeSuggestionBook) Drop(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	var target cancelTarget
	if e := b.entries[id]; e != nil {
		e.text = ""
		e.native = ""
		if e.nativeWaiter != nil {
			e.nativeWaiter.Stop()
			e.nativeWaiter = nil
		}
		if e.scanned != nil {
			e.scanned()
			e.scanned = nil
		}
		if e.sample != nil {
			target = cancelTarget{stop: e.sample.stop, wire: e.sample.wire, req: e.sample.req}
			e.sample = nil
		}
	}
	b.mu.Unlock()
	runCancelTarget(target)
}

// DropNative forgets only id's native suggestion and cancels any in-flight Codex `thread/sample`.
func (b *NativeSuggestionBook) DropNative(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	var target cancelTarget
	if e := b.entries[id]; e != nil {
		e.native = ""
		if e.nativeWaiter != nil {
			e.nativeWaiter.Stop()
			e.nativeWaiter = nil
		}
		if e.sample != nil {
			target = cancelTarget{stop: e.sample.stop, wire: e.sample.wire, req: e.sample.req}
			e.sample = nil
		}
	}
	b.mu.Unlock()
	runCancelTarget(target)
}

// StartCodexSample runs one asynchronous `thread/sample` call for sessionID and stores the cleaned reply.
func (b *NativeSuggestionBook) StartCodexSample(sessionID string, wire SampleWire, threadID, turnID string, markUnsupported func(), stillIdle func() bool, h NativeSuggestionHost) {
	if b == nil || wire == nil || sessionID == "" || threadID == "" || turnID == "" {
		return
	}
	if !b.Enabled() || (h != nil && !h.SuggestionEligible(sessionID)) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), CodexSampleTimeout)
	attempt := &codexSampleAttempt{
		stop: cancel,
		wire: wire,
		done: make(chan struct{}),
	}
	var oldTarget cancelTarget
	b.mu.Lock()
	if b.entries == nil {
		b.entries = map[string]*nativeSuggestionEntry{}
	}
	e := b.entries[sessionID]
	if e == nil {
		e = &nativeSuggestionEntry{}
		b.entries[sessionID] = e
	}
	if e.sample != nil {
		oldTarget = cancelTarget{stop: e.sample.stop, wire: e.sample.wire, req: e.sample.req}
	}
	e.native = ""
	e.sample = attempt
	b.mu.Unlock()
	runCancelTarget(oldTarget)

	go func() {
		defer close(attempt.done)
		defer cancel()
		var resp codexSampleResponse
		err := wire.CallWithID(ctx, "thread/sample", CodexSampleParams(threadID, turnID), &resp, func(reqID int64) {
			b.mu.Lock()
			if cur := b.entries[sessionID]; cur == e && cur.sample == attempt && ctx.Err() == nil {
				attempt.req = reqID
			}
			b.mu.Unlock()
		})
		if err != nil {
			if CodexSampleUnsupported(err) && markUnsupported != nil {
				markUnsupported()
				if h != nil {
					shortID := sessionID
					if len(shortID) > 8 {
						shortID = shortID[:8]
					}
					h.LogSuggestion("codex %s: app-server does not support thread/sample; falling back to hub suggest.next", shortID)
				}
			}
			b.mu.Lock()
			cleared := false
			if cur := b.entries[sessionID]; cur == e && cur.sample == attempt {
				cur.sample = nil
				cleared = true
			}
			b.mu.Unlock()
			if cleared && h != nil {
				h.NotifySuggestionsChanged()
			}
			return
		}
		var text string
		if resp.Text != nil {
			text = CleanNativeSuggestion(*resp.Text)
		}
		if text == "" || ctx.Err() != nil || !b.Enabled() || (h != nil && !h.SuggestionEligible(sessionID)) || (stillIdle != nil && !stillIdle()) {
			b.mu.Lock()
			cleared := false
			if cur := b.entries[sessionID]; cur == e && cur.sample == attempt {
				cur.sample = nil
				cleared = true
			}
			b.mu.Unlock()
			if cleared && h != nil {
				h.NotifySuggestionsChanged()
			}
			return
		}
		b.mu.Lock()
		changed := false
		if cur := b.entries[sessionID]; cur == e && cur.sample == attempt && ctx.Err() == nil {
			cur.native = text
			cur.sample = nil
			changed = true
		}
		b.mu.Unlock()
		if changed && h != nil {
			h.NotifySuggestionsChanged()
		}
	}()
}

// ClaudePromptSuggestionEligible reports whether a headless Claude turn may record a `prompt_suggestion` event.
func ClaudePromptSuggestionEligible(guest, visitor, round bool, origin string, busy, compacting, supervision bool, role assistantwire.SupervisionRole, bgTurn bool, turnError string, interruptedAt time.Time) bool {
	if guest || visitor || round || origin == "inbox" || origin == "task" || origin == "subagent" {
		return false
	}
	if busy || compacting || supervision || role == assistantwire.SupervisionRoleBackground || bgTurn || turnError != "" {
		return false
	}
	if !interruptedAt.IsZero() && time.Since(interruptedAt) < 30*time.Second {
		return false
	}
	return true
}

// CodexAssistantSampleEligible reports whether a completed Codex assistant turn may trigger `thread/sample`.
func CodexAssistantSampleEligible(turnOK bool, threadID, turnID string, guest, visitor, round bool, origin string, busy, compacting, supervision bool, role assistantwire.SupervisionRole, bgTurn bool, turnError string, unsupported, hasAsks bool) bool {
	if !turnOK || threadID == "" || turnID == "" || unsupported || hasAsks {
		return false
	}
	if guest || visitor || round || origin == "inbox" || origin == "task" || origin == "subagent" {
		return false
	}
	return !busy && !compacting && !supervision && role != assistantwire.SupervisionRoleBackground && !bgTurn && turnError == ""
}

// CodexAppServerSuggestionEligible reports whether a listed Codex pane on app-server route may surface a native suggestion.
func CodexAppServerSuggestionEligible(current, route, appServerRoute, status string) bool {
	return current == "" && route == appServerRoute && (status == proto.StatusDone || status == proto.StatusIdle)
}

// PauseClaudePromptSuggestions invokes pauseFn on each eligible live Claude process.
func PauseClaudePromptSuggestions(paused bool, procs []func(context.Context, map[string]any) error) {
	for _, send := range procs {
		go func(fn func(context.Context, map[string]any) error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = fn(ctx, map[string]any{"subtype": "set_prompt_suggestions_paused", "paused": paused})
		}(send)
	}
}

func runCancelTarget(t cancelTarget) {
	if t.stop != nil {
		t.stop()
	}
	if t.wire != nil && t.req > 0 {
		wire, reqID := t.wire, t.req
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), CodexSampleCancelTimeout)
			defer cancel()
			_ = wire.CallWithID(ctx, "thread/sample/cancel", map[string]any{"requestId": reqID}, nil, nil)
		}()
	}
}
