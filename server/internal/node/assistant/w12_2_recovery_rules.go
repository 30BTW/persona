package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// w122SanitizeDeps is the node lookups sanitizePersistedModel performs.
type w122SanitizeDeps interface {
	W122ModelUnavailable(launcher, model string) bool
	W122ClaudeArg(launcher, model string) string
	W122AssistantAgent(ctx context.Context, launcher string) (string, error)
	W122ResolveClaudeArg(ctx context.Context, launcher, model string) (string, error)
	W122PersistedAvailable(ctx context.Context, launcher, model string, requireKnown bool) bool
	W122Logf(format string, args ...any)
}

// W122SanitizePersistedModel resets a persisted execution identity that would
// trap the conversation on a stale/unavailable/recovery-selected model. It
// mutates e in place, preserving the node-only execution fields the root holds.
func W122SanitizePersistedModel(d w122SanitizeDeps, ctx context.Context, id, launcher string, modelFromRecovery bool, recovery *proto.ModelRecovery, e *modelswitch.Execution, crossEngine, followsSetting bool, callerEffort string) {
	model := e.Model
	if model == "" {
		return
	}
	drop := func(reason string) {
		d.W122Logf("assistant %s: dropping persisted model %q on %s (%s); falling back to launcher default", id, model, launcher, reason)
		e.Model = ""
		e.Effort = callerEffort
		e.UseEffort = true
		e.Fingerprint = "launcher-default"
		e.PersistedModel = false
	}
	if !proto.ValidModelID(model) {
		drop("invalid model id")
		return
	}
	if d.W122ModelUnavailable(launcher, model) {
		drop("marked unavailable")
		return
	}
	if resolved := d.W122ClaudeArg(launcher, model); resolved != "" && resolved != model && d.W122ModelUnavailable(launcher, resolved) {
		drop("resolved model marked unavailable")
		return
	}
	if modelFromRecovery {
		drop("persisted from automatic recovery")
		return
	}
	if assistantrecovery.TargetsModel(recovery, model) {
		if !crossEngine && recovery.From != "" && recovery.From != model && proto.ValidModelID(recovery.From) && !d.W122ModelUnavailable(launcher, recovery.From) &&
			d.W122PersistedAvailable(ctx, launcher, recovery.From, false) {
			d.W122Logf("assistant %s: restoring configured model %q in place of recovery model %q on %s", id, recovery.From, model, launcher)
			e.Model = recovery.From
			return
		}
		drop("persisted from model recovery")
		return
	}
	if agent, err := d.W122AssistantAgent(ctx, launcher); err == nil && agent == "claude" {
		if _, err := d.W122ResolveClaudeArg(ctx, launcher, model); err != nil {
			drop("unresolved tier alias")
			return
		}
	}
	if !crossEngine {
		return
	}
	// The request's options belonged to a different engine, but the saved model may belong to the launcher we are
	// actually resuming on. For a session that follows global settings, require proof from that launcher before
	// reusing a saved model; an unknown legacy model still falls back to the launcher's default.
	if !d.W122PersistedAvailable(ctx, launcher, model, followsSetting) {
		drop("not in launcher configuration or catalog")
	}
}

// W122ResultKinds classifies the just-ended failed turn from the transcript
// meta the node read fresh.
func W122ResultKinds(resumes bool, text, kind string, gatewayQuota, taskExecution bool) []string {
	if resumes {
		return []string{proto.TurnErrorUsageLimit, assistantrecovery.RecordKind}
	}
	if text == "" {
		return nil // no failed turn written (yet): the words decide
	}
	if kind == proto.TurnErrorUsageLimit && gatewayQuota {
		if taskExecution {
			// Only strict tasks own a bounded same-model retry.
			return []string{proto.TurnErrorTransient, assistantrecovery.RecordKind}
		}
	}
	return []string{kind, assistantrecovery.RecordKind}
}

// W122ExecutionForModel keeps the requested effort when the fallback supports
// it, matching the model picker.
func W122ExecutionForModel(e modelswitch.Execution, list proto.LauncherModels, id string) modelswitch.Execution {
	e.Model = id
	e.Effort = assistantrecovery.NormalizeEffort(list, id, e.Effort)
	return e
}

// W122StalePersistedMatch reports whether session state v still names the bad
// model on the same launcher (an empty launcher constraint matches any).
func W122StalePersistedMatch(stateModel, stateLauncher, badModel, launcher string) bool {
	if stateModel != badModel {
		return false
	}
	if launcher != "" && stateLauncher != "" && stateLauncher != launcher {
		return false
	}
	return true
}

// w122RouteFailureDeps is the root state handleModelRouteFailureForced reads
// and mutates. It embeds the note/clear primitives so the same-package helpers
// can run without routing back through the root forwards.
type w122RouteFailureDeps interface {
	w122RouteNoteDeps
	w122ClearMarkerDeps
	W122ClearStale(id, launcher, model string) bool
	W122Logf(format string, args ...any)
}

// W122HandleRouteFailure clears a stale persisted/recovery-selected model on
// a model-not-found/route failure. The node supplies the process and state
// snapshot; this holds the predicates and branch order.
func W122HandleRouteFailure(d w122RouteFailureDeps, id, launcher, model string, persisted, fromRecovery bool, st W122ModelSession) {
	if model == "" {
		return
	}
	staleRecovery := st.Found() && (st.ModelFromRecovery() ||
		(st.Recovery() != nil && st.Recovery().To == model && !assistantrecovery.IsOriginal(st.Recovery(), model)))
	if !persisted && !fromRecovery && !staleRecovery {
		return
	}
	W122NoteRouteUnavailable(d, id, launcher, model)
	if d.W122ClearStale(id, launcher, model) {
		d.W122Logf("assistant %s: cleared stale persisted model %q on %s after model-route failure", id, model, launcher)
	}
	if st.Found() && st.Recovery() != nil && st.Recovery().To == model && !assistantrecovery.IsOriginal(st.Recovery(), model) && !st.Recovery().ChainExhausted {
		W122ClearMarker(d, id)
	}
}

// w122RouteNoteDeps is what W122NoteRouteUnavailable needs.
type w122RouteNoteDeps interface {
	W122ClaudeArg(launcher, model string) string
	W122RouteUnavailable(id, launcher, model, resolved string)
}

// W122NoteRouteUnavailable records the model and its resolved gateway arg as
// unavailable and drops an active hold targeting that failing model.
func W122NoteRouteUnavailable(d w122RouteNoteDeps, id, launcher, model string) {
	if launcher == "" || model == "" {
		return
	}
	d.W122RouteUnavailable(id, launcher, model, d.W122ClaudeArg(launcher, model))
}

// w122FailureDeps supplies the protected-conversation predicate and the
// tool-search memory side effect during failure classification.
type w122FailureDeps interface {
	W122Protected(id string) bool
	W122NoteToolSearchRefused(launcher, model, endpoint string) bool
}

// W122FailureVerdict classifies a failed turn and performs the tool-search
// memory write. stop is true when the caller must not enter the recovery
// chain (scheduler deferral, protected owner, or no recovery applies).
func W122FailureVerdict(d w122FailureDeps, id, launcher, model, endpoint, result string, failed, unavailable, executionProtected, strict, toolSearchForceOff bool, agent, replyModel string, repliedAt time.Time, kinds []string) (assistantrecovery.Verdict, bool, bool) {
	v := assistantrecovery.ClassifyFailure(failed, strict, executionProtected, unavailable, toolSearchForceOff,
		d.W122Protected(id), agent, result, replyModel, repliedAt, time.Now(), assistantrecovery.AnsweredRecently, kinds)
	if v.DeferScheduler() {
		return v, true, false
	}
	remembered := false
	if v.ToolSearch() && d.W122NoteToolSearchRefused(launcher, model, endpoint) {
		remembered = true
	}
	if v.ProtectedStop() || v.Stop() {
		return v, true, remembered
	}
	return v, false, remembered
}
