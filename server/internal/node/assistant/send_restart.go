package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrOriginBusy: the conversation's origin changed while a process with the old one's tools works.
var ErrOriginBusy = errors.New("conversation origin changed while the previous assistant process is busy")

// Sender is who has a message sent, as far as it decides what becomes of the process that is not what it asks for.
type Sender struct {
	recovery, restarts, round, supervision bool
}

// SentBy: recovery, a failed turn's own chain, which restarts the process when restarts; round, the background
// supervisor's; supervision, a message of the manager's follow-up role. None of them: the owner, or a relay.
func SentBy(recovery, restarts, round, supervision bool) Sender {
	return Sender{recovery: recovery, restarts: restarts, round: round, supervision: supervision}
}

// Replaces says what a message does with the process it is bound to, which is not what it asks for: true for a new one in
// its place, false to go into it as it is (GoesInto says on what terms). An error refuses the message: the process works,
// and neither may happen.
func (t Target) Replaces(ctx context.Context, by Sender, e modelswitch.Execution, ask agentexec.ReplacementAsk, need agentexec.ReplacementNeed) (bool, error) {
	p := t.bound.ref.p
	// Recovery owns the hold on its failed turn. A role change still waits for pending asks on that process.
	if !need.Active || !p.Alive() || by.restarts && !(need.RoleChanged && need.PendingAsks) {
		return true, nil
	}
	if ask.WritePolicyStale {
		return false, errors.New(i18n.T(i18n.From(ctx), "node-write-boundary.profile_busy"))
	}
	if need.VisitorChanged {
		return false, nodekit.ErrVisitorBusy
	}
	if need.OriginChanged {
		// Unlike a model switch, an origin change cannot queue onto the old process: its built-in tools are the
		// security boundary. Keep the old work intact and let the manager retry once the process is idle.
		return false, ErrOriginBusy
	}
	if proto.IsExternalLauncher(p.start.Launcher) || proto.IsExternalLauncher(ask.Launcher) {
		return false, ExternalRefusal(ctx, "adapter_busy")
	}
	// An ordinary message, not one of the follow-up role's own deliveries, a supervision round or a recovery.
	ordinary := p.start.Agent == "claude" && !by.supervision && !by.recovery && !by.round && !e.Strict
	if (need.RoleChanged || need.SupervisionSwitch) && (!ordinary || need.SupervisionSwitch && (need.Foreground || need.Compacting)) {
		// Do not kill active work, or deliver a new role's message on the old system
		// policy. Manager-generated messages remain queued for an idle retry.
		return false, BusyRefusal(ctx, p, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
	}
	return false, nil
}

// GoesInto has a message go into the working process it is bound to on what that runs, though it asks for something else:
// a new process would kill the work, and refusing left the user unable to send while the conversation kept starting tasks
// (#1554). restyled: only the tone card differs. until says what the process still runs on, "" for nothing: it is let go
// once it settled then, so that the next message starts on the current one.
func (t Target) GoesInto(by Sender, e modelswitch.Execution, ask agentexec.ReplacementAsk, need agentexec.ReplacementNeed, restyled bool) (until string, err error) {
	if e.Strict && ask.ExecutionChanged && !restyled {
		return "", errors.New("task execution context differs from this conversation; start a new conversation")
	}
	switch {
	case by.recovery:
	case ask.OtherTools && !by.round:
		until = "a supervision round's tools" // still at work after its turn was waited for; a round kept as busy is the round's own
	case need.RoleChanged || need.SupervisionSwitch:
		until = "its earlier task follow-up role or model"
	case need.SameRoleRevision:
		until = "its earlier supervision policy text" // for example after a hub upgrade
	case ask.CategoriesStale:
		until = "its earlier start environment" // its commands already read the new categories
	case restyled:
		until = "its earlier tone card"
	}
	if until != "" {
		t.bound.ref.p.retireOnceSettled()
	}
	return until, nil
}

// BusyRefusal refuses what would cut p's work off: with bgKey when only background tasks hold p, else with msgKey.
func BusyRefusal(ctx context.Context, p *Process, msgKey, bgKey string) error {
	lang := i18n.From(ctx)
	busy, compacting, details := p.HoldsUp()
	if len(details) > 0 && !busy && !compacting {
		return BackgroundBusyRefusal(lang, bgKey, details)
	}
	reason := assistantwire.BusyReasonTurn
	if compacting && !busy {
		reason = assistantwire.BusyReasonCompacting
	}
	return queueRefusal(assistantwire.CodeConversationBusy, i18n.T(lang, msgKey), map[string]any{"reason": reason})
}

// BackgroundBusyRefusal names the background tasks that hold a conversation up.
func BackgroundBusyRefusal(lang i18n.Lang, key string, details []proto.BackgroundTask) error {
	msg, blocking := subagentlife.Blocking(lang, key, details)
	return queueRefusal(assistantwire.CodeConversationBusy, msg, map[string]any{"reason": assistantwire.BusyReasonBackgroundTasks,
		"background_tasks": blocking, "background_tasks_count": len(details)})
}
