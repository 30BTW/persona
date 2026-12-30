package stages

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

var errUnread = errors.New("stages could not be read")

// Observed is what came of a PR's observed facts. The zero Observed is stale: they are older than what is kept, or would
// undo a merge, and nothing changed.
type Observed struct{ replaced, same, settled, kept bool }

// Stale reports whether they were older than what is kept.
func (o Observed) Stale() bool { return o == Observed{} }

// Replaced reports whether the stage follows another PR by now: nothing changed.
func (o Observed) Replaced() bool { return o.replaced }

// Same reports whether they were the same facts at the same time; Settled, whether they settled the runtime again.
func (o Observed) Same() bool { return o.same }

// Settled reports whether the same facts settled the runtime again.
func (o Observed) Settled() bool { return o.settled }

// ObservePR keeps the facts observed of one of open task id's PRs, dated against what is kept. in settles the runtime
// by them, nil while the PRs' roles cannot be read. claim makes, from the dated facts and the ones before, the settings
// saved with them. told hears a stage that changed, before the next change.
func (b *Book) ObservePR(ctx context.Context, id string, status TodoPRStatus, in *RuntimeInputs,
	claim func(status TodoPRStatus, previous *TodoPRStatus) (map[string]any, error), told func(TodoStage, Observed)) (TodoStage, Observed, error) {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, seen, err := b.observePR(ctx, id, status, in, claim)
	if err == nil && (seen.settled || seen.kept) {
		told(st, seen)
	}
	return st, seen, err
}

func (b *Book) observePR(ctx context.Context, id string, status TodoPRStatus, in *RuntimeInputs,
	claim func(status TodoPRStatus, previous *TodoPRStatus) (map[string]any, error)) (TodoStage, Observed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, Observed{}, errUnread
	}
	cur := b.stages[id]
	previous := cur.kept(status.URL)
	if !previous.supersededBy(status) {
		return TodoStage{}, Observed{}, nil
	}
	settles := in != nil && cur.HasRuntime()
	if previous != nil && previous.CheckedAt.Equal(status.CheckedAt) && status.SameRuntimeFacts(*previous) {
		if !settles || !cur.refreshRuntime(status.CheckedAt, *in, "") {
			return TodoStage{}, Observed{same: true}, nil
		}
		return cur.Clone(), Observed{same: true, settled: true}, b.keepLocked(ctx, id, cur, nil)
	}
	status = status.DatedMerge(previous)
	extra, claimErr := claim(status, copied(previous))
	if !cur.keep(status) {
		return TodoStage{}, Observed{replaced: true}, nil
	}
	if in != nil {
		cur.noteMergeTrainObservation(status, previous, time.Now().UTC())
	}
	if settles {
		changedPR := ""
		if previous == nil || !status.SameRuntimeFacts(*previous) {
			changedPR = status.URL
		}
		cur.refreshRuntime(status.CheckedAt, *in, changedPR)
	}
	if claimErr != nil {
		return TodoStage{}, Observed{kept: true}, claimErr
	}
	return cur.Clone(), Observed{kept: true}, b.keepLocked(ctx, id, cur, extra)
}

// ObserveClosed keeps only the facts observed of a closed task's PR: no claim, signal or other change comes of them.
func (b *Book) ObserveClosed(ctx context.Context, id string, status TodoPRStatus, told func(TodoStage)) error {
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	st, changed, err := b.observeClosed(ctx, id, status)
	if changed {
		told(st)
	}
	return err
}

func (b *Book) observeClosed(ctx context.Context, id string, status TodoPRStatus) (TodoStage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx) {
		return TodoStage{}, false, errUnread
	}
	cur := b.stages[id]
	previous := cur.kept(status.URL)
	if !previous.supersededBy(status) || !cur.keep(status.DatedMerge(previous)) {
		return TodoStage{}, false, nil
	}
	if err := b.keepLocked(ctx, id, cur, nil); err != nil {
		return TodoStage{}, false, err
	}
	return cur.Clone(), true, nil
}

// kept are the facts kept of the PR at url, nil for none.
func (st TodoStage) kept(url string) *TodoPRStatus {
	if st.PR == url {
		return st.PRStatus
	}
	if f, ok := st.EarlierPRStatus[url]; ok {
		return &f
	}
	return nil
}

// keep puts status in its PR's place; false when the stage does not follow that PR.
func (st *TodoStage) keep(status TodoPRStatus) bool {
	switch {
	case st.PR == status.URL:
		st.PRStatus = &status
	case slices.Contains(st.PRs, status.URL):
		facts := make(map[string]TodoPRStatus, len(st.EarlierPRStatus)+1)
		maps.Copy(facts, st.EarlierPRStatus)
		facts[status.URL] = status
		st.EarlierPRStatus = facts
	default:
		return false
	}
	return true
}
