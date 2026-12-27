package projection

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

var taskStages = [...]string{"plan", "develop", "review", "merge", "deploy", "verify"}

// StageIndex gives the position in the task's code stages, or -1 when no stage is known.
func StageIndex(stage string) int { return slices.Index(taskStages[:], stage) }

// PRProgress combines the latest observations of a task's pull requests.
type PRProgress struct {
	draft, review, ready, merged, unknown bool
}

// Observe adds one linked pull request's forge state, review and checks.
func (p *PRProgress) Observe(state, review, checks string, draft, conflicts bool) {
	switch state {
	case "open":
		switch {
		case draft:
			p.draft = true
		case conflicts || review != "approved" || checks != "success" && checks != "none":
			p.review = true
		default:
			p.ready = true
		}
	case "merged":
		p.merged = true
	case "closed":
		// Closing without a merge supplies no progress.
	default:
		p.unknown = true
	}
}

// Stage advances the recorded stage using pull requests and the task's delivery stage.
func (p PRProgress) Stage(recorded, delivery string, unobserved bool) string {
	incomplete := unobserved || p.unknown
	var observed string
	switch {
	case p.draft:
		observed = "develop"
	case p.review || p.ready && incomplete:
		observed = "review"
	case p.ready || p.merged && !incomplete:
		observed = "merge"
	}
	// A recorded merge hold may describe an earlier PR. Do not let it bypass a follow-up's outstanding work.
	if delivery == "merge" && (p.draft || p.review || incomplete && (p.ready || p.merged)) {
		delivery = ""
	}
	next := max(StageIndex(observed), StageIndex(delivery))
	if next > StageIndex(recorded) {
		return taskStages[next]
	}
	return recorded
}

// StageBar draws the stages with the one reached marked: ✅ before it, 🔵 on it, ⚪ after (none known: all ⚪). done: the
// work ended there with nothing left to deploy (stage_done): the steps it went through, then Done, all ✅.
func StageBar(l i18n.Lang, stage string, done bool) string {
	at := StageIndex(stage)
	if done && at >= 0 {
		parts := make([]string, 0, at+2)
		for _, st := range taskStages[:at+1] {
			parts = append(parts, "✅"+i18n.T(l, "assistant-reports.stage_"+st))
		}
		return strings.Join(append(parts, "✅**"+i18n.T(l, "assistant-reports.stage_done")+"**"), " → ")
	}
	parts := make([]string, len(taskStages))
	for i, st := range taskStages {
		mark := "⚪"
		switch {
		case i < at:
			mark = "✅"
		case i == at:
			mark = "🔵"
		}
		name := i18n.T(l, "assistant-reports.stage_"+st)
		if i == at {
			name = "**" + name + "**"
		}
		parts[i] = mark + name
	}
	return strings.Join(parts, " → ")
}
