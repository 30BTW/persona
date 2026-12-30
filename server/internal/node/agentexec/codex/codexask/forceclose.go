package codexask

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// ForceCloseInteractionIDs returns the non-empty interaction IDs carried by a session.close(force=true) request.
func ForceCloseInteractionIDs(single string, many []string) []string {
	out := make([]string, 0, len(many)+1)
	if id := strings.TrimSpace(single); id != "" {
		out = append(out, id)
	}
	for _, id := range many {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// HasCodexQuestionID reports whether any captured force-close interaction ID names a Codex question card (cxq_).
func HasCodexQuestionID(single string, many []string) bool {
	for _, id := range ForceCloseInteractionIDs(single, many) {
		if strings.HasPrefix(id, "cxq_") {
			return true
		}
	}
	return false
}

// IsCodexTerminalPane reports whether agent and pane identify a non-botmux terminal Codex pane.
func IsCodexTerminalPane(agent, pane string, isBotmux bool) bool {
	return agent == "codex" && pane != "" && !isBotmux
}

// HasCodexQuestionParams decodes interaction_id / interaction_ids from raw session.close JSON params and reports
// whether any captured ID names a Codex question card (cxq_).
func HasCodexQuestionParams(params json.RawMessage) bool {
	var p struct {
		InteractionID  string   `json:"interaction_id"`
		InteractionIDs []string `json:"interaction_ids"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return false
	}
	return HasCodexQuestionID(p.InteractionID, p.InteractionIDs)
}

// ForceCloseCodexInput holds the live terminal and rollout signals the node gathers when evaluating
// session.close(force=true) for a resting Codex pane that is not already StatusBlocked.
// The zero value refuses force-close (fail-closed); build one with NewForceCloseCodexInput.
type ForceCloseCodexInput struct {
	agent               string
	status              string // effective status after codexTurnOver
	onAgentsList        bool
	driving             bool
	rolloutTurnWorking  bool
	appServerWorking    bool
	screenReadable      bool
	screen              screen.CodexScreen
	hasCodexQuestionRef bool // captured cxq_ interaction ID from hub or open async cxq_ ask in rollout
}

// NewForceCloseCodexInput constructs a ForceCloseCodexInput from live terminal, rollout, and screen state.
func NewForceCloseCodexInput(
	agent, status string,
	onAgentsList, driving, rolloutTurnWorking, appServerWorking, screenReadable bool,
	s screen.CodexScreen,
	hasCodexQuestionRef bool,
) ForceCloseCodexInput {
	return ForceCloseCodexInput{
		agent:               agent,
		status:              status,
		onAgentsList:        onAgentsList,
		driving:             driving,
		rolloutTurnWorking:  rolloutTurnWorking,
		appServerWorking:    appServerWorking,
		screenReadable:      screenReadable,
		screen:              s,
		hasCodexQuestionRef: hasCodexQuestionRef,
	}
}

// ForceCloseRestingCodex reports whether a resting terminal Codex pane is provably stuck on an unsent composer draft
// alongside a Codex question wait, or on an open Codex TUI dialog/async question pane, so session.close(force=true)
// may cancel and close the pane without pressing Enter or approving anything.
//
// Fail-closed invariants:
//   - Only non-working Codex panes (StatusIdle / StatusDone) neither on the agents list nor driven by Persona.
//   - Any sign of active work (working status, rollout turn working, app-server working, screen working/compacting,
//     or queued input on screen) refuses.
//   - An unobstructed empty composer (View == CodexComposer && Draft == "") refuses even with hasCodexQuestionRef,
//     preserving real questions that can still be answered or skipped normally.
//   - A composer draft without hasCodexQuestionRef refuses, preserving ordinary drafts typed at the computer.
func ForceCloseRestingCodex(in ForceCloseCodexInput) bool {
	if in.agent != "codex" || in.onAgentsList || in.driving || in.rolloutTurnWorking || in.appServerWorking || !in.screenReadable {
		return false
	}
	if in.status != proto.StatusIdle && in.status != proto.StatusDone {
		return false
	}
	if in.screen.Working || in.screen.Compacting || len(in.screen.Queued) > 0 {
		return false
	}
	switch in.screen.View {
	case screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog, screen.CodexAsyncPane:
		return true
	case screen.CodexComposer:
		return strings.TrimSpace(in.screen.Draft) != "" && in.hasCodexQuestionRef
	default:
		return false
	}
}

// CanDeliverNative reports whether a terminal Codex screen can safely deliver
// an in-turn async question via the native picker without disturbing an unsent
// composer draft.
func CanDeliverNative(allowNative, inTurn bool, openCount int, s screen.CodexScreen) bool {
	if !allowNative || s.Compacting || !inTurn || openCount != 1 {
		return false
	}
	return s.View == screen.CodexAsyncPane || (s.View == screen.CodexComposer && s.AsyncReady && s.Draft == "")
}

// BusyDeliveryWait returns the retryable AnswerWaiting refusal when a terminal
// Codex session cannot take a queued question reply right now, or nil when the
// session is clear to proceed to composer delivery.
func BusyDeliveryWait(allowNative, working, busy bool, openCount int, s screen.CodexScreen) error {
	if working || busy || s.Working || s.Compacting {
		reason := DeliveryWaitReason(allowNative, s.Compacting, openCount, s.Draft)
		msg := "Safe in-turn delivery is unavailable."
		if reason == "draft" {
			msg = DraftMessage(s.Draft)
		} else if !working {
			msg = "The native question is not available while the Agent is busy."
		}
		return AnswerWaiting(msg, reason)
	}
	if s.View == screen.CodexApproval || s.View == screen.CodexQuestion {
		return AnswerWaiting("The native question is not available while the Agent is busy.", "native_unavailable")
	}
	return nil
}

// DeliveryWaitReason classifies why an in-turn Codex question answer must wait before typing.
func DeliveryWaitReason(allowNative, compacting bool, openCount int, draft string) string {
	switch {
	case !allowNative:
		return "older_peer"
	case compacting:
		return "compacting"
	case openCount != 1:
		return "multiple_questions"
	case draft != "":
		return "draft"
	default:
		return "native_unavailable"
	}
}

// RestingPane reports whether a Codex pane can show a hook review or model suggestion its host does not report: one
// herdr runs, with no turn going.
func RestingPane(pane host.PaneRef, status string) bool {
	return pane.ID != "" && (pane.Kind == host.Herdr || pane.Kind == host.HerdrCore) &&
		(status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown)
}

// RestingDialogHead returns the recognized resting Codex dialog title (hooks review or rate-limit picker), or "".
func RestingDialogHead(text string) string {
	if screen.CodexHooksReview(text) {
		return "Hooks need review"
	}
	if d := screen.CodexRateLimitPicker(text); d != nil {
		return d.Question
	}
	return ""
}

// MatchNativePicker validates an open Codex async question pane against expected question text and options, returning
// the target option and whether custom text entry ("Other") is required, or an AnswerWaiting error when unsafe.
func MatchNativePicker(s screen.CodexScreen, question, displayed string, options []proto.QuestionOption, answer string) (target *screen.CodexOption, custom bool, err error) {
	if s.View == screen.CodexComposer && s.Draft != "" {
		return nil, false, AnswerWaiting(DraftMessage(s.Draft), "draft")
	}
	o := s.Question
	matches := o != nil && (SameText(o.Question, question) || SameText(o.Question, displayed))
	if s.View != screen.CodexAsyncPane || !matches || len(o.Options) != len(options)+1 {
		return nil, false, AnswerWaiting("The native question could not be identified safely.", "native_unavailable")
	}
	for i, opt := range options {
		if !SameText(o.Options[i].Label, opt.Label) {
			return nil, false, AnswerWaiting("The native options changed.", "native_changed")
		}
	}
	if o.Options[len(o.Options)-1].Label != "Other" {
		return nil, false, AnswerWaiting("The native answer editor already has a draft.", "draft")
	}
	target = MatchOption(o.Options[:len(options)], answer)
	custom = target == nil
	if custom {
		target = &o.Options[len(o.Options)-1]
	}
	if o.Selected() == nil {
		return nil, false, AnswerWaiting("The native answer editor is not supported.", "native_layout")
	}
	return target, custom, nil
}
