package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
)

// LinkedTodos returns, by id, the to-dos an agent session is or was linked to, and which of them it still works for.
func LinkedTodos(rows map[string]*Todo, machine, session string, sameMachine func(string, string) bool) (todos map[string]Todo, active map[string]bool) {
	todos, active = map[string]Todo{}, map[string]bool{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.SessionID != session || (machine != "" && agent.MachineID != "" && !sameMachine(agent.MachineID, machine)) {
				continue
			}
			if _, seen := todos[row.ID]; !seen {
				todos[row.ID] = CopyTodo(row)
			}
			active[row.ID] = active[row.ID] || agent.Active()
		}
	}
	return todos, active
}

// PlanParentCandidates projects the rows a dispatch from self can file a task under: the candidates by id, the ids of
// those self owns, the ones accepted since recentSince, the sessions an open to-do holds, and when each session last had a
// to-do done.
func PlanParentCandidates(rows map[string]*Todo, active map[[2]string]string, currentID, self string, isLeader bool, recentSince time.Time) (book map[string]Todo, owned []string, recent []Todo, openAgents map[[2]string]bool, latestDone map[[2]string]time.Time) {
	book, openAgents, latestDone = map[string]Todo{}, map[[2]string]bool{}, map[[2]string]time.Time{}
	for key, id := range active {
		if row := rows[id]; row != nil && (row.DoneAt == nil || row.FollowUpStartFailed()) {
			openAgents[key] = true
		}
	}
	for id, row := range rows {
		if row == nil {
			continue
		}
		if row.DoneAt != nil && !row.FailedStart() {
			for _, agent := range row.Agents {
				if agent.DismissedAt == nil && agent.StartError == "" && agent.MachineID != "" && agent.SessionID != "" {
					key := [2]string{agent.MachineID, agent.SessionID}
					if row.DoneAt.After(latestDone[key]) {
						latestDone[key] = *row.DoneAt
					}
				}
			}
		}
		if row.Cancelled() {
			continue
		}
		supervisor := ""
		if row.Supervision != nil {
			supervisor = row.Supervision.Supervisor
		}
		mine := id == currentID || row.Origin == self || supervisor == self ||
			(supervisor == "" && row.DirectionID == self && isLeader)
		if mine || (row.Origin == "" && supervisor == "" && row.DirectionID == "") {
			book[id] = CopyTodo(row)
		}
		if mine {
			owned = append(owned, id)
			if row.DoneAt != nil && !row.FailedStart() && row.Supervision.StateOf(*row) == ReviewAccepted &&
				!row.DoneAt.Before(recentSince) {
				recent = append(recent, book[id])
			}
		}
	}
	slices.Sort(owned)
	return book, owned, recent, openAgents, latestDone
}

// DecisionEntityOwned verifies ownership against the current row and all other rows.
func DecisionEntityOwned(rows map[string]*Todo, todoID, machine, session string, addresses []string, wantLinkedAt time.Time, temp ...time.Time) bool {
	current := rows[todoID]
	if current == nil {
		return false
	}
	return agentdelivery.VerifyDecisionEntityOwned(machine, session, addresses, wantLinkedAt,
		current.DoneAt == nil, current.Agents,
		func(visit func(bool, []TodoAgent) bool) {
			for id, other := range rows {
				if id == todoID || other == nil {
					continue
				}
				if !visit(other.DoneAt == nil, other.Agents) {
					return
				}
			}
		}, linkMeta, temp...)
}

func linkMeta(agent TodoAgent) (string, string, time.Time, *time.Time, *time.Time) {
	return agent.MachineID, agent.SessionID, agent.LinkedAt, agent.ReleasedAt, agent.DismissedAt
}
