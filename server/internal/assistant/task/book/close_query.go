package book

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgentLink is one Agent link of a to-do, as a list hands it to the recheck that runs after the Agent's session was
// read. doneAt is when the to-do was done, zero for an open one.
type AgentLink struct {
	todoID, machineID, sessionID string
	doneAt                       time.Time
}

// NewAgentLink names the link of machineID/sessionID on todoID.
func NewAgentLink(todoID, machineID, sessionID string, doneAt time.Time) AgentLink {
	return AgentLink{todoID: todoID, machineID: machineID, sessionID: sessionID, doneAt: doneAt}
}

func (l AgentLink) TodoID() string    { return l.todoID }
func (l AgentLink) MachineID() string { return l.machineID }
func (l AgentLink) SessionID() string { return l.sessionID }
func (l AgentLink) DoneAt() time.Time { return l.doneAt }

func (l AgentLink) names(agent TodoAgent) bool {
	return agent.MachineID == l.machineID && agent.SessionID == l.sessionID
}

// CompletedAgents returns non-released agents on completed tasks without an active binding.
func CompletedAgents(rows map[string]*Todo, active map[[2]string]string) []AgentLink {
	var out []AgentLink
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt == nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.ReleasedAt != nil || agent.DismissedAt != nil {
				continue
			}
			if _, open := active[[2]string{agent.MachineID, agent.SessionID}]; open {
				continue
			}
			out = append(out, NewAgentLink(row.ID, agent.MachineID, agent.SessionID, *row.DoneAt))
		}
	}
	return out
}

// CompletedLinkCurrent rechecks a completed-task agent link.
func CompletedLinkCurrent(rows map[string]*Todo, active map[[2]string]string, link AgentLink) bool {
	row := rows[link.todoID]
	if _, open := active[[2]string{link.machineID, link.sessionID}]; open ||
		row == nil || row.Origin == "" || row.DoneAt == nil ||
		!idleclose.SameTaskCompletion(*row.DoneAt, link.doneAt) {
		return false
	}
	return slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool { return link.names(agent) && agent.Active() })
}

// supersededLink says whether agent, a link of row, was let go of for a later agent of row and has not been linked
// anywhere since.
func supersededLink(rows map[string]*Todo, active map[[2]string]string, row *Todo, agent TodoAgent) bool {
	if agent.ReleasedAt == nil || agent.DismissedAt != nil || agent.Source == SourceReview || agent.SessionID == "" {
		return false
	}
	key := [2]string{agent.MachineID, agent.SessionID}
	if _, open := active[key]; open {
		return false
	}
	released := agent.ReleasedAt.Truncate(time.Microsecond)
	successor := false
	for _, other := range row.Agents {
		if other.MachineID == agent.MachineID && other.SessionID == agent.SessionID {
			continue
		}
		if other.Source != SourceReview && !other.LinkedAt.Truncate(time.Microsecond).Before(released) {
			successor = true
			break
		}
	}
	if !successor {
		return false
	}
	linked := agent.LinkedAt.Truncate(time.Microsecond)
	for id, otherRow := range rows {
		if id == row.ID || otherRow == nil {
			continue
		}
		for _, other := range otherRow.Agents {
			if other.MachineID == agent.MachineID && other.SessionID == agent.SessionID &&
				!other.LinkedAt.Truncate(time.Microsecond).Before(linked) {
				return false // another task took it after this one
			}
		}
	}
	return true
}

// DoneSupersededAgents returns superseded links on completed tasks.
func DoneSupersededAgents(rows map[string]*Todo, active map[[2]string]string) []AgentLink {
	var out []AgentLink
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt == nil {
			continue
		}
		for _, agent := range row.Agents {
			if supersededLink(rows, active, row, agent) {
				out = append(out, NewAgentLink(row.ID, agent.MachineID, agent.SessionID, *row.DoneAt))
			}
		}
	}
	return out
}

// SupersededLinkCurrent rechecks a superseded link after external session activity.
func SupersededLinkCurrent(rows map[string]*Todo, active map[[2]string]string, link AgentLink) bool {
	row := rows[link.todoID]
	if row == nil || row.Origin == "" || row.DoneAt == nil ||
		!idleclose.SameTaskCompletion(*row.DoneAt, link.doneAt) {
		return false
	}
	for _, agent := range row.Agents {
		if link.names(agent) {
			return supersededLink(rows, active, row, agent)
		}
	}
	return false
}

// OpenSpawnedAgents returns the active source=spawned links of open tasks.
func OpenSpawnedAgents(rows map[string]*Todo) []AgentLink {
	var out []AgentLink
	for _, row := range rows {
		if row == nil || row.Origin == "" || row.DoneAt != nil {
			continue
		}
		for _, agent := range row.Agents {
			if agent.Source == sourceSpawned && agent.Active() {
				out = append(out, NewAgentLink(row.ID, agent.MachineID, agent.SessionID, time.Time{}))
			}
		}
	}
	return out
}

// SpawnedAgentEligible rechecks an open spawned link.
func SpawnedAgentEligible(rows map[string]*Todo, link AgentLink) bool {
	row := rows[link.todoID]
	if row == nil || row.Origin == "" || row.DoneAt != nil {
		return false
	}
	return slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
		return link.names(agent) && agent.Source == sourceSpawned && agent.Active()
	})
}

// WaitsAfter reports whether target is reachable through After edges.
func WaitsAfter(rows map[string]*Todo, todoID string, initialAfter []string, targetID string) bool {
	queue := cleanIDs(initialAfter)
	if todoID != "" {
		if row := rows[todoID]; row != nil {
			queue = cleanIDs(slices.Concat(queue, row.After))
		}
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if id == targetID {
			return true
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if row := rows[id]; row != nil {
			queue = append(queue, row.After...)
		}
	}
	return false
}

// cleanIDs is ids trimmed, without empty ones or repeats, in their order; never nil.
func cleanIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// StoppedHolders returns the active links that hold a folder on machine and whose listed session is stopped or
// archived.
func StoppedHolders(rows map[string]*Todo, machine string, sessions []proto.Session) []TodoAgent {
	var out []TodoAgent
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() {
			continue
		}
		for _, agent := range row.Agents {
			if agent.MachineID != machine || agent.Cwd == "" || !agent.Active() || agent.StartError != "" {
				continue
			}
			listed, live := false, false
			for _, session := range sessions {
				if proto.SessionNamesID(session, agent.SessionID) {
					listed = true
					live = live || !(session.Archived || outboundonce.StoppedAgent(session) ||
						session.Status == proto.StatusOffline || session.Status == proto.StatusInterrupted)
				}
			}
			if listed && !live {
				out = append(out, agent)
			}
		}
	}
	return out
}

// ReleasedFromTasks reports whether a task explicitly released the session, with the open to-dos whose full role
// pipeline can still hold it. A pipeline summary that holds it now answers false at once.
func ReleasedFromTasks(rows map[string]*Todo, machine string, sessionIDs []string, sameMachine func(string, string) bool) (openIDs []string, released bool) {
	for _, row := range rows {
		if row == nil {
			continue
		}
		if row.DoneAt == nil {
			if RolePipelineSummaryHoldsSession(row.RolePipeline, machine, sessionIDs, sameMachine) {
				return nil, false
			}
			openIDs = append(openIDs, row.ID)
		}
		for _, agent := range row.Agents {
			if agent.DismissedAt == nil && agent.ReleasedAt != nil &&
				sameMachine(agent.MachineID, machine) && slices.Contains(sessionIDs, agent.SessionID) {
				released = true
			}
		}
	}
	return openIDs, released
}

// RolePipelineSummaryHoldsSession reports whether a role pipeline summary holds a session.
func RolePipelineSummaryHoldsSession(pipeline *assistantwire.RolePipelineSummary, machine string, ids []string, same func(string, string) bool) bool {
	if pipeline == nil || pipeline.State == assistantwire.RolePipelineCompleted || pipeline.State == assistantwire.RolePipelineCancelled {
		return false
	}
	handler := pipeline.Handler
	if handler != nil && handler.Kind == assistantwire.RolePipelineHandlerKindStageAgent &&
		same(handler.MachineID, machine) && slices.Contains(ids, handler.SessionID) {
		return true
	}
	return false
}

// SessionProtection evaluates idle-close protection facts.
func SessionProtection(rows map[string]*Todo, active map[[2]string]string, machine string, sessionIDs []string, excludeID string, sameMachine func(string, string) bool) idleclose.TaskProtection {
	activeIDs, missingActive := map[string]bool{}, false
	for key, activeID := range active {
		if activeID != "" && activeID != excludeID && sameMachine(key[0], machine) && slices.Contains(sessionIDs, key[1]) {
			activeIDs[activeID] = true
			missingActive = missingActive || rows[activeID] == nil
		}
	}
	facts := make([]idleclose.TodoGateFact, 0)
	for id, row := range rows {
		if row == nil || row.DoneAt != nil || id == excludeID {
			continue
		}
		if !activeIDs[id] && !slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() && sameMachine(agent.MachineID, machine) && slices.Contains(sessionIDs, agent.SessionID)
		}) {
			continue
		}
		facts = append(facts, idleclose.NewTodoGateFact(row.UpdatedAt, OrphanWaitsOnDecision(*row),
			row.Supervision.StateOf(*row) == ReviewUserCheck))
	}
	return idleclose.EvaluateTodoGateProtection(facts, missingActive)
}

// OrphanInputs returns, for each open parent whose workers are all accepted, one key per worker and completion
// ("<id>@<done at>"), and the open rows an orphan check looks at.
func OrphanInputs(rows map[string]*Todo) (accepted map[string][]string, open []Todo) {
	accepted, incomplete := map[string][]string{}, map[string]bool{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		parent := row.PartOf
		if parent == "" {
			for _, agent := range row.Agents {
				if agent.Source == sourceWorker && agent.Via != "" {
					parent = agent.Via
					break
				}
			}
		}
		if parent == "" || rows[parent] == nil || rows[parent].DoneAt != nil {
			continue
		}
		if row.DoneAt == nil || row.StartError != "" || row.Supervision.StateOf(*row) != ReviewAccepted {
			incomplete[parent] = true
		} else {
			accepted[parent] = append(accepted[parent], row.ID+"@"+row.DoneAt.UTC().Format(time.RFC3339Nano))
		}
	}
	maps.DeleteFunc(accepted, func(parent string, _ []string) bool { return incomplete[parent] })
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && (len(row.Agents) > 0 || row.Origin != "") {
			open = append(open, CopyTodo(row))
		}
	}
	return accepted, open
}

// OrphanWaitsOnDecision says whether supervised task row waits on purpose, for its review or for the owner, so that
// nobody is meant to work on it and an agent it no longer has is no orphan. The owner's check is not such a wait for
// its agents: a worker gone during it is still an orphan, so the supervisor hears of it and can review findings that
// went stale meanwhile (#15578).
func OrphanWaitsOnDecision(row Todo) bool {
	switch row.Supervision.StateOf(row) {
	case ReviewPending, ReviewNeedsUser, ReviewParked, "timed_out", "timeout_closing":
		return true
	}
	return false
}
