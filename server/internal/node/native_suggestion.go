package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Native cache-reusing next-message predictions in the node (#49310):
//   - Claude Code headless (`claude -p`): starts with `--prompt-suggestions` when the installed CLI supports it
//     and `next_suggestions` is enabled, consumes stream-json `prompt_suggestion` events, pauses or discards
//     during background/automated/unwatched turns, and drops immediately when a new turn starts or input goes in.
//   - Codex app-server (`assistant_codex*` and `codex_remote`): after a completed non-background watched turn,
//     issues one cache-friendly `thread/sample` RPC (`expectedTurnId`, `disableMcp: true`, low effort, `stream: false`,
//     `allowInProgressTurn: false`, `threadSource`, `turnTrigger`), cancels in-flight sampling via `thread/sample/cancel`
//     on new input or turn start, and remembers unsupported app-servers so the hub's `suggest.next` fallback handles them.

const (
	nativeSuggestionMaxRunes = 200
	codexSampleTimeout       = 20 * time.Second
	codexSampleCancelTimeout = 3 * time.Second
	codexSampleThreadSource  = "composer_prediction"
	codexSampleTurnTrigger   = "composer_prediction"
	codexSampleEffort        = "low"
)

func claudePromptSuggestionsMinVer() [3]int { return [3]int{2, 1, 200} }

type sampleCancelTarget struct {
	stop context.CancelFunc
	wire *codexConn
	req  int64
}

func (n *Node) nextSuggestionsEnabled() bool {
	if n == nil {
		return false
	}
	return !n.nextSuggestsOff.Load()
}

func (n *Node) setNextSuggestionsEnabled(on bool) {
	if n == nil {
		return
	}
	prevOff := n.nextSuggestsOff.Swap(!on)
	var dropped bool
	var toCancel []sampleCancelTarget
	if !on {
		n.mu.Lock()
		for _, st := range n.suggests {
			if st == nil {
				continue
			}
			if st.native != "" {
				st.native = ""
				dropped = true
			}
			if st.sampleStop != nil || (st.sampleWire != nil && st.sampleReq > 0) {
				toCancel = append(toCancel, sampleCancelTarget{stop: st.sampleStop, wire: st.sampleWire, req: st.sampleReq})
				st.sampleStop = nil
				st.sampleWire = nil
				st.sampleReq = 0
			}
		}
		n.mu.Unlock()
	}
	for _, t := range toCancel {
		runSampleCancel(t)
	}
	if prevOff != !on {
		n.syncClaudePromptSuggestionPause(!on)
		if dropped {
			n.notifySessionsSoon()
		}
	}
}

func (n *Node) syncClaudePromptSuggestionPause(paused bool) {
	if n == nil {
		return
	}
	n.mu.Lock()
	var procs []*assistantProc
	for _, p := range n.processes.Active() {
		if p.agent == "claude" && p.promptSuggestions && p.stdin != nil && p.alive() {
			procs = append(procs, p)
		}
	}
	n.mu.Unlock()
	for _, p := range procs {
		go func(proc *assistantProc) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = proc.control(ctx, map[string]any{"subtype": "set_prompt_suggestions_paused", "paused": paused})
		}(p)
	}
}

// claudeSupportsPromptSuggestions reports whether the installed Claude CLI version supports `--prompt-suggestions`.
// When the version is unknown (never probed or fake test script), returns false so older/mock CLIs never fail startup.
func (n *Node) claudeSupportsPromptSuggestions(ctx context.Context) bool {
	if n == nil {
		return false
	}
	v := n.claudeV.cached()
	if v == "" && ctx != nil {
		v = n.claudeV.get(ctx)
	}
	return versionAtLeast(v, claudePromptSuggestionsMinVer())
}

// claudePromptSuggestionsWanted reports whether a headless Claude assistant process should start with
// `--prompt-suggestions`. Guests, visitors, routers, supervision rounds, warm spares, interactive TUI bridges,
// external launchers, and automated/task/inbox origins never opt in.
func (n *Node) claudePromptSuggestionsWanted(ctx context.Context, launcher, origin string, isolated, router, spare, tui bool, round spawnRound, exec modelExecution) bool {
	if isolated || router || spare || tui || round.anchor != "" || proto.IsExternalLauncher(launcher) {
		return false
	}
	if !n.nextSuggestionsEnabled() {
		return false
	}
	if origin == originInbox || origin == "task" || origin == "subagent" {
		return false
	}
	if exec.SupervisionRole == assistantwire.SupervisionRoleBackground || exec.Source.Routine != "" {
		return false
	}
	return n.claudeSupportsPromptSuggestions(ctx)
}

// isSessionWatched reports whether any client is currently watching session id via session.watch.
func (n *Node) isSessionWatched(id string) bool {
	if n == nil || id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.watches[id] != nil || n.waiting[id] != nil
}

// nativeSuggestionOf returns the stored native suggestion for session id, or "" if none.
func (n *Node) nativeSuggestionOf(id string) string {
	if n == nil || id == "" || !n.nextSuggestionsEnabled() {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if st := n.suggests[id]; st != nil {
		return st.native
	}
	return ""
}

// setNativeSuggestion records a cleaned native suggestion for id and notifies the hub when it changes.
func (n *Node) setNativeSuggestion(id, raw string) bool {
	if n == nil || id == "" {
		return false
	}
	clean := cleanNativeSuggestion(raw)
	if clean == "" || !n.nextSuggestionsEnabled() || !n.isSessionWatched(id) || n.hasPendingInteraction(id) || n.activeAskTable().Active(id) {
		return false
	}
	n.mu.Lock()
	if n.suggests == nil {
		n.suggests = map[string]*suggestState{}
	}
	st := n.suggests[id]
	if st == nil {
		st = &suggestState{}
		n.suggests[id] = st
	}
	changed := st.native != clean
	st.native = clean
	n.mu.Unlock()
	if changed {
		n.notifySessionsSoon()
	}
	return changed
}

// dropNativeSuggestion clears any stored native suggestion for id and cancels any in-flight Codex thread/sample.
func (n *Node) dropNativeSuggestion(id string) {
	if n == nil || id == "" {
		return
	}
	n.mu.Lock()
	var target sampleCancelTarget
	if st := n.suggests[id]; st != nil {
		st.native = ""
		target = sampleCancelTarget{stop: st.sampleStop, wire: st.sampleWire, req: st.sampleReq}
		st.sampleStop = nil
		st.sampleWire = nil
		st.sampleReq = 0
	}
	n.mu.Unlock()
	runSampleCancel(target)
}

func runSampleCancel(t sampleCancelTarget) {
	if t.stop != nil {
		t.stop()
	}
	if t.wire != nil && t.req > 0 {
		wire, reqID := t.wire, t.req
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), codexSampleCancelTimeout)
			defer cancel()
			_ = wire.call(ctx, "thread/sample/cancel", map[string]any{"requestId": reqID}, nil)
		}()
	}
}

// recordClaudePromptSuggestion handles a stream-json `prompt_suggestion` event emitted by `claude -p --prompt-suggestions`.
func (n *Node) recordClaudePromptSuggestion(p *assistantProc, raw string) {
	if n == nil || p == nil || p.guest || p.visitor || p.round {
		return
	}
	if p.origin == originInbox || p.origin == "task" || p.origin == "subagent" {
		return
	}
	p.mu.Lock()
	busy := p.busy || p.compacting
	sup := p.model.supervision || p.model.SupervisionRole == assistantwire.SupervisionRoleBackground
	bgTurn := p.lastTurnBackground
	failed := p.turnError != "" || !p.interruptedAt.IsZero() && time.Since(p.interruptedAt) < 30*time.Second
	p.mu.Unlock()
	if busy || sup || bgTurn || failed {
		return
	}
	n.setNativeSuggestion(p.id, raw)
}

// noteAssistantTurnBackground records whether the turn about to start on p is a background/automated turn
// (supervision delivery, injected wake/routine/relay input) so native predictions are suppressed for it.
func noteAssistantTurnBackground(p *assistantProc, text string, supervision bool) {
	if p == nil {
		return
	}
	bg := supervision || isBackgroundInputText(text)
	p.mu.Lock()
	p.lastTurnBackground = bg
	p.mu.Unlock()
}

func isBackgroundInputText(text string) bool {
	if in := prompts.ParseInjected(text); in != nil && !prompts.ContinuesOwnWork(in) {
		return true
	}
	return false
}

// codexSampleUnsupported reports whether an app-server error indicates that `thread/sample` is not supported
// by this Codex version (JSON-RPC -32601 method not found or explicit unsupported method error).
func codexSampleUnsupported(err error) bool {
	if codexMethodMissing(err) {
		return true
	}
	var ce *codexError
	if errors.As(err, &ce) {
		low := strings.ToLower(ce.Message)
		if strings.Contains(low, "unknown method") || strings.Contains(low, "method not found") || strings.Contains(low, "unsupported") {
			return true
		}
	}
	return false
}

// callWithID sends a JSON-RPC request on codexConn and invokes onID(requestID) right before writing it on the wire
// so callers can cancel the in-flight request with `thread/sample/cancel`.
func (c *codexConn) callWithID(ctx context.Context, method string, params any, out any, onID func(int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("codex app-server exited")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan codexReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if onID != nil {
		onID(id)
	}
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	ended := c.ended
	if ended == nil && c.p != nil {
		ended = c.p.exited
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			return r.Err
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ended:
		return errors.New("codex app-server exited")
	case <-ctx.Done():
		return ctx.Err()
	}
}

type codexThreadSampleResponse struct {
	SourceTurnID      string  `json:"sourceTurnId"`
	ResponseID        string  `json:"responseId"`
	Text              *string `json:"text"`
	InputTokens       *int64  `json:"inputTokens,omitempty"`
	CachedInputTokens *int64  `json:"cachedInputTokens,omitempty"`
	OutputTokens      *int64  `json:"outputTokens,omitempty"`
}

func codexSampleParams(threadID, expectedTurnID string) map[string]any {
	return map[string]any{
		"threadId":            threadID,
		"expectedTurnId":      expectedTurnID,
		"allowInProgressTurn": false,
		"prompt":              prompts.RenderCodexThreadSamplePrompt(),
		"stream":              false,
		"effort":              codexSampleEffort,
		"threadSource":        codexSampleThreadSource,
		"turnTrigger":         codexSampleTurnTrigger,
		"disableMcp":          true,
	}
}

// maybeSampleCodexAssistant triggers a cache-reusing `thread/sample` call on a Codex assistant app-server
// right after a completed human turn.
func (n *Node) maybeSampleCodexAssistant(p *assistantProc, c *codexConn, threadID, turnID string, turnOK bool) {
	if n == nil || p == nil || c == nil || !turnOK || threadID == "" || turnID == "" {
		return
	}
	if p.guest || p.visitor || p.round || p.origin == originInbox || p.origin == "task" || p.origin == "subagent" {
		return
	}
	p.mu.Lock()
	skip := p.busy || p.compacting || p.model.supervision || p.model.SupervisionRole == assistantwire.SupervisionRoleBackground || p.lastTurnBackground || p.turnError != ""
	p.mu.Unlock()
	if skip {
		return
	}
	c.mu.Lock()
	unsupported := c.sampleUnsupported || len(c.asks) > 0
	c.mu.Unlock()
	if unsupported {
		return
	}
	n.startCodexThreadSample(p.id, c, threadID, turnID, func() {
		c.mu.Lock()
		c.sampleUnsupported = true
		c.mu.Unlock()
	}, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy && !p.compacting && p.turnError == ""
	})
}

// maybeSampleThread triggers a cache-reusing `thread/sample` call on a shared Codex app-server
// (`codex_remote`) after a completed root-thread turn.
func (c *codexRemote) maybeSampleThread(t remoteThread, turnID string, turnOK bool) {
	if c == nil || c.n == nil || !turnOK || t.id == "" || t.publicID == "" || turnID == "" || t.parent != "" || t.archived || t.provisional || !t.joined {
		return
	}
	c.mu.Lock()
	wire := c.wire
	unsupported := c.sampleUnsupported
	hasAsk := false
	for _, a := range c.asks {
		if a.thread == t.id {
			hasAsk = true
			break
		}
	}
	c.mu.Unlock()
	if wire == nil || unsupported || hasAsk || t.plan != nil {
		return
	}
	c.n.startCodexThreadSample(t.publicID, wire, t.id, turnID, func() {
		c.mu.Lock()
		c.sampleUnsupported = true
		c.mu.Unlock()
	}, func() bool {
		c.mu.Lock()
		cur, ok := c.threads[t.id]
		c.mu.Unlock()
		return ok && cur.turn == "" && cur.ended == turnID && cur.status != proto.StatusWorking && cur.status != proto.StatusBlocked && cur.failure == "" && !cur.interrupted && cur.plan == nil
	})
}

func (n *Node) startCodexThreadSample(sessionID string, wire *codexConn, threadID, turnID string, markUnsupported func(), stillIdle func() bool) {
	if n == nil || wire == nil || sessionID == "" || threadID == "" || turnID == "" {
		return
	}
	if !n.nextSuggestionsEnabled() || !n.isSessionWatched(sessionID) || n.hasPendingInteraction(sessionID) || n.activeAskTable().Active(sessionID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexSampleTimeout)
	var oldTarget sampleCancelTarget
	n.mu.Lock()
	if n.suggests == nil {
		n.suggests = map[string]*suggestState{}
	}
	st := n.suggests[sessionID]
	if st == nil {
		st = &suggestState{}
		n.suggests[sessionID] = st
	}
	oldTarget = sampleCancelTarget{stop: st.sampleStop, wire: st.sampleWire, req: st.sampleReq}
	st.native = ""
	st.sampleStop = cancel
	st.sampleWire = wire
	st.sampleReq = 0
	n.mu.Unlock()
	runSampleCancel(oldTarget)

	go func() {
		defer cancel()
		var resp codexThreadSampleResponse
		err := wire.callWithID(ctx, "thread/sample", codexSampleParams(threadID, turnID), &resp, func(reqID int64) {
			n.mu.Lock()
			if cur := n.suggests[sessionID]; cur == st && cur.sampleWire == wire && ctx.Err() == nil {
				cur.sampleReq = reqID
			}
			n.mu.Unlock()
		})
		if err != nil {
			if codexSampleUnsupported(err) && markUnsupported != nil {
				markUnsupported()
				n.logf("codex %s: app-server does not support thread/sample; falling back to hub suggest.next", short(sessionID))
			}
			n.mu.Lock()
			if cur := n.suggests[sessionID]; cur == st && cur.sampleWire == wire {
				cur.sampleStop = nil
				cur.sampleWire = nil
				cur.sampleReq = 0
			}
			n.mu.Unlock()
			return
		}
		var text string
		if resp.Text != nil {
			text = cleanNativeSuggestion(*resp.Text)
		}
		if text == "" || ctx.Err() != nil || !n.nextSuggestionsEnabled() || !n.isSessionWatched(sessionID) || n.hasPendingInteraction(sessionID) || n.activeAskTable().Active(sessionID) || (stillIdle != nil && !stillIdle()) {
			n.mu.Lock()
			if cur := n.suggests[sessionID]; cur == st && cur.sampleWire == wire {
				cur.sampleStop = nil
				cur.sampleWire = nil
				cur.sampleReq = 0
			}
			n.mu.Unlock()
			return
		}
		n.mu.Lock()
		changed := false
		if cur := n.suggests[sessionID]; cur == st && cur.sampleWire == wire && ctx.Err() == nil {
			cur.native = text
			cur.sampleStop = nil
			cur.sampleWire = nil
			cur.sampleReq = 0
			changed = true
		}
		n.mu.Unlock()
		if changed {
			n.notifySessionsSoon()
		}
	}()
}

// cleanNativeSuggestion normalizes a native engine prediction: single line, unquoted, bounded length,
// returning "" for empty or explicit NONE replies.
func cleanNativeSuggestion(out string) string {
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
	if t == "" || strings.EqualFold(strings.Trim(t, ".。 "), "none") || utf8.RuneCountInString(t) > nativeSuggestionMaxRunes {
		return ""
	}
	return t
}
