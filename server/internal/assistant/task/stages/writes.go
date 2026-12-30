package stages

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Step is what moves a task's stage: the stage reached, its PR and kind, and what it rests on. The zero Step moves
// nothing.
type Step struct {
	stage, pr, kind string
	verified        bool
	onPR            string
	legacy, prose   bool
	runtime         *RuntimeInputs
}

// NewStep reaches stage ("unverified" takes an earlier acceptance back) with pr and kind, "" for unchanged.
func NewStep(stage, pr, kind string) Step { return Step{stage: stage, pr: pr, kind: kind} }

// Verified is s of work that passed its acceptance.
func (s Step) Verified(verified bool) Step {
	s.verified = verified
	return s
}

// OnPR is s seen on pr: it moves nothing once the stage holds another PR ("" for any).
func (s Step) OnPR(pr string) Step {
	s.onPR = pr
	return s
}

// FromReply is s read from a reply's prose, which never moves a task whose Agents report its phase. legacy says its PR
// was only named there, so it fills an empty place and replaces none.
func (s Step) FromReply(legacy bool) Step {
	s.prose, s.legacy = true, legacy
	return s
}

// WithRuntime is s of a PR whose observed facts also settle the runtime, by in.
func (s Step) WithRuntime(in RuntimeInputs) Step {
	s.runtime = &in
	return s
}

// Advance moves task id's stage, never back except for "unverified". allowed is asked before the stages are looked at,
// while no other stage change can run. told hears the stage once it is kept, before the next change. It is false when
// the step did not apply or could not be kept.
func (b *Book) Advance(ctx context.Context, id string, step Step, allowed func() bool, told func(TodoStage)) bool {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	if !allowed() {
		return false
	}
	st, changed, ok := b.advance(ctx, id, step)
	if changed {
		told(st)
	}
	return ok
}

func (b *Book) advance(ctx context.Context, id string, step Step) (st TodoStage, changed, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		b.host.Logf("task %s: stage %s not kept: the stages could not be read", id, step.stage)
		return TodoStage{}, false, false
	}
	cur := b.stages[id]
	if step.prose && cur.HasRuntime() || (step.onPR != "" || step.legacy) && cur.PR != step.onPR {
		return TodoStage{}, false, false
	}
	if !cur.advance(step) {
		return TodoStage{}, false, true
	}
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		b.host.Logf("task %s: stage: %v", id, err)
		return TodoStage{}, false, false
	}
	return cur.clone(), true, true
}

func (st *TodoStage) advance(step Step) (changed bool) {
	stage, kind := step.stage, step.kind
	if step.verified && !st.Verified {
		st.Verified, changed = true, true
	}
	if stage == "unverified" {
		// A later review requests another check: an older acceptance or keyword match is not a pass.
		if st.Verified {
			st.Verified, changed = false, true
		}
		stage = ""
		if st.Stage == "verify" {
			st.Stage, changed = "deploy", true
			if st.Delivery != nil && DeliveryStage(st.Delivery.State) != "" {
				st.Stage = DeliveryStage(st.Delivery.State)
			}
		}
	}
	if st.Verified {
		stage = "verify"
	}
	if step.pr != "" || st.PR != "" {
		kind = "code"
	}
	if kind != "" && kind != st.Kind {
		st.Kind, changed = kind, true
	}
	if projection.StageIndex(stage) > projection.StageIndex(st.Stage) {
		st.Stage, changed = stage, true
	}
	changed = st.bindPR(step.pr) || changed
	if step.pr != "" && st.HasRuntime() && step.runtime != nil {
		changed = st.refreshRuntime(time.Now(), *step.runtime, "") || changed
	}
	return changed
}

// ForgetPR removes pr, which is no delivery of task id, and installs only an explicitly recovered replacement, never an
// unproven historical reference. Without one the whole reference history and its hold go too; unlink then removes the
// links reported for them, before the stage changes, and its error leaves the stage as it was.
func (b *Book) ForgetPR(ctx context.Context, id, pr, replacement string, unlink func(TodoStage) error, told func(TodoStage)) error {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, changed, err := b.forgetPR(ctx, id, pr, replacement, unlink)
	if changed {
		told(st)
	}
	return err
}

func (b *Book) forgetPR(ctx context.Context, id, pr, replacement string, unlink func(TodoStage) error) (TodoStage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false, fmt.Errorf("task %s: stages could not be read", id)
	}
	cur := b.stages[id]
	if replacement == "" {
		if err := unlink(cur.clone()); err != nil {
			return TodoStage{}, false, err
		}
	}
	removed := cur.PR == pr
	history := slices.DeleteFunc(slices.Clone(cur.PRs), func(p string) bool { return p == pr })
	changed := removed || len(history) != len(cur.PRs)
	cur.PRs = history
	if removed {
		cur.PR = replacement
		if replacement != "" {
			cur.PRs = slices.DeleteFunc(cur.PRs, func(p string) bool { return p == replacement })
		} else {
			cur.PRs = nil
		}
		if cur.PRStatus != nil && (cur.PR == "" || cur.PRStatus.URL == pr) {
			cur.PRStatus = nil
		}
		cur.unreviewed()
	}
	removedWatch := cur.Deploy != nil && (cur.Deploy.PR == pr || removed && cur.PR == "")
	if removedWatch {
		cur.Deploy, changed = nil, true
	}
	if removed || removedWatch {
		cur.dropPRDelivery()
	}
	if !changed {
		return TodoStage{}, false, nil
	}
	cur.Check = deliveryverify.ClearTaskCheckEvidence(cur.Check)
	cur.pruneDeployments()
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		return TodoStage{}, false, fmt.Errorf("task %s: remove non-PR: %w", id, err)
	}
	return cur.clone(), true, nil
}

// unreviewed takes back a stage only a PR reached, once there is none.
func (st *TodoStage) unreviewed() {
	if st.PR == "" && !st.Verified && (st.Stage == "review" || st.Stage == "merge") {
		st.Stage = "develop"
	}
}

func (st *TodoStage) dropPRDelivery() {
	if st.Delivery != nil && (st.Delivery.State == DeliveryPR || st.Delivery.State == DeliveryMerged) {
		st.Delivery = nil
	}
}

// PrunePRs removes only the PRs whose normalized URLs are in excluded, removed or demoted by the owner, preserving
// unrelated history. The newest remaining earlier PR takes the current one's place, so its facts and the stage stay
// aligned.
func (b *Book) PrunePRs(ctx context.Context, id string, excluded map[string]bool, told func(TodoStage)) error {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, changed, err := b.prunePRs(ctx, id, excluded)
	if changed {
		told(st)
	}
	return err
}

func (b *Book) prunePRs(ctx context.Context, id string, excluded map[string]bool) (TodoStage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false, errors.New("stage ledger could not be read")
	}
	cur := b.stages[id]
	matches := func(raw string) bool { return excluded[taskapp.NormalizePRURL(raw)] }
	removedCurrent := matches(cur.PR)
	history := slices.DeleteFunc(slices.Clone(cur.PRs), matches)
	facts := maps.Clone(cur.EarlierPRStatus)
	maps.DeleteFunc(facts, func(raw string, _ TodoPRStatus) bool { return matches(raw) })
	changed := removedCurrent || len(history) != len(cur.PRs) || len(facts) != len(cur.EarlierPRStatus)
	if cur.Deploy != nil && (matches(cur.Deploy.PR) || removedCurrent) {
		cur.Deploy, changed = nil, true
	}
	if !changed {
		return TodoStage{}, false, nil
	}
	cur.PRs = history
	if removedCurrent {
		cur.PR, cur.PRStatus = "", nil
		if n := len(cur.PRs); n > 0 {
			cur.PR, cur.PRs = cur.PRs[n-1], cur.PRs[:n-1]
			if fact, ok := facts[cur.PR]; ok {
				cur.PRStatus = &fact
				delete(facts, cur.PR)
			}
		}
		cur.dropPRDelivery()
		cur.unreviewed()
	}
	cur.EarlierPRStatus = facts
	cur.Check = deliveryverify.ClearTaskCheckEvidence(cur.Check)
	cur.pruneDeployments()
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		return TodoStage{}, false, err
	}
	return cur.clone(), true, nil
}

// FollowPRs adds urls to task id's stage as earlier PRs (oldest first, the current PR unchanged), so their facts are
// observed too.
func (b *Book) FollowPRs(ctx context.Context, id string, urls []string, told func(TodoStage)) {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	if st, changed := b.followPRs(ctx, id, urls); changed {
		told(st)
	}
}

func (b *Book) followPRs(ctx context.Context, id string, urls []string) (TodoStage, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false
	}
	cur := b.stages[id]
	prs := slices.Clone(cur.PRs)
	for _, u := range urls {
		k := taskapp.NormalizePRURL(u)
		if k == taskapp.NormalizePRURL(cur.PR) || slices.ContainsFunc(prs, func(p string) bool { return taskapp.NormalizePRURL(p) == k }) {
			continue
		}
		prs = keptPRs(prs, u)
	}
	if slices.Equal(prs, cur.PRs) {
		return TodoStage{}, false
	}
	cur.PRs = prs
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		b.host.Logf("task %s: follow linked delivery PRs: %v", id, errors.Unwrap(err))
		return TodoStage{}, false
	}
	return cur.clone(), true
}

// RecordDelivery keeps d as task id's delivery. reviewedAt is its latest review: the same owner hold with none since
// its supervisor was told is not news for the supervisor. legacy says d was read from prose or a poll, which never
// speaks for a task whose Agents report its phase. False leaves the previous delivery, so deterministic supervision
// cannot consume a failed write.
func (b *Book) RecordDelivery(ctx context.Context, id string, d TodoDelivery, reviewedAt time.Time, legacy bool, told func(TodoStage)) bool {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, changed, ok := b.recordDelivery(ctx, id, d, reviewedAt, legacy)
	if changed {
		told(st)
	}
	return ok
}

func (b *Book) recordDelivery(ctx context.Context, id string, d TodoDelivery, reviewedAt time.Time, legacy bool) (st TodoStage, changed, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		b.host.Logf("task %s: delivery %s not kept: the stages could not be read", id, d.State)
		return TodoStage{}, false, false
	}
	cur := b.stages[id]
	if legacy && cur.HasRuntime() {
		return TodoStage{}, false, false
	}
	if was := cur.Delivery; was != nil && was.State == d.State && was.Gate == d.Gate && was.Unblock == d.Unblock {
		// A later owner hold can ask for the same action again after a review cleared it.
		if d.Unblock != UnblockUser || !d.At.After(was.At) {
			return TodoStage{}, false, true
		}
		if !was.SupervisorTold.IsZero() && reviewedAt.Before(was.SupervisorTold) {
			d.SupervisorTold = was.SupervisorTold
		}
	}
	cur.Delivery = &d
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		b.host.Logf("task %s: delivery: %v", id, errors.Unwrap(err))
		return TodoStage{}, false, false
	}
	return cur.clone(), true, true
}

// MarkHoldTold keeps when task id's hold recorded at was handed to its supervisor; false when it was told already,
// replaced meanwhile, or could not be kept (then it is not told: the next pass tries again).
func (b *Book) MarkHoldTold(ctx context.Context, id string, at, now time.Time, told func(TodoStage)) bool {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, ok := b.markHoldTold(ctx, id, at, now)
	if ok {
		told(st)
	}
	return ok
}

func (b *Book) markHoldTold(ctx context.Context, id string, at, now time.Time) (TodoStage, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false
	}
	cur := b.stages[id]
	if cur.Delivery == nil || !cur.Delivery.At.Equal(at) || !cur.Delivery.SupervisorTold.IsZero() {
		return TodoStage{}, false
	}
	d := *cur.Delivery
	d.SupervisorTold = now.UTC()
	cur.Delivery = &d
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		b.host.Logf("task %s: delivery hold: %v", id, errors.Unwrap(err))
		return TodoStage{}, false
	}
	return cur.clone(), true
}

// setLocked has st in memory even when it cannot be saved: a deployment watch and a check are observed again.
func (b *Book) setLocked(ctx context.Context, id string, st TodoStage) {
	b.stages[id] = st
	if err := b.save(ctx, id, b.stages, nil); err != nil {
		b.host.Logf("task %s: stages: %v", id, err)
	}
}

// WatchDeploy holds task id short of deployed until w's PR is out. A task whose Agents report its phase is left to the
// objective sweep.
func (b *Book) WatchDeploy(ctx context.Context, id string, w DeployWatch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return
	}
	cur := b.stages[id]
	if cur.HasRuntime() {
		return
	}
	cur.Deploy = &w
	b.setLocked(ctx, id, cur)
}

// RenewWatch replaces task id's watch with w, unless another has started since.
func (b *Book) RenewWatch(ctx context.Context, id string, w DeployWatch) {
	b.changeWatch(ctx, id, w.Since, &w)
}

// Unwatch drops task id's watch made at since (a newer one stays).
func (b *Book) Unwatch(ctx context.Context, id string, since time.Time) {
	b.changeWatch(ctx, id, since, nil)
}

func (b *Book) changeWatch(ctx context.Context, id string, since time.Time, next *DeployWatch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.stages[id]; ok && cur.Deploy != nil && cur.Deploy.Since.Equal(since) {
		cur.Deploy = next
		b.setLocked(ctx, id, cur)
	}
}

// SetCheck keeps check as task id's acceptance check, nil for none; false when there was none to drop, or the stages
// could not be read.
func (b *Book) SetCheck(ctx context.Context, id string, check *assistantwire.TaskCheck) bool {
	return b.changeCheck(ctx, id, func(cur *assistantwire.TaskCheck) (*assistantwire.TaskCheck, bool) {
		return check, check != nil || cur != nil
	})
}

// VerifyDelivery keeps report in task id's check, making one when it has none, and returns the check.
func (b *Book) VerifyDelivery(ctx context.Context, id string, report *assistantwire.DeliveryVerification) (check *assistantwire.TaskCheck, kept bool) {
	kept = b.changeCheck(ctx, id, func(cur *assistantwire.TaskCheck) (*assistantwire.TaskCheck, bool) {
		next := assistantwire.TaskCheck{At: report.CheckedAt}
		if cur != nil {
			next = *cur
		}
		next.DeliveryVerification = report
		check = copied(&next)
		return &next, true
	})
	return check, kept
}

func (b *Book) changeCheck(ctx context.Context, id string, change func(*assistantwire.TaskCheck) (*assistantwire.TaskCheck, bool)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		b.host.Logf("task %s: check not kept: the stages could not be read", id)
		return false
	}
	cur := b.stages[id]
	next, ok := change(cur.Check)
	if !ok {
		return false
	}
	cur.Check = next
	if cur.empty() {
		delete(b.stages, id)
	} else {
		b.stages[id] = cur
	}
	if err := b.save(ctx, id, b.stages, nil); err != nil {
		b.host.Logf("task %s: check: %v", id, err)
	}
	return true
}
