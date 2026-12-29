package suggestnext

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The strip over an empty composer displays Session.Suggestion. An agent can offer a specific next step
// when it finishes a turn. Otherwise a native engine hint (Claude Code terminal or headless prompt suggestion,
// or Codex app-server thread/sample) can supply one, or the hub's small model can propose one for a watched
// chat when next_suggestions is on (default on). All sources go through the same risk check. The fill and
// send actions belong to the owner (docs/assistant/assistant.md "Next-message suggestions").

const (
	suggestMaxMessages     = 8
	suggestMaxChars        = 12000
	suggestMaxRunes        = 200 // a longer answer is not one message the user would send as it is
	suggestTurns           = 4   // turns read back: enough for suggestMaxMessages user and assistant messages
	suggestMaxTokens       = 1024
	suggestCallTimeout     = 45 * time.Second // the whole suggestion: reading the messages, the model call
	suggestMaxSignals      = 6
	suggestMaxSignalChars  = 1200
	suggestMaxSignalRunes  = 180
	suggestMaxChangedFiles = 8
	suggestMaxPlanItems    = 4
)

// Reply is one session's suggestion as the session lists show it (Decorate); its zero value is none.
type Reply struct {
	text     string
	proposed bool // explicitly offered in the agent's final work report
}

// nextSuggest holds one session's visible suggestion or its in-flight read.
type nextSuggest struct {
	Reply
	cancel          context.CancelFunc // cancels the active explicit probe or fallback model call; nil once finished
	modelCancel     context.CancelFunc // cancels only the Hub fallback model phase (never the explicit-next read)
	probingExplicit bool               // true while reading the turn for an explicit closeout proposal
	nativeArrived   bool               // true once a node-side native suggestion was observed for this turn
	awaitingNative  bool               // waiting for a node-side native prediction to land or clear before falling back to Hub model
	fallbackQueued  bool               // true if pending cleared empty while probingExplicit was still running
}

type nextSuggestBook struct {
	mu sync.Mutex
	m  map[[2]string]*nextSuggest // machine, session
	// done, set by the root's tests (hooks.go), sees every call end (its suggestion, "" for none).
	done func(machine, sid, text string)
}

// Standalone chats can offer a reply; a child agent cannot speak for its parent's turn.
func standaloneSuggestion(sess *proto.Session) bool {
	return !sess.IsSubagent && sess.ParentThreadID == "" && !strings.Contains(sess.SessionID, "@")
}

// claudeInTerminal: Claude Code in a terminal pane, whose suggestion the node reads off the screen.
func claudeInTerminal(sess *proto.Session) bool {
	return sess.PaneID != "" && (sess.Agent == "" || sess.Agent == "claude")
}

// Drop forgets the session's suggestion and cancels a call still on its way: a turn started or a message went
// in. It reports whether there was one to drop.
func (c *Component) Drop(machine, sid string) bool {
	b := &c.nextSug
	k := [2]string{machine, sid}
	b.mu.Lock()
	st := b.m[k]
	delete(b.m, k)
	b.mu.Unlock()
	if st == nil {
		return false
	}
	if st.cancel != nil {
		st.cancel()
	}
	return st.text != ""
}

// nonHumanSession reports whether sess is an automated/non-human session (background wake, scheduled run,
// or automated origin) that must not invoke the fallback suggestion model.
func nonHumanSession(sess *proto.Session) bool {
	if sess.WokeByTask || sess.Origin == "task" || sess.Origin == "inbox" || sess.Origin == "subagent" {
		return true
	}
	if h := sess.Hierarchy; h != nil && (h.ScheduledRun || h.RuntimeDispatch) {
		return true
	}
	return false
}

func (c *Component) fallbackModelEligible(ctx context.Context, machine string, sess proto.Session) bool {
	return standaloneSuggestion(&sess) && sess.PendingInteractions == 0 && !sess.Starting && !c.host.TurnFailed(sess) &&
		!claudeInTerminal(&sess) && sess.Suggestion == "" && !nonHumanSession(&sess) &&
		c.host.SessionWatched(machine, sess.SessionID) && c.host.NextSuggestionsOn(ctx)
}

// TurnEnded is told of every turn that ended (working to done or idle, the root's fleet_sessions.go): it starts
// the turn's one suggestion when the rules say so, and reports whether it did.
func (c *Component) TurnEnded(machine string, sess proto.Session) bool {
	ctx := context.Background()
	if !standaloneSuggestion(&sess) || sess.PendingInteractions > 0 || sess.Starting {
		return false
	}
	if c.host.TurnFailed(sess) {
		return false
	}
	// An explicit proposal belongs to this turn even if its owner opens the app later.
	// Only a watched, human-interactive chat without its own native suggestion (terminal or node-provided)
	// may call the fallback small model while next_suggestions is enabled.
	// When the node reports NativeSuggestionPending, check for an explicit reportedNextStep immediately but
	// defer the Hub fallback model until the node either produces a native suggestion or clears pending.
	modelEligible := !claudeInTerminal(&sess) && sess.Suggestion == "" && !nonHumanSession(&sess) &&
		c.host.SessionWatched(machine, sess.SessionID) && c.host.NextSuggestionsOn(ctx)
	awaitingNative := modelEligible && sess.NativeSuggestionPending()
	model := modelEligible && !awaitingNative
	cctx, cancel := context.WithTimeout(ctx, suggestCallTimeout)
	st := &nextSuggest{
		cancel:          cancel,
		probingExplicit: true,
		nativeArrived:   sess.Suggestion != "",
		awaitingNative:  awaitingNative,
	}
	k := [2]string{machine, sess.SessionID}
	b := &c.nextSug
	b.mu.Lock()
	if b.m == nil {
		b.m = map[[2]string]*nextSuggest{}
	}
	old := b.m[k]
	b.m[k] = st
	b.mu.Unlock()
	if old != nil && old.cancel != nil {
		old.cancel()
	}
	go c.runTurnSuggestion(cctx, cancel, k, st, model)
	return true
}

func (c *Component) runTurnSuggestion(cctx context.Context, cancel context.CancelFunc, k [2]string, st *nextSuggest, allowModel bool) {
	defer cancel()
	machine, sid := k[0], k[1]
	b := &c.nextSug

	items, step, ok := c.readExplicitNext(cctx, machine, sid, allowModel)
	b.mu.Lock()
	if b.m[k] != st {
		done := b.done
		b.mu.Unlock()
		if done != nil {
			done(machine, sid, "")
		}
		return
	}
	st.probingExplicit = false
	if cctx.Err() != nil {
		delete(b.m, k)
		done := b.done
		b.mu.Unlock()
		if done != nil {
			done(machine, sid, "")
		}
		return
	}
	if step != "" {
		reply := Reply{text: step, proposed: true}
		st.Reply, st.cancel, st.modelCancel, st.awaitingNative, st.fallbackQueued = reply, nil, nil, false, false
		done := b.done
		b.mu.Unlock()
		c.host.PublishSessions(machine)
		if done != nil {
			done(machine, sid, reply.text)
		}
		return
	}
	// No explicit closeout proposal. Decide whether to wait for native, run the Hub model fallback, or finish empty.
	if st.nativeArrived {
		delete(b.m, k)
		done := b.done
		b.mu.Unlock()
		if done != nil {
			done(machine, sid, "")
		}
		return
	}
	runModel := allowModel
	if st.fallbackQueued {
		st.fallbackQueued = false
		runModel = true
	}
	if !runModel {
		if st.awaitingNative {
			// Keep the placeholder armed until ObserveSession sees either a native suggestion or pending cleared.
			st.cancel = nil
		} else {
			delete(b.m, k)
		}
		done := b.done
		b.mu.Unlock()
		if done != nil {
			done(machine, sid, "")
		}
		return
	}
	mctx, mcancel := context.WithCancel(cctx)
	st.modelCancel = mcancel
	b.mu.Unlock()
	defer mcancel()

	// If TurnEnded only fetched 1 turn (awaitingNative was true when it started) and pending cleared while
	// probingExplicit was in flight, fetch the full fallback context window now.
	if !allowModel || !ok {
		items, ok = c.readSuggestionItems(mctx, machine, sid, suggestTurns)
	}
	var reply Reply
	if ok && mctx.Err() == nil {
		reply = c.makeModelSuggestion(mctx, machine, sid, items)
	}
	b.mu.Lock()
	if b.m[k] != st {
		reply = Reply{}
	} else if mctx.Err() != nil || cctx.Err() != nil || st.nativeArrived || reply.text == "" {
		delete(b.m, k)
		reply = Reply{}
	} else {
		st.Reply, st.cancel, st.modelCancel, st.awaitingNative = reply, nil, nil, false
	}
	done := b.done
	b.mu.Unlock()
	if reply.text != "" {
		c.host.PublishSessions(machine)
	}
	if done != nil {
		done(machine, sid, reply.text)
	}
}

// ObserveSession reconciles an already-stopped session row with in-flight or deferred Hub fallback suggestions:
//   - If a native suggestion arrived on sess, keep any explicit closeout proposal (completed or still probing)
//     intact while cancelling any non-proposed Hub model fallback and suppressing future fallback.
//   - If a turn was waiting on a node-side native prediction (awaitingNative) and the node cleared
//     NativeSuggestionPending without producing a suggestion, launch the Hub `suggest.next` fallback once.
func (c *Component) ObserveSession(machine string, sess proto.Session) {
	if sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle {
		return
	}
	k := [2]string{machine, sess.SessionID}
	b := &c.nextSug
	b.mu.Lock()
	st := b.m[k]
	if st == nil {
		b.mu.Unlock()
		return
	}
	if sess.Suggestion != "" {
		st.nativeArrived = true
		st.awaitingNative = false
		st.fallbackQueued = false
		if st.proposed || st.probingExplicit {
			// Explicit closeout proposal takes precedence over native suggestions: keep it intact or let its
			// in-flight explicit-only read finish without running the Hub fallback model.
			b.mu.Unlock()
			return
		}
		cancel := st.modelCancel
		if cancel == nil {
			cancel = st.cancel
		}
		delete(b.m, k)
		b.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	if !st.awaitingNative || sess.NativeSuggestionPending() || st.nativeArrived {
		b.mu.Unlock()
		return
	}
	// Node cleared NativeSuggestionPending with no native suggestion: transition once to Hub fallback.
	st.awaitingNative = false
	ctx := context.Background()
	if !c.fallbackModelEligible(ctx, machine, sess) {
		if st.text == "" && st.cancel == nil && !st.probingExplicit {
			delete(b.m, k)
		}
		b.mu.Unlock()
		return
	}
	if st.probingExplicit {
		// Let the in-flight explicit-next probe finish first so an explicit closeout proposal is never cancelled;
		// if it finds none, runTurnSuggestion will proceed directly to the Hub model fallback once.
		st.fallbackQueued = true
		b.mu.Unlock()
		return
	}
	cctx, cancel := context.WithTimeout(ctx, suggestCallTimeout)
	next := &nextSuggest{cancel: cancel, modelCancel: cancel}
	b.m[k] = next
	b.mu.Unlock()
	go func() {
		defer cancel()
		items, ok := c.readSuggestionItems(cctx, machine, sess.SessionID, suggestTurns)
		var reply Reply
		if ok && cctx.Err() == nil {
			reply = c.makeModelSuggestion(cctx, machine, sess.SessionID, items)
		}
		b.mu.Lock()
		if b.m[k] != next {
			reply = Reply{}
		} else if cctx.Err() != nil || next.nativeArrived || reply.text == "" {
			delete(b.m, k)
			reply = Reply{}
		} else {
			next.Reply, next.cancel, next.modelCancel = reply, nil, nil
		}
		done := b.done
		b.mu.Unlock()
		if reply.text != "" {
			c.host.PublishSessions(machine)
		}
		if done != nil {
			done(machine, sess.SessionID, reply.text)
		}
	}()
}

// Suggestions snapshots the machine's current suggestions by session.
func (c *Component) Suggestions(machine string) map[string]Reply {
	b := &c.nextSug
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[string]Reply
	for k, st := range b.m {
		if k[0] == machine && st.text != "" {
			if out == nil {
				out = map[string]Reply{}
			}
			out[k[1]] = st.Reply
		}
	}
	return out
}

// Decorate shows hub's suggestion for sess on it and marks a risky one; risky says whether a text names a risky action.
// A reported next step takes precedence over a guess from the terminal or the small model.
// Each source uses the same fill-only treatment for a risky suggestion.
func Decorate(sess *proto.Session, hub map[string]Reply, risky func(string) bool) {
	if r := hub[sess.SessionID]; r.text != "" && standaloneSuggestion(sess) &&
		(sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle) && sess.PendingInteractions == 0 &&
		(r.proposed || sess.Suggestion == "" && !claudeInTerminal(sess)) {
		sess.Suggestion = r.text
	}
	sess.SuggestionRisky = sess.Suggestion != "" && suggestionRisky(sess.Suggestion, risky)
}

// readSuggestionItems fetches the last count turns for sid on machine.
func (c *Component) readSuggestionItems(ctx context.Context, machine, sid string, count int) ([]proto.Item, bool) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "turns": count, "lazy_images": true}, &res); err != nil {
		c.host.Logf("suggest %s: %v", textfmt.Short(sid), err)
		return nil, false
	}
	return res.Items, true
}

// readExplicitNext reads the turn (or suggestTurns when model is allowed so the fallback shares one RPC)
// and extracts an explicit closeout proposal if the agent offered one.
func (c *Component) readExplicitNext(ctx context.Context, machine, sid string, model bool) ([]proto.Item, string, bool) {
	count := 1
	if model {
		count = suggestTurns
	}
	items, ok := c.readSuggestionItems(ctx, machine, sid, count)
	if !ok {
		return nil, "", false
	}
	return items, c.reportedNextStep(ctx, machine, sid, items), true
}

// makeModelSuggestion calls the Hub's small fallback model on items.
func (c *Component) makeModelSuggestion(ctx context.Context, machine, sid string, items []proto.Item) Reply {
	if ctx.Err() != nil {
		return Reply{}
	}
	if latestTurnIsBackground(items) {
		return Reply{}
	}
	turns := suggestionTurns(items)
	if len(turns) == 0 {
		return Reply{}
	}
	signals := latestTurnSignals(c.host.LastTurn(items))
	system := prompts.RenderNextMessage(prompts.NextMessage{Language: answerlang.Of(c.host.Hello(ctx).Locale)})
	r, err := c.host.Models().PurposeModel(models.PurposeSuggestNext).Chat(ctx, ai.Request{System: system,
		Messages: []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderNextMessageContext(prompts.NextMessageInput{Turns: turns, Signals: signals})}}, MaxTokens: suggestMaxTokens})
	if err != nil {
		if ctx.Err() == nil && !ai.IsPaused(err) {
			c.host.Logf("suggest %s: %v", textfmt.Short(sid), err)
		}
		return Reply{}
	}
	if r.Truncated {
		return Reply{}
	}
	return Reply{text: cleanSuggestion(r.Text)}
}

// reportedNextStep only reads the most recent assistant answer, after the last user input,
// tool or thought. A truncated preview cannot establish where its work report ends.
func (c *Component) reportedNextStep(ctx context.Context, machine, sid string, items []proto.Item) string {
	last := c.host.LastTurn(items)
	for i := len(last) - 1; i >= 0; i-- {
		it := last[i]
		if it.Kind == schedule.TurnDurationKind || it.Kind == proto.KindNotice && !it.IsError && it.Text != turnread.UserStoppedNotice && it.ModelRefusal == nil {
			continue
		}
		if !proposalAnswer(it) {
			return ""
		}
		if it.FullSize > 0 {
			if it.ID == "" {
				return ""
			}
			full, err := c.host.FullItem(ctx, machine, sid, it.ID)
			if err != nil || full.ID != it.ID || full.FullSize > 0 || !proposalAnswer(full) {
				return ""
			}
			it = full
		}
		if record := c.host.DeliveryCloseout(it.Text); record != "" {
			rec, _, _ := closeout.Parse(record)
			return rec.Next
		}
		return ""
	}
	return ""
}

// Only the agent's own visible text can offer its owner an action.
func proposalAnswer(it proto.Item) bool {
	return it.Role == "assistant" && it.Kind == proto.KindText && !it.IsError && it.Task == nil &&
		it.ModelRefusal == nil && !it.CodexHeartbeatQuiet &&
		it.Injected == nil && it.Source == nil && it.From == "" && !it.Wake && it.ToolUseID == "" && it.Image == nil
}

// latestTurnIsBackground reports whether the most recent turn in items was initiated by a background/automated
// wake (a folded background round, injected routine/relay/supervision input, wake notice, or cross-session From)
// rather than by the human user.
func latestTurnIsBackground(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.ToolUseID != "" || it.Withdrawn {
			continue
		}
		if it.Wake || it.From != "" {
			return true
		}
		if it.Injected != nil {
			return !prompts.ContinuesOwnWork(it.Injected)
		}
		if in := prompts.ParseInjected(it.Text); in != nil {
			return !prompts.ContinuesOwnWork(in)
		}
		if src := prompts.ItemSource(it); src != nil {
			if prompts.BackgroundRoundKind(it.Text, src) != "" {
				return true
			}
			if src.Kind != "" && !src.OwnerSubscribed {
				return true
			}
		}
		return false
	}
	return false
}

// suggestionTurns are the visible user and assistant messages the model reads: the last suggestMaxMessages, oldest
// first, suggestMaxChars characters in all (the newest kept whole first, an older one cut from its start).
// Background rounds and <persona-context> snapshots are excluded so the model only sees real human-assistant dialogue.
func suggestionTurns(items []proto.Item) []prompts.NextMessageTurn {
	var rounds prompts.BackgroundRounds
	bg := make([]bool, len(items))
	for i, it := range items {
		bg[i] = rounds.In(it)
	}
	var picked []prompts.NextMessageTurn
	left := suggestMaxChars
	for i := len(items) - 1; i >= 0 && len(picked) < suggestMaxMessages && left > 0; i-- {
		if bg[i] {
			continue
		}
		it := &items[i]
		if it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") || it.Image != nil ||
			it.Injected != nil || it.Wake || it.Compact != nil || it.ToolUseID != "" || it.From != "" || it.Withdrawn {
			continue
		}
		text := it.Text
		if it.Role == "user" {
			text = compat.StripContextBlocks(text, "", false)
		}
		text = strings.TrimSpace(text)
		if it.Role == "assistant" {
			text = strings.TrimSpace(wire.AssistantCardText(text))
		}
		if text == "" {
			continue
		}
		if n := utf8.RuneCountInString(text); n > left {
			r := []rune(text)
			text = "…" + string(r[n-left+1:])
		}
		left -= utf8.RuneCountInString(text)
		picked = append(picked, prompts.NextMessageTurn{Role: it.Role, Text: text})
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

// latestTurnSignals extracts concise, sanitized work signals from the latest turn: modified files,
// failed commands/tool errors, and remaining unfinished plan items. Raw tool logs are never passed through.
func latestTurnSignals(last []proto.Item) []string {
	if len(last) == 0 {
		return nil
	}
	toolByID := make(map[string]proto.Item)
	var changedFiles []string
	seenFiles := make(map[string]bool)
	addFile := func(path string) {
		name := sanitizeSignalPath(path)
		if name == "" || seenFiles[name] || len(changedFiles) >= suggestMaxChangedFiles {
			return
		}
		seenFiles[name] = true
		changedFiles = append(changedFiles, name)
	}
	var failures []string
	var latestPlan *proto.PlanSnapshot
	for _, it := range last {
		switch it.Kind {
		case proto.KindToolUse:
			if it.ToolUseID != "" {
				toolByID[it.ToolUseID] = it
			}
		case proto.KindToolResult:
			call := toolByID[it.ToolUseID]
			failed := toolResultFailed(it)
			if !failed {
				for _, p := range toolUseEditedFiles(call) {
					addFile(p)
				}
				if it.Outcome != nil {
					for _, f := range it.Outcome.Files {
						addFile(f.Path)
					}
				}
			}
			if it.PlanSnapshot != nil {
				latestPlan = it.PlanSnapshot
			}
			if line := failedToolSignal(it, call); line != "" {
				failures = append(failures, line)
			}
		}
	}
	var signals []string
	left := suggestMaxSignalChars
	addSignal := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(signals) >= suggestMaxSignals || left <= 0 {
			return
		}
		if n := utf8.RuneCountInString(s); n > suggestMaxSignalRunes {
			r := []rune(s)
			s = string(r[:suggestMaxSignalRunes-1]) + "…"
		}
		if n := utf8.RuneCountInString(s); n > left {
			return
		} else {
			left -= n
		}
		signals = append(signals, s)
	}
	if len(changedFiles) > 0 {
		addSignal("Changed files: " + strings.Join(changedFiles, ", "))
	}
	for _, f := range failures {
		addSignal(f)
	}
	if latestPlan != nil {
		var open []string
		for _, item := range latestPlan.Items {
			if item.Status == proto.PlanSnapshotItemStatusCompleted {
				continue
			}
			subj := sanitizeSignalLine(item.Subject, 80)
			if subj == "" {
				continue
			}
			open = append(open, subj)
			if len(open) >= suggestMaxPlanItems {
				break
			}
		}
		if len(open) > 0 {
			addSignal(fmt.Sprintf("Unfinished plan (%d/%d done): %s", latestPlan.Done, latestPlan.Total, strings.Join(open, "; ")))
		}
	}
	return signals
}

func toolUseEditedFiles(it proto.Item) []string {
	switch strings.ToLower(strings.TrimSpace(it.ToolName)) {
	case "edit", "write", "multiedit", "notebookedit", "apply_patch", "applypatch":
	default:
		return nil
	}
	if len(it.ToolInput) == 0 {
		return nil
	}
	var obj struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	}
	if json.Unmarshal(it.ToolInput, &obj) != nil {
		return nil
	}
	var out []string
	for _, p := range []string{obj.FilePath, obj.Path, obj.NotebookPath} {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

func toolResultFailed(res proto.Item) bool {
	if res.IsError {
		return true
	}
	if res.Outcome == nil {
		return false
	}
	switch res.Outcome.Status {
	case proto.OutcomeFailed, proto.OutcomeTimedOut, proto.OutcomeDenied, proto.OutcomeBlocked, proto.OutcomeInterrupted:
		return true
	}
	return res.Outcome.ExitCode != nil && *res.Outcome.ExitCode != 0
}

func failedToolSignal(res proto.Item, call proto.Item) string {
	failed := toolResultFailed(res)
	exitCode := -1
	status := ""
	if res.Outcome != nil {
		status = res.Outcome.Status
		if res.Outcome.ExitCode != nil && *res.Outcome.ExitCode != 0 {
			exitCode = *res.Outcome.ExitCode
		}
	}
	if !failed {
		return ""
	}
	tool := strings.TrimSpace(call.ToolName)
	if tool == "" {
		tool = strings.TrimSpace(res.ToolName)
	}
	if tool == "" {
		tool = "tool"
	}
	summary := ""
	if res.Outcome != nil && strings.TrimSpace(res.Outcome.Tail) != "" {
		summary = firstSignalErrorLine(res.Outcome.Tail)
	}
	if summary == "" {
		summary = firstSignalErrorLine(res.Text)
	}
	prefix := fmt.Sprintf("Failed %s", tool)
	if exitCode > 0 {
		prefix = fmt.Sprintf("Failed %s (exit %d)", tool, exitCode)
	} else if status != "" && status != proto.OutcomeFailed {
		prefix = fmt.Sprintf("Failed %s (%s)", tool, status)
	}
	if summary == "" {
		return prefix
	}
	return prefix + ": " + summary
}

func firstSignalErrorLine(raw string) string {
	lines := strings.Split(raw, "\n")
	// Prefer a concise line mentioning an error/failure; fall back to the last non-empty line.
	var fallback string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		fallback = l
		low := strings.ToLower(l)
		if strings.Contains(low, "error") || strings.Contains(low, "fail") || strings.Contains(low, "panic") || strings.Contains(low, "denied") {
			return sanitizeSignalLine(l, 120)
		}
	}
	return sanitizeSignalLine(fallback, 120)
}

func sanitizeSignalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) >= 2 {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return filepath.Base(p)
}

func sanitizeSignalLine(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return ""
	}
	// Redact every secret-looking token (known key prefixes of any length, or long high-entropy/letter runs)
	// so credentials never enter the suggestion model prompt.
	s = suggestToken.ReplaceAllString(s, "[REDACTED]")
	if n := utf8.RuneCountInString(s); n > maxRunes {
		r := []rune(s)
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

// cleanSuggestion is the model's answer as a suggestion: one line, unquoted; "" for NONE, nothing, or more than a
// short message.
func cleanSuggestion(out string) string {
	t := strings.TrimSpace(out)
	if strings.ContainsAny(t, "\r\n") { // more than one line is not one message
		return ""
	}
	// i18n-ignore: quote marks the model may wrap its answer in, matched and stripped, never shown
	for _, q := range [][2]string{{`"`, `"`}, {"“", "”"}, {"「", "」"}, {"'", "'"}, {"`", "`"}} {
		if len(t) >= len(q[0])+len(q[1]) && strings.HasPrefix(t, q[0]) && strings.HasSuffix(t, q[1]) {
			t = strings.TrimSpace(t[len(q[0]) : len(t)-len(q[1])])
		}
	}
	// i18n-ignore: the full stops the model may end its "NONE" with, matched and stripped, never shown
	if t == "" || strings.EqualFold(strings.Trim(t, ".。 "), "none") || utf8.RuneCountInString(t) > suggestMaxRunes {
		return ""
	}
	return t
}

// What makes a suggestion risky beyond the risky words: a command, a path, a link, a secret-looking string.
var (
	suggestCommand = lazyre.New("(?i)`|(?:^|\\s|\\p{Han})(?:\\$|sudo|rm|git|npm|npx|pnpm|yarn|cargo|curl|wget|ssh|scp|kubectl|docker|helm|terraform|systemctl|bash|python3?|pip|brew|chmod|chown|mkfs|pkill|psql)\\s+\\S")
	suggestPath    = lazyre.New(`(?:^|[\s(])(?:~/|\./|\.\./|/[A-Za-z0-9._-]+/)|[A-Za-z]:\\|\b[\w.-]+/[\w.-]+\.[A-Za-z0-9]{1,6}\b`)
	suggestLink    = lazyre.New(`(?i)\b[a-z][a-z0-9+.-]*://|\bwww\.|\b[\w-]+\.(?:com|net|org|io|dev|app|cn|co)\b`)
	suggestToken   = lazyre.New(`(?i)\b(?:sk-|ghp_|gho_|github_pat_|xox[bpa]-|akia)[A-Za-z0-9_-]{8,}|[A-Za-z0-9+/_=-]{24,}`)
)

// suggestionRisky: the suggestion names a command, a path, a link, a secret-looking string or a risky action (risky):
// the apps fill it in but do not send it with one tap.
func suggestionRisky(t string, risky func(string) bool) bool {
	if risky(t) || suggestCommand.MatchString(t) || suggestPath.MatchString(t) || suggestLink.MatchString(t) {
		return true
	}
	for _, tok := range suggestToken.FindAllString(t, -1) {
		// a key's prefix, or a long run that mixes letters and digits
		if len(tok) < 24 || (strings.ContainsAny(tok, "0123456789") && strings.ContainsAny(strings.ToLower(tok), "abcdefghijklmnopqrstuvwxyz")) {
			return true
		}
	}
	return false
}
