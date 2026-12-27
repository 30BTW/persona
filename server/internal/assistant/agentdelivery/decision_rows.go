package agentdelivery

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	maxDecisionRows  = 60
	maxDecisionBytes = 32 * 1024
)

// DecisionHistory contains only effective decisions. A failed read is distinct from an empty history.
type DecisionHistory struct {
	rows       []db.TodoDecisionRow
	readFailed bool
}

// ReadDecisionHistory keeps successful reads even when one of the continuation ancestors is unavailable.
func ReadDecisionHistory(ctx context.Context, ids []string,
	list func(context.Context, string, bool) ([]db.TodoDecisionRow, error), logf func(string, ...any),
) DecisionHistory {
	var h DecisionHistory
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		rows, err := list(ctx, id, false)
		if err != nil {
			if logf != nil {
				logf("decisions: todo %s: %v", id, err)
			}
			h.readFailed = true
			continue
		}
		h.rows = append(h.rows, rows...)
	}
	slices.SortFunc(h.rows, func(a, b db.TodoDecisionRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return h
}

func (h DecisionHistory) Empty() bool { return len(h.rows) == 0 && !h.readFailed }

// Render chooses newest first within each source group, then restores chronological order for display.
func (h DecisionHistory) Render(language, title string, view func(db.TodoDecisionRow) prompts.TodoDecision) string {
	var users, others []int
	for i, row := range slices.Backward(h.rows) {
		if gate.OwnerSource(row.Source) {
			users = append(users, i)
		} else {
			others = append(others, i)
		}
	}
	order := append(users, others...)
	render := func(indices []int) string {
		d := prompts.TodoDecisions{
			Language: language, Title: title,
			Decisions:    make([]prompts.TodoDecision, 0, len(indices)),
			Omitted:      len(order) - len(indices),
			OmittedUsers: len(users),
			ReadFailed:   h.readFailed,
		}
		for _, i := range slices.Sorted(slices.Values(indices)) {
			r := h.rows[i]
			if gate.OwnerSource(r.Source) {
				d.OmittedUsers--
			}
			item := view(r)
			item.N = len(d.Decisions) + 1
			d.Decisions = append(d.Decisions, item)
		}
		return prompts.RenderTodoDecisions(d)
	}

	// Most histories need one render. Charge the actual escaped text, labels, and notices to the byte limit.
	n := min(len(order), maxDecisionRows)
	if full := render(order[:n]); len(full) <= maxDecisionBytes {
		return full
	}
	// A large row can leave space for smaller decisions. Never split a row or drop the warning.
	kept := make([]int, 0, n)
	result := render(nil)
	// The empty selection includes every omission notice. Allow for that prefix
	// in the cheap precheck; the full render below enforces the actual limit.
	noticeSlack := len(result)
	for _, i := range order {
		if len(kept) == maxDecisionRows {
			break
		}
		item := view(h.rows[i])
		if len(result)-noticeSlack+len(item.Question)+len(item.Choice)+len(item.Reason) > maxDecisionBytes {
			continue
		}
		candidate := append(kept, i)
		if trial := render(candidate); len(trial) <= maxDecisionBytes {
			kept = candidate
			result = trial
		}
	}
	return result
}

// OwnerCannotStats sums the events of kind (the owner could not answer) by the supervisor conversation that asked, then by answer.
func OwnerCannotStats(events []db.WorkEvent, kind string) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		sup, _ := e.Detail["supervisor"].(string)
		resp, _ := e.Detail["response"].(string)
		if out[sup] == nil {
			out[sup] = map[string]int{}
		}
		out[sup][resp]++
	}
	return out
}
