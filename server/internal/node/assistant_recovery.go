package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A failed turn is recovered before its idle state reaches the manager and the scheduled-run watcher. What was tried and
// what comes next is the owner's (nodeassistant.Recoveries); the node sends it and says what came of it.

// recoveries is shared by every connection of a resident node and its keeper (#33387); callers hold n.mu.
func (n *Node) recoveries() *nodeassistant.Recoveries {
	if n.assistantState.recoveries == nil {
		n.assistantState.recoveries = nodeassistant.NewRecoveries() // hand-built node
	}
	return n.assistantState.recoveries
}

type assistantRecoveryContextKey struct{}

// assistantModelServiceFailure is an internal error-kind entry: Codex's structured error proved a 429/5xx even when its
// message has no status; not published as TurnErrorKind. The value is assistantrecovery.ModelServiceFailure.
const assistantModelServiceFailure = assistantrecovery.ModelServiceFailure

// assistantRecordKind is an internal error-kind entry: the agent's record classified the turn, so its kind (kinds[0], ""
// for none) is the whole answer on a usage limit and words are not read (#3788). Value: assistantrecovery.RecordKind.
const assistantRecordKind = assistantrecovery.RecordKind

type assistantRecoveryCall struct {
	recovery *nodeassistant.Recovery
	restart  bool
}

var (
	errAssistantRecoveryCancelled = errors.New("assistant recovery superseded")
	errAssistantRecoveryTasks     = errors.New("assistant background tasks are running or not explicitly known to be empty")
)

func withAssistantRecovery(ctx context.Context, recovery *nodeassistant.Recovery, restart bool) context.Context {
	return context.WithValue(ctx, assistantRecoveryContextKey{}, assistantRecoveryCall{recovery: recovery, restart: restart})
}

func assistantRecoveryOf(ctx context.Context) (*nodeassistant.Recovery, bool) {
	call, _ := ctx.Value(assistantRecoveryContextKey{}).(assistantRecoveryCall)
	return call.recovery, call.restart
}

// noteAssistantRecoveryProcess follows the current process through a model replacement. During keeper handover it
// distinguishes a current result from a replaced process's late result; the latter must not overwrite pending work.
func (n *Node) noteAssistantRecoveryProcess(ctx context.Context, p *nodeassistant.Process) {
	recovery, _ := assistantRecoveryOf(ctx)
	if recovery == nil || p == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recoveries().Follows(recovery, p)
}

// The pure rules are the single source in assistantrecovery; these root aliases keep existing call sites and tests.
var (
	assistantModelRouteUnavailable = assistantrecovery.ModelRouteUnavailable
	assistantRecoverable           = assistantrecovery.Recoverable
	modelRecoveryIsOriginal        = assistantrecovery.IsOriginal
	modelRecoveryTargetsModel      = assistantrecovery.TargetsModel
)

// claudeResultKinds reads what the transcript says of the just-ended failed turn (transcript.claudeErrorKind): a result
// carries only text, a usage-limit text need not say "usage limit" (#3495), and not every such text is one (#3788). A turn
// Claude continues alone after the reset counts as a usage limit (typing would cancel it); a turn error brings
// assistantRecordKind. Read fresh, not the list cache that holds a growing transcript's meta for seconds.
func (n *Node) claudeResultKinds(id string) []string {
	path := n.transcriptPath(id)
	if path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	f := readQuickMeta(path, st).turnErr
	gatewayQuota := false
	taskExecution := false
	if f.kind == proto.TurnErrorUsageLimit && f.text != "" && assistantwire.GatewayQuotaText(f.text) {
		gatewayQuota = true
		if st, _ := n.state.get(id); st.TaskExecution {
			taskExecution = true // only strict tasks own a bounded same-model retry
		}
	}
	return nodeassistant.W122ResultKinds(f.resumes, f.text, f.kind, gatewayQuota, taskExecution)
}

// clearAssistantRecovery ends p's chain on a result that needs no recovery. answered: the turn succeeded, so a chain
// that had moved to another model holds the conversation on it (assistant_fallback_hold.go).
func (n *Node) clearAssistantRecovery(p *nodeassistant.Process, answered bool) {
	if p == nil || p.ID() == "" {
		return
	}
	launcher := p.StartedWith().Launcher
	model := p.Runs()
	n.mu.Lock()
	if n.assistantState.recoveryClosed && n.processes.Session(p.ID()) != p {
		n.recoveries().OverBetween(p.ID(), p) // the result handler may clear busy only after adopt has inspected it
		owner := ownerOf(p, n)
		n.mu.Unlock()
		if owner != n { // the result handler read the old owner before adoption; finish on the current one
			owner.clearAssistantRecovery(p, answered)
		}
		return
	}
	needPersist := false
	var completed *nodeassistant.Recovery
	if n.processes.Session(p.ID()) == p { // a replaced process's late result cannot clear its replacement's recovery
		r, from, moved := n.recoveries().Over(p.ID(), launcher)
		completed = r
		if answered && moved { // side effects stay under n.mu (n.mu->state.mu)
			if from.Model == model.Model {
				needPersist = n.releaseModelRecoveryLocked(p.ID(), from.Model)
			}
			n.processes.Hold(p.ID(), launcher, from, model, p.OpenedOn(), time.Now()) // after any release: a configured answer keeps the sticky hold (#3788)
		}
	}
	n.mu.Unlock()
	p.LeaveRecovery(completed) // the next queued turn must not inherit the finished turn's chain
	if needPersist {
		n.persistModelRecovery(p.ID())
		n.notifySessions()
	}
}

// cancelAssistantRecovery lets a user's newer message take over and releases the old turn's held busy flag, so a newer
// send refused before delivery does not leave the conversation working forever. No idle event is published: a successful
// send marks itself working, a refused one returns to its caller. A delivered recovery turn is answering (its busy is the
// process's own); clearing it would restart the process mid-answer (#3495).
func (n *Node) cancelAssistantRecovery(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	r, held := n.recoveries().Drop(id)
	p := n.processes.Session(id)
	if r != nil && p != nil {
		p.AnswerFor(r) // cancellation of the map entry does not rewrite this process's busy turn
	}
	n.mu.Unlock()
	if held && p != nil {
		p.ReleaseTurn()
	}
}

// recoverAssistantResult reserves this model's same-model retry or, after it fails, a move to the next model. True keeps
// the turn working: publishing the error now would let a scheduled run fail and rerun the task before recovery ends.
func (n *Node) recoverAssistantResult(p *nodeassistant.Process, failed bool, result string, kinds ...string) bool {
	return n.recoverAssistantResultFor(p, nil, failed, result, kinds...)
}

// recoverAssistantResultFor optionally requires the recovery that captured a pending result to still own the session.
// That identity check prevents a result delayed by process replacement from restarting a turn the user has cancelled.
func (n *Node) recoverAssistantResultFor(p *nodeassistant.Process, expected *nodeassistant.Recovery, failed bool, result string, kinds ...string) bool {
	if proto.IsExternalLauncher(p.StartedWith().Launcher) {
		return false // an explicit adapter pick never enters automatic model recovery
	}
	// A model the chain switched to that the gateway lacks was the recovery's pick: spent, remembered for the launcher,
	// and the chain moves on (#4283, #5234). A user-picked model stays theirs unless it answered within the hour, when
	// the gateway only failed momentarily (#5234). Predicates live in the node-free assistantrecovery core; here are the
	// lock reads and side effects (tool-search memory, budgets, goroutine).
	n.mu.Lock()
	recoveries := n.recoveries()
	n.mu.Unlock()
	unavailable := failed && assistantModelRouteUnavailable(result) && recoveries.Switched(p.ID(), nil)
	asked, ran, _ := p.TurnAsked()
	replyModel := asked.ReplyModel
	v, stop, toolSearchRemembered := nodeassistant.W122FailureVerdict(w122RecoveryDeps{n}, p.ID(), p.StartedWith().Launcher, p.RunningModel(), p.StartedWith().Endpoint,
		result, failed, unavailable, strictProtectedExecution(executionOf(p, ran)), ran.Strict, p.StartedWith().ToolSearchOff, p.StartedWith().Agent, replyModel, asked.RepliedAt, kinds)
	if toolSearchRemembered {
		// The endpoint refused Claude Code's tool search (#10365): the rule remembered it for the launcher/model, so
		// the next start loads every tool and the turn is resent once in such a process; refused again, the turn ends.
		n.logger.Printf("assistant %s: %s refused tool search for model %q: remembered, its next start loads every tool", short(p.ID()), p.StartedWith().Launcher, p.RunningModel())
	}
	if stop {
		// Deferral: ordinary service failures go to the manager's durable scheduler; strict task turns keep their
		// bounded same-model retry here. Protected/Stop verdicts belong to the owner's durable wait path.
		return false
	}
	failure := nodeassistant.NewFailure(result, kinds)
	n.mu.Lock()
	if n.assistantState.recoveryClosed {
		owner := ownerOf(p, n)
		if owner != n { // a result that read the old owner just before adoption continues on the new one
			n.mu.Unlock()
			return owner.recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		if assistantRecoveryGapGate != nil {
			assistantRecoveryGapGate()
		} // test seam: adopt runs in the owner-read/adoption-lock gap
		parked, here := n.seat().Park(p, expected, failure, recoveries)
		n.mu.Unlock()
		if !here { // the next connection took p over meanwhile
			return ownerOf(p, n).recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		if parked {
			p.HoldTurn()
		}
		return parked
	}
	attempt, held := recoveries.Next(&n.processes, p, expected, failure, v)
	n.mu.Unlock()
	if !held {
		return false
	}
	p.HoldTurn() // before the goroutine can finish: the caller must never overwrite an already-published final idle
	if attempt == nil {
		return true
	}
	if attempt.AllTools() {
		// The same model in a new process (runAssistantRecovery restarts a stale one); no other budget spent.
		n.logger.Printf("assistant %s: resent once with every tool loaded", short(p.ID()))
	} else if v.Unavailable() {
		model, reply := attempt.Unserved()
		n.clearStalePersistedModel(p.ID(), p.StartedWith().Launcher, model)
		if reply != model {
			n.clearStalePersistedModel(p.ID(), p.StartedWith().Launcher, reply)
		}
	}
	go n.runAssistantRecovery(p, attempt)
	return true
}

// assistantRecoveryModels is launchers.models, replaced by deterministic tests without a CLI or model call.
var assistantRecoveryModels = func(ctx context.Context, n *Node, launcher string) (proto.LauncherModels, error) {
	return n.launcherModels(withLauncherPurpose(ctx, "assistant"), launcher, "", false)
}

// assistantRecoverySend is the ordinary assistantSend recovery path, replaceable by a deterministic process handoff test.
var assistantRecoverySend func(context.Context, *Node, *nodeassistant.Process, string, string, modelExecution) error

// assistantRecoveryGapGate is a test seam once recoveries are closed: as a hand-over goes on, and before a result takes the adoption lock (#33387 W5-5b).
var assistantRecoveryGapGate func()

func init() {
	assistantRecoverySend = sendAssistantRecovery
}

func sendAssistantRecovery(ctx context.Context, n *Node, p *nodeassistant.Process, launcher, cwd string, execution modelExecution) error {
	execution.OriginDecisionRequired = true
	if execution.Supervision {
		ctx = sessionassistant.WithSupervision(ctx)
	}
	_, err := n.assistantSend(ctx, p.ID(), cwd, launcher, prompts.RenderModelRetry(), nil, "", "", execution)
	return err
}

// runAssistantRecovery sends the attempt, and goes on from a failure that came while it was being sent.
func (n *Node) runAssistantRecovery(p *nodeassistant.Process, attempt *nodeassistant.Attempt) {
	defer attempt.Ended()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	launcher, cwd, r := p.StartedWith().Launcher, p.StartedWith().Cwd, attempt.Recovery()
	if attempt.Switches() && !n.switchRecovery(ctx, p, attempt) {
		n.finishAssistantRecovery(p, r)
		return
	}
	restart := attempt.Switches() || n.toolSearchStale(p) || n.categoriesStale(p, cwd)
	err := assistantRecoverySend(withAssistantRecovery(ctx, r, restart), n, p, launcher, cwd, executionOf(p, attempt.Execution()))
	n.mu.Lock()
	pending, current := attempt.Sent()
	// A model switch replaces nodeassistant.Process. Its first result may already be pending when the send returns: go on
	// from that current process, not the old one that started this attempt.
	last := p
	if now := n.processes.Session(p.ID()); current && now != nil {
		last = now
	} else {
		current = false
	}
	n.mu.Unlock()
	if err != nil {
		n.logger.Printf("assistant %s: model recovery did not start: %v", p.ID()[:8], err)
	} else if pending == nil {
		return
	} else if text, kinds := pending.Said(); current && n.recoverAssistantResultFor(last, r, true, text, kinds...) {
		return
	}
	n.finishAssistantRecovery(last, r)
}

// switchRecovery picks the model the attempt goes on with, and shows the switch. It says no when there is none.
func (n *Node) switchRecovery(ctx context.Context, p *nodeassistant.Process, attempt *nodeassistant.Attempt) bool {
	id, launcher := p.ID(), p.StartedWith().Launcher
	if strictProtectedExecution(executionOf(p, attempt.Execution())) || n.recoveryProtected(id) {
		return false // a recovery queued before an upgrade/handover must obey the current policy too
	}
	list, err := assistantRecoveryModels(ctx, n, launcher)
	if err != nil {
		n.logger.Printf("assistant %s: list fallback models: %v", id[:8], err)
		return false
	}
	list = assistantrecovery.ResolveListModels(list, func(model string) string { return n.claudeModelArg(launcher, model) })
	failed, configured := attempt.Failed()
	fit := n.assistantFallbackFit(ctx, id, launcher, list, configured, failed)
	moved, ok := attempt.Switch(&n.processes, list, assistantrecovery.NewFit(fit.need, fit.prefer, fit.windows))
	if !ok {
		if fit.need > 0 && len(fit.windows) > 0 {
			n.logger.Printf("assistant %s: no fallback model left whose window holds %d tokens", id[:8], fit.need)
		}
		return false
	}
	if w := fit.windows[moved.To()]; w > 0 {
		n.logger.Printf("assistant %s: fallback %s (window %d) for a conversation needing %d", id[:8], moved.To(), w, fit.need)
	}
	nodeassistant.RecordSwitch(w122ModelDeps{n}, id, launcher, moved)
	return true
}

// finishAssistantRecoveryOnExit waits for an in-flight send before treating exit as final: a failed starter may be
// replaced by assistantSend's missing-command retry, so its old exit must not clear the replacement's recovery.
func (n *Node) finishAssistantRecoveryOnExit(p *nodeassistant.Process, r *nodeassistant.Recovery, waitErr error) {
	defer n.execution().Writes().Take(p.ID())()
	n.mu.Lock()
	current := n.processes.Session(p.ID())
	valid := n.recoveries().Of(p.ID()) == r
	n.mu.Unlock()
	if valid && current == nil {
		n.finishAssistantRecovery(p, r, waitErr)
	} else if !valid { // cancelled meanwhile (a Stop): the exit is the last word, as without a recovery (#3495)
		n.emitLive(p, "")
		n.notifySessions()
	}
}

// finishAssistantRecovery publishes the exhausted or undeliverable recovery's final idle state. Its transcript keeps
// the original upstream error; the scheduled-run watcher can fail only now, not between two recovery attempts.
func (n *Node) finishAssistantRecovery(p *nodeassistant.Process, r *nodeassistant.Recovery, exit ...error) {
	n.mu.Lock()
	current := n.processes.Session(p.ID()) == p
	end, ok := n.recoveries().End(p.ID(), r) // an exhausted chain leaves no bookkeeping behind
	n.mu.Unlock()
	if !ok {
		return
	}
	if len(exit) > 0 && end.Words() == "" && !current {
		n.recordAssistantExitError(p.ID(), p, exit[0])
	}
	if tried, resets, exhausted := end.Exhausted(); exhausted {
		// A switched chain keeps From/To; a tool-search-only resend (#10365) records none (the hub words it itself).
		n.recordRecoveryExhausted(p.ID(), ModelRecoveryReason(end.Words()), resets, tried)
	}
	if end.NoRoute() {
		n.handleModelRouteFailureForced(p, end.Words(), true)
	}
	if current {
		p.EndRecovery(r)
	}
	n.emitLive(p, "")
	n.notifySessions()
}

// handleModelRouteFailure clears a stale persisted/recovery-selected model from sessionState on model_not_found/route so
// later turns fall back to the launcher default instead of repeating the failure (#15622); an explicit per-turn pick stays.
func (n *Node) handleModelRouteFailure(p *nodeassistant.Process, result string) {
	n.handleModelRouteFailureForced(p, result, false)
}

func (n *Node) handleModelRouteFailureForced(p *nodeassistant.Process, result string, forceFromRecovery bool) {
	if p == nil || p.ID() == "" || !assistantModelRouteUnavailable(result) {
		return
	}
	launcher := p.StartedWith().Launcher
	runs := p.Runs()
	model, persisted, fromRecovery := runs.Model, runs.PersistedModel, forceFromRecovery || runs.FromRecovery
	if model == "" {
		return
	}
	st, ok := n.state.get(p.ID())
	session := nodeassistant.W122NewModelSession(ok, st.Launcher, st.ModelFromRecovery, st.ModelRecovery)
	nodeassistant.W122HandleRouteFailure(w122RecoveryDeps{n}, p.ID(), launcher, model, persisted, fromRecovery, session)
}

// clearStalePersistedModel clears session id's persisted Model when it still names badModel on launcher, resetting
// ModelFingerprint to "launcher-default" so the next turn starts cleanly on the launcher's default model.
func (n *Node) clearStalePersistedModel(id, launcher, badModel string) bool {
	if id == "" || badModel == "" || n.state == nil {
		return false
	}
	cleared := false
	n.state.update(id, func(v *sessionState) bool {
		if !nodeassistant.W122StalePersistedMatch(v.Model, v.Launcher, badModel, launcher) {
			return false
		}
		v.Model = ""
		v.ModelEffort = ""
		v.ModelFingerprint = "launcher-default"
		v.ModelFromRecovery = false
		cleared = true
		return true
	})
	return cleared
}

// sanitizePersistedModel resets a persisted sessionState.Model to the launcher default when reuse would trap the
// conversation on a stale/unavailable/recovery-selected model (#15622). Explicit per-turn choices never reach it.
func (n *Node) sanitizePersistedModel(ctx context.Context, id, launcher string, st sessionState, execution *modelExecution, crossEngine, followsSetting bool, callerEffort string) {
	nodeassistant.W122SanitizePersistedModel(w122RecoveryDeps{n}, ctx, id, launcher,
		st.ModelFromRecovery, st.ModelRecovery, &execution.Execution, crossEngine, followsSetting, callerEffort)
}

// persistedModelAvailableOnLauncher reports whether a persisted model is valid for launcher without spawning a CLI
// probe. The pure matching rules live in assistantrecovery.PersistedModelAvailable; this shell supplies the Node
// lookups.
func (n *Node) persistedModelAvailableOnLauncher(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return assistantrecovery.PersistedModelAvailable(ctx, launcher, model, requireKnown,
		n.managed.Launcher, n.resolveClaudeModelArg, n.cachedLauncherModels, managedConfiguredModels)
}

// managedConfiguredModels is the node shell for the pure configured-model identity set; providerEnv stays in the
// launcher environment layer and is injected.
func managedConfiguredModels(l proto.ManagedLauncher) map[string]bool {
	return assistantrecovery.ManagedConfiguredModels(l, providerEnv)
}

func (n *Node) cachedLauncherModels(name, agent string) (proto.LauncherModels, bool) {
	fp := n.catalogFingerprint(name)
	candidates := []string{agent}
	if agent == "" {
		candidates = []string{"claude", "codex"}
	}
	launcherModelsCache.Lock()
	defer launcherModelsCache.Unlock()
	for _, a := range candidates {
		if a == "" {
			continue
		}
		key := n.home + "\x00" + name + "\x00" + a + "\x00" + fp
		if at, ok := launcherModelsCache.at[key]; ok && time.Since(at) < launcherModelsStale {
			return launcherModelsCache.got[key], true
		}
	}
	return proto.LauncherModels{}, false
}

// w122RecoveryDeps adapts Node state to the assistant package's recovery
// rules ports. W122* methods only convert fields/root types; locking and the
// recovery registry stay on the Node side.
type w122RecoveryDeps struct{ n *Node }

func (d w122RecoveryDeps) W122Lock()   { d.n.mu.Lock() }
func (d w122RecoveryDeps) W122Unlock() { d.n.mu.Unlock() }
func (d w122RecoveryDeps) W122Logf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

func (d w122RecoveryDeps) W122ModelUnavailable(launcher, model string) bool {
	return d.n.processes.Unavailable(launcher, model, oneMillionSuffix)
}
func (d w122RecoveryDeps) W122ClaudeArg(launcher, model string) string {
	return d.n.claudeModelArg(launcher, model)
}
func (d w122RecoveryDeps) W122AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return d.n.assistantAgent(ctx, launcher)
}
func (d w122RecoveryDeps) W122ResolveClaudeArg(ctx context.Context, launcher, model string) (string, error) {
	return d.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (d w122RecoveryDeps) W122PersistedAvailable(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return d.n.persistedModelAvailableOnLauncher(ctx, launcher, model, requireKnown)
}

func (d w122RecoveryDeps) W122RouteUnavailable(id, launcher, model, resolved string) {
	d.n.processes.RouteUnavailable(id, launcher, model, resolved, time.Now())
}
func (d w122RecoveryDeps) W122ClearStale(id, launcher, model string) bool {
	return d.n.clearStalePersistedModel(id, launcher, model)
}

// W122ModelRecovery/W122Put/W122Notify back the same-package marker helpers
// without routing through the extracted root forwards.
func (d w122RecoveryDeps) W122ModelRecovery(id string) *proto.ModelRecovery {
	return d.n.modelRecovery(id)
}
func (d w122RecoveryDeps) W122Put(id string, r *proto.ModelRecovery) {
	d.n.putModelRecovery(id, r)
}
func (d w122RecoveryDeps) W122Notify() { d.n.notifySessions() }

func (d w122RecoveryDeps) W122Protected(id string) bool { return d.n.recoveryProtected(id) }
func (d w122RecoveryDeps) W122NoteToolSearchRefused(launcher, model, endpoint string) bool {
	return d.n.noteToolSearchRefused(launcher, model, endpoint)
}
