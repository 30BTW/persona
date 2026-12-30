package modelpool

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// This file holds the state-machine decision cores extracted from the node's modes.go in the W9-B3b modes part-2
// slice: partial-failure classification, the shift+tab step decision, the /effort confirm-key decision, the stopped
// Claude settings patch/diff, the runtime session.modes reply reconciliation, and the transcript/app/memory mode
// merge. The node keeps all locks, persistence, pane/process effects, i18n and coded-error projection.

// applyPartialMode marks a partial modes failure's data with delivered="unknown", partial=true and retryable=false,
// fills the detail when absent, and returns the i18n key for the summary plus whether the original message must be
// appended (a non-RPC error with a message). The node owns the rpc.Error extraction, i18n lookup and JSON encoding;
// the delivery sentinel and the "not_delivered" code are passed in from the node so the constants stay single-sourced.
func applyPartialMode(data map[string]json.RawMessage, code, origMsg, deliveredUnknown, notDelivered string) (key string, appendOriginal bool) {
	data["delivered"] = rawJSON(deliveredUnknown)
	data["partial"] = rawJSON(true)
	data["retryable"] = rawJSON(false)
	key = "rpc-errors.modes_partial_failed"
	switch code {
	case notDelivered:
		var reason string
		_ = json.Unmarshal(data["reason"], &reason)
		if reason == "terminal_finished" {
			key = "rpc-errors.modes_partial_terminal_finished"
		} else {
			key = "rpc-errors.modes_partial_not_delivered"
		}
	case screen.DialogOpen:
		key = "rpc-errors.modes_partial_dialog_open"
	case proto.CodeModesBypassUnavailable:
		key = "rpc-errors.modes_bypass_unavailable"
	}
	if _, hasDetail := data["detail"]; !hasDetail && origMsg != "" {
		data["detail"] = rawJSON(origMsg)
	}
	return key, code == "" && origMsg != ""
}

// tuiModeCycle is the order shift+tab walks through (Claude Code 2.1.x); bypassPermissions is only in the cycle of
// sessions started with it.
var tuiModeCycle = []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}

// TUI mode-step decisions. The node maps each to its effect (a key press or a coded refusal) and owns the Chinese
// refusal copy and the rpc error.
const (
	tuiModeStepDone       = "done"        // footer already shows the target mode
	tuiModeStepPress      = "press"       // a recognized different mode: press shift+tab
	tuiModeStepDialog     = "dialog"      // no composer and a dialog is on screen
	tuiModeStepNoComposer = "no_composer" // no composer and no dialog
)

// decideTuiModeStep classifies one read of the TUI during DriveTuiMode. dialogHead carries the dialog title for the
// refusal's data when the step is tuiModeStepDialog.
func decideTuiModeStep(screenText, target string) (step string, dialogHead string) {
	if screen.Choosing(screenText) || screen.ParseDialog(screenText) != nil {
		return tuiModeStepDialog, screen.DialogHead(screenText)
	}
	cur := TuiMode(screenText)
	if cur == target {
		return tuiModeStepDone, ""
	}
	if cur == "" {
		return tuiModeStepNoComposer, ""
	}
	return tuiModeStepPress, ""
}

// effortConfirmKey decides the /effort picker's confirmation key after the level keys are sent. When the 2.1.330
// binding is refreshed (refresh=true) the node has just re-read the screen in refreshedScreen; an empty key means the
// picker is no longer open and the caller returns the not-open sentinel. Otherwise a 2.1.2xx slider confirms with
// Enter and every other picker (the list and the session-slider) with "s".
func effortConfirmKey(picker string, refresh bool, refreshedScreen string) (key string, notOpen bool) {
	if refresh {
		if k := effortSliderConfirmKey(refreshedScreen); k != "" {
			return k, false
		}
		return "", true
	}
	if picker == "slider" {
		return "enter", false
	}
	return "s", false
}

// guestModeEscalation reports whether a guest runtime reply named a permission mode beyond default, which the node
// treats as an escalation and revokes the guest.
func guestModeEscalation(replyMode string) bool {
	return replyMode != "" && replyMode != proto.ModeDefault
}

// ReadonlyModeAllowed permits a continuation to echo its enforced mode. A
// session.modes request cannot set a mode, even to the current value.
func ReadonlyModeAllowed(requested, enforced string, modesCall bool) bool {
	return requested == "" || !modesCall && requested == enforced && (enforced == proto.ModeDefault || enforced == proto.ModePlan)
}

// ReadonlyModesReplyAllowed accepts an omitted or unchanged mode on a model
// or effort update. An explicit permission change is never such an update.
func ReadonlyModesReplyAllowed(requested, reply, enforced string) bool {
	return requested == "" && ReadonlyModeAllowed(reply, enforced, false)
}

// reconcileRuntimeMode applies the two post-call rules to a runtime session.modes reply: an inbox reply may not land
// on auto/plan/bypass (the sanitized reply is ignored), and an auto request that comes back bypass on a normal
// (non-inbox, non-guest) runtime is recorded as a degradation. It returns the effective mode to record (the current
// mode when the reply is absent, equal, unknown or sanitized away) and whether the auto->bypass degradation happened.
func reconcileRuntimeMode(reply, requested, current string, isInbox, isGuest bool) (effective string, autoDegraded bool) {
	if reply == "" || reply == current || !slices.Contains(proto.PermissionModes, reply) {
		return current, false
	}
	adopted := reply
	if isInbox && (adopted == "auto" || adopted == proto.ModePlan || (requested != proto.ModeBypass && adopted == proto.ModeBypass)) {
		adopted = ""
	}
	if adopted == "" {
		return current, false
	}
	degraded := !isInbox && !isGuest && requested == "auto" && adopted == proto.ModeBypass
	return adopted, degraded
}

// ModeMerge is the ordered mode/effort selection for currentModesWithEffort. All timestamps are the values the node
// read from its transcript meta, persisted session state and in-memory mode ledger.
type ModeMerge struct {
	transcriptMode     string
	transcriptEffort   string
	transcriptSandbox  string
	transcriptModeAt   time.Time
	transcriptEffortAt time.Time
	assistantSession   bool

	appMode                string
	appEffort              string
	resumeRecord           bool // the persisted AppMode is a terminal/external resume pick
	appModeAfterTranscript bool

	memoryMode     string
	memoryEffort   string
	memoryModeAt   time.Time
	memoryEffortAt time.Time

	confirmed  string
	observedAt time.Time

	dispatchReadonly bool
}

// NewModeMerge builds the merge inputs. appModeAfterTranscript is the node's precomputed
// "AppModeAt>0 && AppModeAt.After(transcriptModeAt)" clause (the zero stamp must not count as newer).
func NewModeMerge(
	transcriptMode, transcriptEffort, transcriptSandbox string,
	transcriptModeAt, transcriptEffortAt time.Time,
	assistantSession bool,
	appMode, appEffort string,
	resumeRecord, appModeAfterTranscript bool,
	memoryMode, memoryEffort string,
	memoryModeAt, memoryEffortAt time.Time,
	confirmed string, observedAt time.Time,
	dispatchReadonly bool,
) ModeMerge {
	return ModeMerge{
		transcriptMode:         transcriptMode,
		transcriptEffort:       transcriptEffort,
		transcriptSandbox:      transcriptSandbox,
		transcriptModeAt:       transcriptModeAt,
		transcriptEffortAt:     transcriptEffortAt,
		assistantSession:       assistantSession,
		appMode:                appMode,
		appEffort:              appEffort,
		resumeRecord:           resumeRecord,
		appModeAfterTranscript: appModeAfterTranscript,
		memoryMode:             memoryMode,
		memoryEffort:           memoryEffort,
		memoryModeAt:           memoryModeAt,
		memoryEffortAt:         memoryEffortAt,
		confirmed:              confirmed,
		observedAt:             observedAt,
		dispatchReadonly:       dispatchReadonly,
	}
}

// IsClaudeResumeRecord reports whether a session's persisted AppMode is an explicit terminal or external Claude
// resume record (so an older AppMode must not override a newer transcript unless AppModeAt is newer).
func IsClaudeResumeRecord(appModeExplicit bool, pane, launcher, agentType string, externalResume bool) bool {
	return appModeExplicit && ((pane != "" && launcher != "" && agentType == "claude") || (externalResume && launcher == ""))
}

// MergeModes resolves the authoritative mode and effort from transcript, persisted app state, the in-memory ledger and
// a confirmed terminal observation, in the same precedence order as the node's currentModesWithEffort.
func MergeModes(in ModeMerge) (mode, effort string) {
	mode, effort = in.transcriptMode, in.transcriptEffort
	effortAt := in.transcriptEffortAt
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) && (in.transcriptSandbox != "" || in.assistantSession) {
		mode = ModeFromCodex(mode, in.transcriptSandbox)
	}
	if in.appMode != "" && (mode == "" || !in.resumeRecord || in.assistantSession || in.appModeAfterTranscript) {
		mode = in.appMode
	}
	if in.appEffort != "" {
		effort = in.appEffort
	}
	if in.memoryMode != "" && in.memoryModeAt.After(in.transcriptModeAt) {
		mode = in.memoryMode
	}
	if in.memoryEffort != "" && in.memoryEffortAt.After(effortAt) {
		effort = in.memoryEffort
		effortAt = in.memoryEffortAt
	}
	if in.observedAt.After(effortAt) {
		effort = in.confirmed
	}
	if in.dispatchReadonly {
		mode = proto.ModePlan
	}
	return mode, effort
}
