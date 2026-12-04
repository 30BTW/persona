package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Server-side decision-rights gate for notify_user and phone_notify when push grading is off (default):
// only owner decisions (card_layers.go 1-6, ask_user, needs_user, escalated cards), owner-subscribed
// alerts/reminders (category 7: owner-created scheduled/watch tasks and one-time owner_quote verified
// against the owner's actual words in the conversation), and uncapped P0 may ring the phone.
// Everything else is suppressed from ringing and recorded in assistant.notifications with its held reason.

const (
	notifyOwnerQuotesKey   = "assistant.notify_owner_quotes"
	maxNotifyOwnerQuotes   = 200
	notifyOwnerQuoteMaxAge = 14 * 24 * time.Hour
)

type consumedOwnerQuote struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

type notifyGateDecision struct {
	GateClass       assistantwire.PushGateClass
	CardSource      string
	CappedLevel     string
	HeldReason      string
	ConsumeQuoteKey string
}

// isDecisionGateHeldReason reports whether reason came from the default decision-rights gate (push grading off).
func isDecisionGateHeldReason(reason string) bool {
	switch reason {
	case assistantwire.PushHeldDecisionGate,
		assistantwire.PushHeldDecisionGateQuoteUnverified,
		assistantwire.PushHeldDecisionGateQuoteUsed:
		return true
	default:
		return false
	}
}

// isOwnerSubscribedTask reports whether scheduled task t is an owner-subscribed routine, watch, or follow-up
// reminder rather than a dashboard refresh, supervised to-do progress patrol, device workout report, or
// internal background/inbox task.
func isOwnerSubscribedTask(t Task) bool {
	if t.PageID != "" || t.TodoID != "" || t.WorkoutID != "" || t.Internal {
		return false
	}
	if t.CreatedBy == "device" {
		return false
	}
	return true
}

// isInternalScheduleCaller reports whether session is an internal non-owner conversation (Inbox AI twin or
// dedicated background supervisor) whose scheduled tasks must not be treated as owner-subscribed reminders.
func (s *Service) isInternalScheduleCaller(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	if inbox, known := s.inboxOrigin(ctx, machine, session); known && inbox {
		return true
	}
	cfg := s.settings(ctx)
	return cfg.BackgroundSupervisor != "" && session == cfg.BackgroundSupervisor && session != cfg.Main
}

// ownerSubscribedScheduledTask reports whether (machine, session) is currently executing an owner-subscribed
// scheduled or watch task: either the task's own conversation (RunSessionID / OriginTask) or an active
// scheduled round in a source conversation (liveRound or a recent un-ended same-chat ScheduleRun).
func (s *Service) ownerSubscribedScheduledTask(ctx context.Context, machine, session string, now time.Time) (Task, bool) {
	if session == "" {
		return Task{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Check live round first (does not require holding sc.mu across helpers).
	round, hasLiveRound := s.liveRound(machine, session, now)
	var originTaskID string
	if origins, ok := s.conversationOrigins(); ok {
		if o, found := origins[session]; found && o.origin == OriginTask && (machine == "" || o.machine == "" || o.machine == machine) {
			originTaskID = o.ref
		}
	}

	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return Task{}, false
	}
	defer sc.mu.Unlock()

	// 1. Dedicated task conversation (RunSessionID).
	for _, t := range sc.tasks {
		if t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine) {
			return t, isOwnerSubscribedTask(t)
		}
	}
	// 2. Active scheduled round currently running in this conversation (same-chat follow-up or watch).
	if hasLiveRound {
		if i := sc.indexLocked(round.task); i >= 0 {
			t := sc.tasks[i]
			return t, isOwnerSubscribedTask(t)
		}
	}
	// 3. FreshEachRun or rotated conversation whose recorded origin is OriginTask.
	if originTaskID != "" {
		if i := sc.indexLocked(originTaskID); i >= 0 {
			t := sc.tasks[i]
			return t, isOwnerSubscribedTask(t)
		}
	}
	// 4. Post-restart fallback for a same-chat follow-up whose liveRound was cleared before turn end.
	endedAt := sc.endedRounds[roundKey(machine, session)]
	var bestRun ScheduleRun
	var bestTask Task
	foundRun := false
	for _, run := range sc.runs {
		if !scheduleRunEligible(run) || run.At.IsZero() || !scheduleRunMatchesSession(run, machine, session) {
			continue
		}
		if !endedAt.IsZero() && !run.At.After(endedAt) {
			continue
		}
		delta := now.Sub(run.At)
		if delta < -reportLead || delta > runWatchTimeout {
			continue
		}
		idx := sc.indexLocked(run.RefID)
		if idx < 0 {
			continue
		}
		t := sc.tasks[idx]
		if t.SessionID != session || t.RunSessionID != "" {
			continue
		}
		if !foundRun || run.At.After(bestRun.At) {
			bestRun, bestTask, foundRun = run, t, true
		}
	}
	if foundRun {
		return bestTask, isOwnerSubscribedTask(bestTask)
	}
	return Task{}, false
}

// cappedNotifyLevel applies a track's push_cap (track_attention.go) to a notify_user or phone_notify level.
func (s *Service) cappedNotifyLevel(ctx context.Context, session, rawLevel string) string {
	if session == "" || !s.anyTrackCapped(ctx) {
		return rawLevel
	}
	return cappedLevel(assistantwire.NotifyPush, rawLevel, s.trackPushCap(ctx, session))
}

func ownerQuoteToken(machine, session string, it proto.Item, norm string, zeroOcc int) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%d\x00%s", machine, session, it.Seq, it.TS.UTC().UnixNano(), zeroOcc, norm)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (s *Service) loadOwnerQuotesLocked(ctx context.Context) {
	if s.notifs.quotesLoaded {
		return
	}
	if st := s.store(); st != nil {
		var saved []consumedOwnerQuote
		if found, err := st.Setting(ctx, notifyOwnerQuotesKey, &saved); err == nil && found {
			s.notifs.ownerQuotes = saved
		} else if err != nil {
			s.logf("assistant: load consumed owner quotes: %v", err)
			return
		}
	}
	s.notifs.quotesLoaded = true
}

func (s *Service) isOwnerQuoteConsumed(ctx context.Context, token string, now time.Time) bool {
	if token == "" {
		return false
	}
	cutoff := now.Add(-notifyOwnerQuoteMaxAge)
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	s.loadOwnerQuotesLocked(ctx)
	for _, q := range s.notifs.ownerQuotes {
		if q.Key == token && (q.At.IsZero() || q.At.After(cutoff)) {
			return true
		}
	}
	return false
}

func (s *Service) consumeOwnerNotifyQuote(ctx context.Context, token string, now time.Time) {
	if token == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-notifyOwnerQuoteMaxAge)
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	s.loadOwnerQuotesLocked(ctx)
	s.notifs.ownerQuotes = slices.DeleteFunc(s.notifs.ownerQuotes, func(q consumedOwnerQuote) bool {
		return q.Key == token || (!q.At.IsZero() && q.At.Before(cutoff))
	})
	s.notifs.ownerQuotes = append(s.notifs.ownerQuotes, consumedOwnerQuote{Key: token, At: now.UTC()})
	if len(s.notifs.ownerQuotes) > maxNotifyOwnerQuotes {
		s.notifs.ownerQuotes = slices.Clone(s.notifs.ownerQuotes[len(s.notifs.ownerQuotes)-maxNotifyOwnerQuotes:])
	}
	if st := s.store(); st != nil && s.notifs.quotesLoaded {
		if err := st.PutSetting(ctx, notifyOwnerQuotesKey, s.notifs.ownerQuotes); err != nil {
			s.logf("assistant: save consumed owner quotes: %v", err)
		}
	}
}

// verifyOwnerNotifyQuote checks quote verbatim against the owner's own recent messages in (machine, session)
// (excluding forwarded messages, scheduled prompts, and relays via ItemSource == nil && From == "") and ensures
// each owner request authorizes at most one notification.
func (s *Service) verifyOwnerNotifyQuote(ctx context.Context, machine, session, quote string, now time.Time) (token, heldReason string) {
	quote = strings.Join(strings.Fields(quote), " ")
	if utf8.RuneCountInString(quote) < urgentQuoteMin {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	if machine == "" || session == "" {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": urgentQuoteTurns}, &res); err != nil {
		s.logf("assistant: verify notify owner_quote (%s/%s): %v", machine, short(session), err)
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// Precompute zero-seq/zero-ts occurrence index for test fixtures that omit both fields.
	zeroOcc := make([]int, len(res.Items))
	seenNorm := map[string]int{}
	for i, it := range res.Items {
		if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || prompts.ItemSource(it) != nil {
			continue
		}
		if it.Seq == 0 && it.TS.IsZero() {
			norm := strings.Join(strings.Fields(it.Text), " ")
			seenNorm[norm]++
			zeroOcc[i] = seenNorm[norm]
		}
	}
	matchedUsed := false
	for i := len(res.Items) - 1; i >= 0; i-- {
		it := res.Items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || prompts.ItemSource(it) != nil {
			continue
		}
		if !it.TS.IsZero() && now.Sub(it.TS) > urgentQuoteWindow {
			continue
		}
		norm := strings.Join(strings.Fields(it.Text), " ")
		if !strings.Contains(norm, quote) {
			continue
		}
		tok := ownerQuoteToken(machine, session, it, norm, zeroOcc[i])
		if s.isOwnerQuoteConsumed(ctx, tok, now) {
			matchedUsed = true
			continue
		}
		return tok, ""
	}
	if matchedUsed {
		return "", assistantwire.PushHeldDecisionGateQuoteUsed
	}
	return "", assistantwire.PushHeldDecisionGateQuoteUnverified
}

// classifyNotifyAlert computes the server-authoritative decision-rights gate class for notify_user and phone_notify.
// It applies track push_cap first and never trusts model self-report for owner-subscribed or decision claims.
func (s *Service) classifyNotifyAlert(ctx context.Context, machine, session, rawLevel, ownerQuote, defaultSource string, now time.Time) notifyGateDecision {
	capped := s.cappedNotifyLevel(ctx, session, rawLevel)
	// A track explicitly capped at P2 (silent background) never rings under the default gate either.
	if capped == assistantwire.LevelP2 {
		return notifyGateDecision{
			GateClass:   assistantwire.PushGateSilent,
			CardSource:  defaultSource,
			CappedLevel: capped,
			HeldReason:  assistantwire.PushHeldDecisionGate,
		}
	}
	// 1. Server-verified owner-subscribed scheduled or watch task (category 7).
	if _, ok := s.ownerSubscribedScheduledTask(ctx, machine, session, now); ok || s.ownerSubscribedExternalWatch(ctx, machine, session, now) {
		return notifyGateDecision{
			GateClass:   assistantwire.PushGateSubscribed,
			CardSource:  cardNotifyScheduled,
			CappedLevel: capped,
		}
	}
	// 2. Server-verified one-time owner request in the conversation ("tell me when X is ready", category 7).
	quoteRejectReason := ""
	if strings.TrimSpace(ownerQuote) != "" {
		token, reject := s.verifyOwnerNotifyQuote(ctx, machine, session, ownerQuote, now)
		if reject == "" && token != "" {
			return notifyGateDecision{
				GateClass:       assistantwire.PushGateSubscribed,
				CardSource:      cardNotifyOwnerAsked,
				CappedLevel:     capped,
				ConsumeQuoteKey: token,
			}
		}
		quoteRejectReason = reject
	}
	// 3. Explicit P0 urgency after track push_cap.
	if capped == assistantwire.LevelP0 {
		return notifyGateDecision{
			GateClass:   assistantwire.PushGateUrgent,
			CardSource:  defaultSource,
			CappedLevel: capped,
		}
	}
	reason := assistantwire.PushHeldDecisionGate
	if quoteRejectReason != "" {
		reason = quoteRejectReason
	}
	return notifyGateDecision{
		GateClass:   assistantwire.PushGateSilent,
		CardSource:  defaultSource,
		CappedLevel: capped,
		HeldReason:  reason,
	}
}

// evaluatePhoneNotifyGate applies the same push_cap, decision-rights gate, and
// push-grading / attention-mode rules to phone_notify before calling AppPhone.
func (s *Service) evaluatePhoneNotifyGate(ctx context.Context, machine, session, space, rawLevel, ownerQuote string, now time.Time) (allow bool, heldReason string, decision notifyGateDecision) {
	decision = s.classifyNotifyAlert(ctx, machine, session, rawLevel, ownerQuote, "phone_notify", now)
	if !s.quietModeOn(ctx) {
		if decision.GateClass == assistantwire.PushGateSilent {
			return false, decision.HeldReason, decision
		}
		return true, "", decision
	}
	// Push grading or owner attention mode is on: mirror notify_user grading/attention behavior
	// without ever being looser than the off-state decision-rights gate.
	effective := decision.CappedLevel
	if effective == "" {
		if decision.GateClass == assistantwire.PushGateSubscribed {
			effective = assistantwire.LevelP0
		} else {
			effective = assistantwire.LevelP1
		}
	}
	decision.CappedLevel = effective
	if attn := s.attentionNow(ctx); attn.Active() {
		v := assistantwire.DecideAttention(attn, assistantwire.AttentionPush{
			Level:     effective,
			Track:     space,
			MachineID: machine,
			SessionID: session,
		})
		if v.Hold {
			return false, v.Reason, decision
		}
	}
	if s.hello(ctx).QuietPush {
		switch effective {
		case assistantwire.LevelP0:
			return true, "", decision
		case assistantwire.LevelP2:
			return false, "ln_p2_silent", decision
		default:
			if decision.HeldReason == assistantwire.PushHeldDecisionGateQuoteUnverified ||
				decision.HeldReason == assistantwire.PushHeldDecisionGateQuoteUsed {
				return false, decision.HeldReason, decision
			}
			return false, "ln_p1_held", decision
		}
	}
	if decision.GateClass == assistantwire.PushGateSilent {
		return false, decision.HeldReason, decision
	}
	return true, "", decision
}

func decisionGateAnswerText(l i18n.Lang, reason string) string {
	switch reason {
	case assistantwire.PushHeldDecisionGateQuoteUnverified:
		return i18n.T(l, "assistant-notify.decision_gate_quote_unverified")
	case assistantwire.PushHeldDecisionGateQuoteUsed:
		return i18n.T(l, "assistant-notify.decision_gate_quote_used")
	default:
		return i18n.T(l, "assistant-notify.decision_gate_notice")
	}
}

func phoneNotifyHeldText(l i18n.Lang, reason string) string {
	switch reason {
	case assistantwire.PushHeldDecisionGate:
		return i18n.T(l, "assistant-notify.phone_notify_decision_gate")
	case assistantwire.PushHeldDecisionGateQuoteUnverified:
		return i18n.T(l, "assistant-notify.phone_notify_quote_unverified")
	case assistantwire.PushHeldDecisionGateQuoteUsed:
		return i18n.T(l, "assistant-notify.phone_notify_quote_used")
	default:
		return i18n.T(l, "assistant-notify.phone_notify_ln_held")
	}
}

type phoneNotifyPropSchema struct {
	Type        string   `json:"type"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// augmentPhoneNotifyTools adds the server-evaluated gate arguments (push_level, owner_quote) to the phone-advertised
// phone_notify schema so strict MCP tool callers can supply them; fleet_tools strips both before calling AppPhone.
func augmentPhoneNotifyTools(tools []proto.Tool) []proto.Tool {
	if len(tools) == 0 {
		return tools
	}
	var out []proto.Tool
	for i, tl := range tools {
		if tl.Name != "phone_notify" || len(tl.InputSchema) == 0 {
			continue
		}
		var schema map[string]any
		if err := json.Unmarshal(tl.InputSchema, &schema); err != nil {
			continue
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			continue
		}
		changed := false
		if _, exists := props["push_level"]; !exists {
			props["push_level"] = phoneNotifyPropSchema{
				Type:        "string",
				Enum:        []string{assistantwire.LevelP0, assistantwire.LevelP1},
				Description: "Omit for default (rings if subscribed/quoted; else held). P1: hold under grading. P0: urgent (subject to track push_cap).",
			}
			changed = true
		}
		if _, exists := props["owner_quote"]; !exists {
			props["owner_quote"] = phoneNotifyPropSchema{
				Type:        "string",
				Description: "Verbatim snippet from the user's recent message in this chat asking to be notified once when something finishes.",
			}
			changed = true
		}
		if !changed {
			continue
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			continue
		}
		if out == nil {
			out = slices.Clone(tools)
		}
		out[i].InputSchema = raw
	}
	if out == nil {
		return tools
	}
	return out
}
