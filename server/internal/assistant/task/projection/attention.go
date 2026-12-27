package projection

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectionAttention is one row's direction-tree attention inputs: whether the row has a canonical display state
// (a canonical parent does not carry a Needs-you child) and whether its role pipeline owner action folds it into
// needs_you like Core TaskSummary.
type DirectionAttention struct {
	canonical, pipelineNeedsYou bool
}

// Canonical reports whether the row has a canonical display state.
func (a DirectionAttention) Canonical() bool { return a.canonical }

// PipelineNeedsYou reports whether the row's role pipeline owner action turns it into needs_you.
func (a DirectionAttention) PipelineNeedsYou() bool { return a.pipelineNeedsYou }

// FoldDirectionAttention reconciles each row's hydrated role pipeline with its final view and wait the same way
// Core TaskSummary does: apply the pipeline owner action and keep the attention only when it turns a task that was
// not already needs_you into needs_you. facts[i] is row i and pipelineFor(i) its hydrated pipeline (may be nil);
// views and waits are keyed by row id.
func FoldDirectionAttention(manager assistantwire.TaskManagerID, facts []todoview.Facts,
	pipelineFor func(i int) *assistantwire.RolePipelineSummary,
	views map[string]assistantwire.TodoSummary, waits map[string]*assistantwire.TodoWait, now time.Time,
) map[string]DirectionAttention {
	out := make(map[string]DirectionAttention, len(facts))
	for i := range facts {
		id := facts[i].ID
		attention := DirectionAttention{canonical: facts[i].Canonical != nil}
		if rp := pipelineFor(i); rp != nil {
			view, wait := views[id], waits[id]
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
