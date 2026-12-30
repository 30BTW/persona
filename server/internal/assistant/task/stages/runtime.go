package stages

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/afterwake"
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// RuntimeInputs is what decides a reported runtime besides the stage: how far the work must go and which PRs deliver
// it, as the assistant read them for this change.
type RuntimeInputs struct {
	gate          func() string
	checksReason  string
	missingTarget bool
	deliveries    func(pr string, earlier []string) []string
	excluded      map[string]bool
}

// NewRuntimeInputs takes the delivery gate, read when it is needed, the reason of a wait for pending checks, whether a
// target repository has no PR yet, the delivery PRs of a stage and the normalized URLs of the PRs that are none.
func NewRuntimeInputs(gate func() string, checksReason string, missingTarget bool, deliveries func(pr string, earlier []string) []string,
	excluded map[string]bool) RuntimeInputs {
	return RuntimeInputs{gate: gate, checksReason: checksReason, missingTarget: missingTarget, deliveries: deliveries, excluded: excluded}
}

// Excludes reports whether the PR at url was taken off the task's deliveries.
func (in RuntimeInputs) Excludes(url string) bool { return in.excluded[taskapp.NormalizePRURL(url)] }

func (st TodoStage) runtimeFacts(in RuntimeInputs) taskapp.RuntimeFacts {
	facts := taskapp.NewRuntimeFacts(in.gate(), in.missingTarget)
	for _, url := range in.deliveries(st.PR, st.PRs) {
		status, watch := st.observed(url), st.DeployFor(url)
		facts.Observe(url, status.State, status.Checks, status.NeedsWork(), watch.State, watch.Hub, watch.Gate, watch.Merged)
	}
	return facts
}

func (st *TodoStage) refreshRuntime(at time.Time, in RuntimeInputs, changedPR string) bool {
	facts := st.runtimeFacts(in)
	state, gate, unblock := facts.ResolveRuntimeDelivery()
	wasMerged := st.Delivery != nil && st.Delivery.State == DeliveryMerged
	changed := false
	if prev := st.Delivery; state != "" && (prev == nil || prev.State != state || prev.Gate != gate || prev.Unblock != unblock) {
		st.Delivery = &TodoDelivery{State: state, Gate: gate, Unblock: unblock, At: at.UTC()}
		changed = true
	}
	if state == DeliveryLive && projection.StageIndex(st.Stage) < projection.StageIndex("deploy") {
		st.Stage, changed = "deploy", true
	}
	if at.Before(st.RuntimeAt) {
		changedPR = ""
	}
	if !st.Phase.Valid() || changedPR == "" && !st.ObservedWait && st.Phase != assistantwire.TaskPhaseReviewing {
		return changed
	}
	excluded := st.WaitState != nil && in.Excludes(st.WaitState.Target.Ref)
	if !facts.CanResolveWait(st.WaitState, st.ObservedWait, excluded, changedPR) {
		return changed
	}
	phase, wait := facts.ResolveProviderRuntimeTransition(in.checksReason)
	if phase == "" && st.ObservedWait && (excluded || wasMerged && state == DeliveryPR) {
		phase = assistantwire.TaskPhaseReviewing
	}
	if phase != "" && (phase != st.Phase || !taskapp.SameTaskWait(wait, st.WaitState) || st.ObservedWait != (wait != nil)) {
		st.Phase, st.WaitState, st.ObservedWait = phase, wait, wait != nil
		changed = true
	}
	return changed
}

// Follower is the assistant's side of one runtime change. Both run while no other stage change can: open, which says
// why the task takes none any more, before the stages are looked at, and told once the change is kept.
type Follower struct {
	open func() error
	told func(before, after TodoStage)
}

// NewFollower is the follower with both, neither nil.
func NewFollower(open func() error, told func(before, after TodoStage)) Follower {
	return Follower{open: open, told: told}
}

// changeRuntime serializes runtime, delivery and PR changes. A failed write leaves the memory and the saved row intact.
func (b *Book) changeRuntime(ctx context.Context, id string, f Follower, change func(*TodoStage) (bool, error)) (bool, error) {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	if err := f.open(); err != nil {
		return false, err
	}
	before, after, changed, err := b.changeOne(ctx, id, change)
	if err != nil || !changed {
		return false, err
	}
	f.told(before, after)
	return true, nil
}

func (b *Book) changeOne(ctx context.Context, id string, change func(*TodoStage) (bool, error)) (before, after TodoStage, changed bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return before, after, false, errors.New("task stages could not be read")
	}
	cur := b.stages[id]
	before = cur.Clone()
	if changed, err = change(&cur); err != nil || !changed {
		return before, after, false, err
	}
	if err = b.keepLocked(ctx, id, cur, nil); err != nil {
		return before, after, false, err
	}
	return before, cur.Clone(), true, nil
}

// Report is what an Agent said of its task's runtime.
type Report struct {
	phase, initial assistantwire.TaskPhase
	wait           *assistantwire.TaskWaitState
	block          *TaskRuntimeBlock
	pr             string
	at             time.Time
}

// NewReport is a report made at: phase as declared ("" for none, then initial is what its kind implies for a task that
// had no runtime), the PR it delivers, and its wait and block, whose deadlines the book settles in place.
func NewReport(phase, initial assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, block *TaskRuntimeBlock, pr string, at time.Time) Report {
	return Report{phase: phase, initial: initial, wait: wait, block: block, pr: pr, at: at}
}

// UnobservedWait is how long a reported external wait nothing observes lasts without a deadline of its own.
const UnobservedWait = 2 * time.Hour

// RecordReport keeps an Agent's report. current, asked before the stages are looked at, says whether nothing observes
// the report's external wait, or why the report no longer holds.
func (b *Book) RecordReport(ctx context.Context, id string, r Report, in RuntimeInputs, current func() (unobserved bool, err error), f Follower) (bool, error) {
	var unobserved bool
	var stale error
	open := f.open
	f.open = func() error {
		if err := open(); err != nil {
			return err
		}
		unobserved, stale = current()
		return nil
	}
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		if stale == nil && r.at.Before(st.RuntimeAt) {
			stale = errors.New("the task changed while recording the report")
		}
		if stale != nil {
			return false, stale
		}
		return st.report(r, in, unobserved), nil
	})
}

func (st *TodoStage) report(r Report, in RuntimeInputs, unobserved bool) bool {
	wasStructured, block, wait := st.HasRuntime(), r.block, r.wait
	if block != nil || r.phase != "" {
		if old := st.BlockedReport; block != nil && old != nil && block.SameWait(*old) {
			block.Since, block.Rev = old.Since, old.Rev
			if !block.Due.IsZero() && !old.Due.IsZero() && (wait == nil || wait.Until.IsZero()) {
				block.Due = old.Due
			}
		}
		st.BlockedReport = copied(block)
	}
	if r.phase != "" || !wasStructured && r.initial != "" {
		p := r.phase
		if p == "" {
			p = r.initial
		}
		if block != nil && block.Recheck && wait != nil && wait.Until.IsZero() {
			wait.Until = block.Due
		}
		if wait != nil && wait.WaitingOn == assistantwire.WaitExternal && wait.Until.IsZero() && unobserved {
			wait.Until = r.at.Add(UnobservedWait).UTC()
			if old := st.WaitState; old != nil && old.WaitingOn == wait.WaitingOn && old.Target.Ref == wait.Target.Ref {
				if !old.Until.IsZero() {
					wait.Until = old.Until
				} else if !st.RuntimeAt.IsZero() {
					wait.Until = st.RuntimeAt.Add(UnobservedWait).UTC()
				}
			}
		}
		if p != assistantwire.TaskPhaseWaiting || wait != nil {
			st.WaitState, st.ObservedWait = copied(wait), false
		}
		st.Phase = p
		st.advanceRuntimeStage()
	} else if r.pr == "" && block == nil {
		return false
	}
	st.RuntimeAt = r.at.UTC()
	st.bindPR(r.pr)
	st.refreshRuntime(r.at, in, "")
	return true
}

// Working notes that task id's Agent started a turn at. A native continuation may carry a rework wake, which
// supersedes only waits from before the new round. Missed-turn recovery likewise keeps reports at or after
// waitBefore (the recovered turn's end), and can keep the review's completion check.
func (b *Book) Working(ctx context.Context, id string, at, waitBefore time.Time, keepCheck bool, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		if at.Before(st.RuntimeAt) || !waitBefore.IsZero() && !st.RuntimeAt.Before(waitBefore) ||
			!st.Phase.Valid() && st.BlockedReport == nil {
			return false, nil
		}
		st.BlockedReport = nil
		st.WaitState, st.ObservedWait, st.RuntimeAt = nil, false, at.UTC()
		if !keepCheck {
			st.Check = nil
		}
		if st.Phase.Valid() {
			st.Phase = assistantwire.TaskPhaseWorking
		}
		st.advanceRuntimeStage()
		return true, nil
	})
}

// StartSent keeps the attempt that sends task id's creation ID to its node.
func (b *Book) StartSent(ctx context.Context, id string, run *db.TodoRun, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		st.CreationRun = copied(run)
		return true, nil
	})
}

// WaitFor has task id wait for wait, which something observes, from at on.
func (b *Book) WaitFor(ctx context.Context, id string, wait assistantwire.TaskWaitState, at time.Time, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		st.Phase, st.WaitState, st.ObservedWait, st.RuntimeAt = assistantwire.TaskPhaseWaiting, &wait, true, at
		return true, nil
	})
}

// EndWait has task id work again when it still waits until exactly until.
func (b *Book) EndWait(ctx context.Context, id string, until time.Time, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		if st.Phase != assistantwire.TaskPhaseWaiting || st.WaitState == nil || !st.WaitState.Until.Equal(until) {
			return false, nil
		}
		st.Phase, st.WaitState, st.ObservedWait = assistantwire.TaskPhaseWorking, nil, false
		return true, nil
	})
}

// PrerequisitesDone ends task id's wait for one of the to-dos it comes after, unless its runtime moved on from
// runtimeAt or the task no longer names after, which stillAfter says.
func (b *Book) PrerequisitesDone(ctx context.Context, id string, after []string, runtimeAt time.Time, stillAfter func() bool, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		if !stillAfter() || !st.RuntimeAt.Equal(runtimeAt) || !afterwake.AfterWait(after, st.Phase, st.WaitState) {
			return false, nil
		}
		st.Phase, st.WaitState, st.ObservedWait, st.BlockedReport, st.RuntimeAt = assistantwire.TaskPhasePreparing, nil, false, nil, time.Now().UTC()
		return true, nil
	})
}

// Deployment is one look at whether the running hub contains a PR.
type Deployment struct {
	pr, state, hub, gate string
	merged               func(before bool) bool
	at                   time.Time
}

// NewDeployment is the check of pr at: its state (DeployIn and the others), the hub's commit, what holds it, and
// whether it is merged given what was known before.
func NewDeployment(pr, state, hub, gate string, merged func(before bool) bool, at time.Time) Deployment {
	return Deployment{pr: pr, state: state, hub: hub, gate: gate, merged: merged, at: at}
}

// DeployChecked keeps a checked build and its projected task state in one write, for a task whose Agents report its
// phase. A result for a replaced reference or from an older pass cannot win.
func (b *Book) DeployChecked(ctx context.Context, id string, d Deployment, in RuntimeInputs, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		if !st.HasRuntime() || !slices.Contains(in.deliveries(st.PR, st.PRs), d.pr) {
			return false, nil
		}
		old := st.DeployFor(d.pr)
		if d.at.Before(old.CheckedAt) || d.state == DeployUnmerged && old.State != DeployIn {
			return false, nil
		}
		if d.at.Equal(old.CheckedAt) {
			return st.refreshRuntime(d.at, in, ""), nil
		}
		observations := map[string]DeployWatch{}
		maps.Copy(observations, st.Deployments)
		if st.Deploy != nil {
			observations[st.Deploy.PR], st.Deploy = *st.Deploy, nil
		}
		observations[d.pr] = DeployWatch{PR: d.pr, Since: d.at.UTC(), Hub: d.hub, State: d.state, Merged: d.merged(old.Merged), CheckedAt: d.at.UTC(), Gate: d.gate}
		st.Deployments = observations
		st.refreshRuntime(d.at, in, d.pr)
		return true, nil
	})
}

// GateChanged settles a merged delivery again after the delivery gate changed. observedDeployment, asked with the
// task as it stands, says its observed wait is for that deployment.
func (b *Book) GateChanged(ctx context.Context, id string, in RuntimeInputs, observedDeployment func() bool, f Follower) (bool, error) {
	return b.changeRuntime(ctx, id, f, func(st *TodoStage) (bool, error) {
		previous := st.Delivery
		if previous == nil || previous.State != DeliveryMerged || previous.Unblock == UnblockUser {
			return false, nil
		}
		if !st.HasRuntime() {
			watch := st.Deploy
			if watch == nil || watch.PR != st.PR || !watch.Merged && watch.State != DeployOut || previous.Unblock != UnblockOther || in.gate() == taskapp.DeliveryGateLive {
				return false, nil
			}
			updated := *previous
			updated.Gate, updated.Unblock = "", UnblockAgent
			st.Delivery = &updated
			return true, nil
		}
		if st.ObservedWait && !observedDeployment() {
			return false, nil
		}
		return st.refreshRuntime(time.Now(), in, ""), nil
	})
}
