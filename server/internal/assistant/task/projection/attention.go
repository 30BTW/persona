package projection

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectionAttention is one row's direction-tree attention inputs: whether the row has a canonical display state
// (a canonical parent does not carry a Needs-you child), whether its projected view alerts the owner right now
// (projection.Facts.NeedsAttention), whether a recheck decision is suppressing its Needs-you status, its next
// decision freshness boundary, and whether its role pipeline owner action folds it into needs_you like Core TaskSummary.
type DirectionAttention struct {
	canonical, pipelineNeedsYou, needsAttention, recheckHidden bool
	freshnessNext                                              time.Time
}

// Canonical reports whether the row has a canonical display state.
func (a DirectionAttention) Canonical() bool { return a.canonical }

// PipelineNeedsYou reports whether the row's role pipeline owner action turns it into needs_you.
func (a DirectionAttention) PipelineNeedsYou() bool { return a.pipelineNeedsYou }

// NeedsAttention reports whether the row's projected view alerts the owner right now.
func (a DirectionAttention) NeedsAttention() bool { return a.needsAttention }

// RecheckHidden reports whether a recheck decision suppresses this row from Needs you.
func (a DirectionAttention) RecheckHidden() bool { return a.recheckHidden }

// FreshnessNext returns the earliest future time at which this row's decision freshness changes, or zero.
func (a DirectionAttention) FreshnessNext() time.Time { return a.freshnessNext }

// FoldDirectionAttention reconciles each row's hydrated role pipeline and decision freshness with its final view
// and wait the same way Core TaskSummary and projection.Counts do. facts[i] is row i and pipelineFor(i) its hydrated
// pipeline (may be nil); views and waits are keyed by row id.
func FoldDirectionAttention(manager assistantwire.TaskManagerID, facts []todoview.Facts,
	pipelineFor func(i int) *assistantwire.RolePipelineSummary,
	views map[string]assistantwire.TodoSummary, waits map[string]*assistantwire.TodoWait, now time.Time,
) map[string]DirectionAttention {
	viewList := make([]assistantwire.TodoSummary, len(facts))
	for i := range facts {
		viewList[i] = views[facts[i].ID]
	}
	needs, recheckHidden := todoview.RowAttention(facts, viewList)
	out := make(map[string]DirectionAttention, len(facts))
	for i := range facts {
		id := facts[i].ID
		view, wait := viewList[i], waits[id]
		attention := DirectionAttention{
			canonical:      facts[i].Canonical != nil,
			needsAttention: needs[i],
			recheckHidden:  recheckHidden[i],
			freshnessNext:  todoview.DecisionFreshnessNextChange(&facts[i], now),
		}
		if rp := pipelineFor(i); rp != nil {
			rp = rolepipeline.ReconciledSummaryIn(rp, view, wait, "")
			before := SummaryAt(manager, &facts[i], view, wait, false, now)
			after := before
			after.RolePipeline = rp
			ApplyPipelineAttention(&after, rp)
			attention.pipelineNeedsYou = before.Phase != assistantwire.CoreTaskPhaseNeedsYou &&
				after.Phase == assistantwire.CoreTaskPhaseNeedsYou
		}
		out[id] = attention
	}
	return out
}
