package agentdelivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// refusedBeforeRun are the refusals of a start, or of a resume, after which nothing of it runs and nothing brings it
// up later: their contract (proto/session.go) says so, and the computer leaves no tab open for them.
//
// Left out on purpose, so that nobody starts a second Agent beside one that may come up: agent_start_stalled,
// agy_start_timeout and codex_not_logged_in (the program was started, and a resume leaves its tab open), launcher_failed
// (it ran and exited), shell_waiting (start.continue runs it once the shell's question is answered),
// workspace_start_in_flight and workspace_session_active (something runs in that folder, maybe an earlier try),
// start_outcome_unknown, and every error without a code. "delivered none" alone does not say it either: a computer
// writes that into each of its refusals.
var refusedBeforeRun = map[string]bool{
	"resume_not_allowed":              true, // the computer's own check, made before it opens anything
	proto.CodeResumeUnknown:           true,
	proto.CodeLauncherMissing:         true,
	proto.CodeLauncherIncompatible:    true,
	proto.CodeClaudeMissing:           true,
	proto.CodeClaudeNotLoggedIn:       true,
	proto.CodeCodexInvalidConfigModel: true,
	proto.CodeTerminalNotReady:        true,
	proto.CodeStartLineRejected:       true,
	proto.CodeDirectoryMissing:        true,
	proto.CodeDirectoryUnavailable:    true,
	proto.CodeDirectoryUntypable:      true,
	proto.CodeAgyNotLoggedIn:          true,
	proto.CodeAgyCompanionOffline:     true,
	proto.CodeAgyPoolFull:             true,
	proto.CodeAgyUpgrading:            true,
	proto.CodeAgyColdStartTimeout:     true,
	proto.CodeAgyIncompatible:         true,
	proto.CodeAgyMCPUnavailable:       true,
	proto.CodeAgyChannelRequired:      true,
	proto.CodeAgyChannelMismatch:      true,
}

// startRefused reports that err refused a start before anything ran, and that no tab is left where it may still run.
func startRefused(err error) bool {
	refusal, ok := errors.AsType[*rpc.Error](err)
	if !ok || !refusedBeforeRun[refusal.Code] || callerror.Delivered(err) != "none" ||
		proto.ResumeRetrySafe(refusal.Code, refusal.Data) { // an earlier resume may still be starting
		return false
	}
	var kept struct {
		Pane  string `json:"pane"`
		Until string `json:"kept_until"`
	}
	return json.Unmarshal(refusal.Data, &kept) == nil && kept.Pane == "" && kept.Until == ""
}

// NothingResumed reports that err, what the resume of a stopped Agent ended with, leaves it stopped: its computer
// refused before anything ran, or the hub never asked the computer. It says nothing of an Agent that was not stopped:
// a computer also refuses to resume one that runs where Persona cannot write to it.
func NothingResumed(err error) bool { return startRefused(err) || ResumeFailedBeforeStart(err) }

// neverRan reports that err, what a start ended with, says that its Agent did not come up and will not: it was refused
// before anything ran, or it never went out.
func neverRan(err error) bool {
	return startRefused(err) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) ||
		callerror.Delivered(err) == "" && callerror.A2ANoDelivery(err)
}

// phaseLeft is the phase of an answer that left another way than by its recorded send. It can only be confirmed: no
// evidence about that send permits another one (phase).
const phaseLeft proto.SessionDeliveryState = "accepted"

type successorKey struct{}

// ForSuccessor marks ctx as the start of the Agent that takes the task over, with the owner's answer.
func ForSuccessor(ctx context.Context) context.Context {
	return context.WithValue(ctx, successorKey{}, true)
}

// PassToSuccessor records, before the start goes out, that the answer leaves with a new Agent as its first message. A
// manager that stops meanwhile then neither resumes the old Agent with it nor starts another new one. Every start comes
// by here; one that is not marked (ForSuccessor) takes no answer with it, and leaves the receipt in ctx alone.
func PassToSuccessor(ctx context.Context) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || ctx.Value(successorKey{}) == nil {
		return nil
	}
	next := *p.receipt
	next.HandbackReason, next.LastError = "", ""
	next.ProbePhase, next.NeedsReconcile, next.WithSuccessor = phaseLeft, true, true
	next.Wait = decisionWait{}
	return p.commit(next)
}

// StartUnsure reports that the Agent of a start that ended with err may be there all the same, or still come up.
// unknown is what the caller makes of err. A start that takes an answer with it (PassToSuccessor) is stricter: it is
// unsure unless its Agent is known not to run.
func StartUnsure(ctx context.Context, err error, unknown bool) bool {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return unknown
	}
	return err != nil && p.receipt.WithSuccessor && !neverRan(err)
}

// SuccessorStarted returns err, what the start of that new Agent ended with. The answer of one that may run stays
// unconfirmed; any other answer goes to the supervisor, with why its Agent did not start.
func SuccessorStarted(ctx context.Context, err error) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if err == nil || !ok {
		return err
	}
	next, reason, unsure := *p.receipt, err, StartUnsure(ctx, err, false)
	if cause := errors.Unwrap(err); unsure && cause != nil {
		reason = cause // the supervisor is told in other words what to look at first (decision_with_new_agent)
	}
	if p.handbackReason != nil { // in the supervisor's language, and without anything secret
		next.LastError = p.handbackReason(reason, proto.SessionDeliveryNotSent)
	}
	next.LastError = cmp.Or(next.LastError, textfmt.Clip(textfmt.OneLine(reason.Error()), 240))
	if unsure {
		return errors.Join(ErrDecisionResumePending, err, p.commit(next))
	}
	next.WithSuccessor = false
	if saveErr := p.handback(next, supervisorHandoff); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	return err
}
