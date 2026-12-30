package book

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
)

// DispatchCandidates returns open reusable rows owned by self, excluding a plan and cancelled/failed rows.
func DispatchCandidates(rows map[string]*Todo, self, excludePlanID string) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.Cancelled() || row.FailedStart() ||
			(excludePlanID != "" && row.PlanID == excludePlanID) {
			continue
		}
		if row.Origin == self || (row.Supervision != nil && row.Supervision.Supervisor == self) {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

// DuplicateTodo is a to-do as package duphints reads it.
func DuplicateTodo(row *Todo) duphints.Todo {
	agents := make([]duphints.Agent, 0, len(row.Agents))
	for _, agent := range row.Agents {
		agents = append(agents, duphints.NewAgent(agent.MachineID, agent.SessionID, agent.Cwd, agent.Active()))
	}
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	if supervisor == "" {
		supervisor = row.Origin
	}
	return duphints.NewTodo(row.ID, row.Title, row.Notes, row.PRURL, supervisor, row.DoneAt != nil, agents...)
}

// MachineDuplicates returns open non-cancelled rows with an active agent on machine.
func MachineDuplicates(rows map[string]*Todo, machine string) []duphints.Todo {
	out := make([]duphints.Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() {
			continue
		}
		if slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
			return agent.Active() && agent.MachineID == machine
		}) {
			out = append(out, DuplicateTodo(row))
		}
	}
	return out
}

// OpenDuplicates returns open rows except the tasks named in own.
func OpenDuplicates(rows map[string]*Todo, own map[string]bool) []duphints.Todo {
	out := make([]duphints.Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || own[row.ID] {
			continue
		}
		out = append(out, DuplicateTodo(row))
	}
	return out
}

// ReuseCandidate is an active agent session on a row the caller opened or supervises.
type ReuseCandidate struct {
	todoID, todoTitle, machineID, sessionID, cwd string
}

func (c ReuseCandidate) TodoID() string    { return c.todoID }
func (c ReuseCandidate) TodoTitle() string { return c.todoTitle }
func (c ReuseCandidate) MachineID() string { return c.machineID }
func (c ReuseCandidate) SessionID() string { return c.sessionID }
func (c ReuseCandidate) Cwd() string       { return c.cwd }

// ReuseCandidates returns the active agents of open rows self opened or supervises, each session once: those whose
// working directory overlaps cwd, or all of them when cwd is "".
func ReuseCandidates(rows map[string]*Todo, self, cwd string) []ReuseCandidate {
	var out []ReuseCandidate
	seen := map[string]bool{}
	for _, row := range rows {
		if row == nil || row.DoneAt != nil ||
			(row.Origin != self && (row.Supervision == nil || row.Supervision.Supervisor != self)) {
			continue
		}
		for _, agent := range row.Agents {
			if !agent.Active() || cwd != "" && !dispatchmatch.DirsOverlap(agent.Cwd, cwd) {
				continue
			}
			key := agent.MachineID + "/" + agent.SessionID
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ReuseCandidate{row.ID, row.Title, agent.MachineID, agent.SessionID, agent.Cwd})
		}
	}
	return out
}

// SessionTodoID returns the to-do bound to exactly machine/session. Without one, elsewhere is the to-do bound to that
// session under each other machine id, one of which may be an alias of machine.
func SessionTodoID(active map[[2]string]string, machine, session string) (id string, elsewhere map[string]string) {
	if id := active[[2]string{machine, session}]; id != "" {
		return id, nil
	}
	elsewhere = map[string]string{}
	for key, id := range active {
		if key[1] == session {
			elsewhere[key[0]] = id
		}
	}
	return "", elsewhere
}

// RequestGateIndex answers whether a deleted root still owns a request gate.
type RequestGateIndex interface {
	Gate(rootID string) bool
}

// HasRequestGate reports whether request rootID, kept or deleted, wants its pieces' prerequisites accepted.
func HasRequestGate(rows map[string]*Todo, deleted RequestGateIndex, rootID string) bool {
	root := rows[rootID]
	return root != nil && root.RequireAcceptedAfter || root == nil && deleted.Gate(rootID)
}

// PlanRequestGate resolves the request root for a task's current or proposed edges.
func PlanRequestGate(rows map[string]*Todo, deleted RequestGateIndex, todoID, reuseTodo, partOf string, after []string) string {
	var root string
	var currentAfter []string
	if todoID := firstNonEmpty(todoID, reuseTodo); todoID != "" {
		if row := rows[todoID]; row != nil {
			if len(row.After) != 0 && HasRequestGate(rows, deleted, row.PartOf) {
				return row.PartOf
			}
			root, currentAfter = row.PartOf, row.After
		}
	}
	if partOf != "" {
		if partOf != root {
			currentAfter = nil
		}
		root = partOf
	}
	if len(after) != 0 {
		currentAfter = after
	}
	if len(currentAfter) != 0 && HasRequestGate(rows, deleted, root) {
		return root
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
