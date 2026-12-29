package briefs

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- the result against the brief (#3822) ----

// Words is the result as a tool's answer says it: one clause per criterion.
func (r *BriefResult) Words() string {
	if r == nil || len(r.Criteria) == 0 {
		return ""
	}
	var parts []string
	for _, c := range r.Criteria {
		switch c.State {
		case criterionMet:
			parts = append(parts, fmt.Sprintf("%q met", c.Criterion))
		case criterionNotMet:
			parts = append(parts, fmt.Sprintf("%q NOT met", c.Criterion))
		case criterionDropped:
			parts = append(parts, fmt.Sprintf("%q dropped (%s)", c.Criterion, c.Change))
		default:
			parts = append(parts, fmt.Sprintf("%q not checked", c.Criterion))
		}
	}
	out := " Against its brief: " + strings.Join(parts, "; ") + "."
	if len(r.AlsoDone) > 0 {
		out += " Also done: " + strings.Join(r.AlsoDone, "; ") + "."
	}
	return out
}

// Unsettled: an accepted result has a criterion that is not met or was not checked.
func (r *BriefResult) Unsettled() []string {
	var out []string
	if r == nil {
		return nil
	}
	for _, c := range r.Criteria {
		if c.State == criterionNotMet || c.State == criterionUnchecked {
			out = append(out, c.Criterion)
		}
	}
	return out
}

// CriteriaMost is the most criteria a receipt lists; the rest are counted.
const CriteriaMost = 8

// ResultOf holds a review's checks against brief's criteria as they stand: each criterion met, not met or not
// checked (matched by its text; a check that names no criterion of the brief is ignored here), then the criteria scope
// changes dropped, each with the change that dropped it, then what was done beyond the brief.
func ResultOf(brief TaskBrief, checks []assistantwire.ReviewCheck, alsoDone []string, todo, by, verdict string, at time.Time) BriefResult {
	r := BriefResult{At: at.UTC(), Todo: todo, By: by, Verdict: verdict, Criteria: []BriefCriterion{}}
	for _, c := range brief.Criteria {
		row := BriefCriterion{Criterion: c, State: criterionUnchecked}
		for _, k := range checks {
			if clip(oneLine(k.Criterion), 200) != c {
				continue
			}
			row.Evidence = k.Evidence
			if row.State = criterionNotMet; k.Met {
				row.State = criterionMet
			}
		}
		r.Criteria = append(r.Criteria, row)
	}
	r.Criteria = append(r.Criteria, brief.Dropped()...)
	for _, x := range alsoDone {
		if x = clip(oneLine(x), 200); x != "" && len(r.AlsoDone) < 6 {
			r.AlsoDone = append(r.AlsoDone, x)
		}
	}
	return r
}

// CriteriaFrom is each criterion of brief as it stands while the work goes on, read from the one place
// that tracks it: the supervision ledger's per-criterion state (#3635, criteria.go: what the agent reported and what
// a review or the judge checked, with its evidence). met and not_met as the ledger has them, pending as unchecked;
// then the criteria scope changes dropped, which the ledger no longer lists (from the brief's log).
func CriteriaFrom(brief TaskBrief, ledger []db.TodoCriterion) []BriefCriterion {
	var list []BriefCriterion
	for _, c := range brief.Criteria {
		row := BriefCriterion{Criterion: c, State: criterionUnchecked}
		for _, k := range ledger {
			if !taskapp.SameCriterion(k.Criterion, c) {
				continue
			}
			switch k.State {
			case "met":
				row.State, row.Evidence = criterionMet, k.Evidence
			case "not_met":
				row.State, row.Evidence = criterionNotMet, k.Evidence
			}
		}
		list = append(list, row)
	}
	return append(list, brief.Dropped()...)
}

// NotMetLine is the conclusion card's one line for the criteria the work did not meet, in language l (the first three,
// then how many more); "" when none was missed.
func NotMetLine(l i18n.Lang, r *BriefResult) string {
	if r == nil {
		return ""
	}
	var missed []string
	for _, c := range r.Criteria {
		if c.State == criterionNotMet {
			missed = append(missed, botcard.EscapeMarkdown(clip(oneLine(c.Criterion), 60)))
		}
	}
	if len(missed) == 0 {
		return ""
	}
	list := strings.Join(missed[:min(len(missed), 3)], i18n.T(l, "assistant-reports.not_met_sep"))
	if len(missed) > 3 {
		list += i18n.T(l, "assistant-reports.not_met_more", i18n.Args{"n": len(missed) - 3})
	}
	return i18n.T(l, "assistant-reports.not_met", i18n.Args{"list": list})
}
