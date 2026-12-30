package book

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// RowSnapshot returns an independent copy of the row with id.
func RowSnapshot(rows map[string]*Todo, id string) (Todo, bool) {
	row := rows[id]
	if row == nil {
		return Todo{}, false
	}
	return CopyTodo(row), true
}

// HasOpenSupervised reports whether an open row is supervised by id.
func HasOpenSupervised(rows map[string]*Todo, supervisorID string) bool {
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && row.Supervision != nil && row.Supervision.Supervisor == supervisorID {
			return true
		}
	}
	return false
}

// DecisionCandidates returns open rows supervised by supervisorID in a decision-visible state.
func DecisionCandidates(rows map[string]*Todo, supervisorID string) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Supervision == nil ||
			row.Supervision.Supervisor != supervisorID || row.Supervision.State != ReviewNeedsUser {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// PendingDecisionInputs returns open row snapshots and titles for every row.
func PendingDecisionInputs(rows map[string]*Todo) ([]Todo, map[string]string) {
	open := make([]Todo, 0, len(rows))
	titles := make(map[string]string, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		titles[row.ID] = strings.TrimSpace(row.Title)
		if row.DoneAt == nil {
			open = append(open, CopyTodo(row))
		}
	}
	return open, titles
}

// UnattendedHandedOut returns tasks handed out without an active worker or owner-held supervision.
func UnattendedHandedOut(rows map[string]*Todo) []Todo {
	carried := map[string]bool{}
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && row.PartOf != "" {
			carried[row.PartOf] = true
		}
	}
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Origin == "" || row.StartError != "" || row.Quiet ||
			row.IsConcern() || row.SomedayUntil != nil || carried[row.ID] ||
			slices.ContainsFunc(row.Agents, TodoAgent.Active) {
			continue
		}
		candidate := Todo{
			ID:          row.ID,
			Title:       row.Title,
			Origin:      row.Origin,
			DirectionID: row.DirectionID,
			CreatedAt:   row.CreatedAt,
		}
		if row.Supervision != nil && row.Supervision.Supervisor != "" {
			candidate.Supervision = &Supervision{Supervisor: row.Supervision.Supervisor}
		}
		out = append(out, candidate)
	}
	slices.SortFunc(out, func(a, b Todo) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// SessionTodos copies the to-dos one of sessions works on, whatever machine id the link has.
func SessionTodos(rows map[string]*Todo, sessions ...string) []Todo {
	var out []Todo
	for _, row := range rows {
		if row != nil && slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() && slices.Contains(sessions, agent.SessionID)
		}) {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

// CardCancellation reads the to-dos (SessionTodos) a card's session works for: whether one is open, otherwise the latest closed one
// when it was cancelled ("" when it was finished).
func CardCancellation(todos []Todo, machine, dispatch, interactionSession string, canonical func(string) string) (hasOpen bool, cancelledID string, cancelledAt time.Time) {
	var latestClosed time.Time
	for _, row := range todos {
		if !slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() &&
				canonical(agent.MachineID) == machine &&
				(agent.SessionID == dispatch || agent.SessionID == interactionSession)
		}) {
			continue
		}
		if row.DoneAt == nil && !row.Cancelled() {
			return true, cancelledID, cancelledAt
		}
		if row.DoneAt != nil && row.DoneAt.After(latestClosed) {
			latestClosed, cancelledID, cancelledAt = *row.DoneAt, "", time.Time{}
			if row.Cancelled() {
				cancelledID, cancelledAt = row.ID, *row.DoneAt
			}
		}
	}
	return false, cancelledID, cancelledAt
}
