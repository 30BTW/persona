package book

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	sourceLeader  = "leader"
	sourceWorker  = "worker"
	sourceSpawned = "spawned"
)

// OpenSupervisedTask reports whether row is an open supervised task that holds its Agents.
func OpenSupervisedTask(row *Todo) bool {
	return row != nil && row.CancelledAt == nil && !row.ClosedForGood() &&
		row.Supervision != nil && row.Supervision.Supervisor != ""
}

// TodoIndexSnapshot builds the index snapshot from the live row map while the caller holds the book lock.
func TodoIndexSnapshot(rows map[string]*Todo) fleetinventory.TodoIndexSnapshot {
	var b fleetinventory.TodoIndexBuilder
	for _, t := range rows {
		if t == nil {
			continue
		}
		openOrFailed := t.DoneAt == nil || t.StartError != ""
		b.AddTodo(t.ID, t.Origin, openOrFailed)
		for _, a := range t.Agents {
			b.AddAgent(t.ID, a.MachineID, a.SessionID, a.Source == SourceReview, a.Source == sourceLeader, !openOrFailed)
		}
	}
	return b.Build()
}

// FollowerLinks returns the active Agents of open supervised tasks by the machine id each was linked with. Resolving a
// machine's alias can read the store, so the caller does that once the lock is released.
func FollowerLinks(rows map[string]*Todo, indexedIDs []string, useIndex bool) [][2]string {
	var agents [][2]string
	add := func(t *Todo) {
		if !OpenSupervisedTask(t) {
			return
		}
		for _, a := range t.Agents {
			if a.Active() {
				agents = append(agents, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	if useIndex {
		for _, id := range indexedIDs {
			add(rows[id])
		}
	} else {
		for _, t := range rows {
			add(t)
		}
	}
	return agents
}

// LeaderProjects tallies the project each supervisor's tasks are filed under.
func LeaderProjects(rows map[string]*Todo) map[string]string {
	return convpins.TallyLeaderProjects(func(add func(string, string, time.Time)) {
		for _, t := range rows {
			if t != nil && t.Supervision != nil {
				add(t.Supervision.Supervisor, t.Project, t.CreatedAt)
			}
		}
	})
}

// SpaceRoots builds the task-space placement index from all rows.
func SpaceRoots(rows map[string]*Todo, machine, only string) *fleetinventory.TaskSpaceRoots {
	roots := fleetinventory.NewTaskSpaceRoots(machine, only)
	for _, todo := range rows {
		if todo == nil {
			continue
		}
		for _, agent := range todo.Agents {
			if agent.Active() {
				roots.Record(agent.MachineID, agent.SessionID, agent.Source, todo.ID, agent.Via, todo.DoneAt != nil)
			}
		}
	}
	return roots
}

// SpaceAgents returns the active agents under root by the machine id each was linked with: its leader and the workers
// started through it.
func SpaceAgents(rows map[string]*Todo, root string) [][2]string {
	var out [][2]string
	for _, todo := range rows {
		if todo == nil {
			continue
		}
		for _, agent := range todo.Agents {
			belongs := agent.Source == sourceLeader && todo.ID == root ||
				agent.Source == sourceWorker && agent.Via == root
			if belongs && agent.Active() {
				out = append(out, [2]string{agent.MachineID, agent.SessionID})
			}
		}
	}
	return out
}

// SpaceBusy reports whether agents (SpaceAgents) or the supplied workspace sessions are still active. stoppedAt is when
// each agent the caller saw stopped did so: a row with newer activity is a resumed agent.
func SpaceBusy(agents [][2]string, workspace string, lists map[string][]proto.Session, stoppedAt map[[2]string]time.Time, canonical func(string) string) bool {
	rowByKey := map[[2]string]proto.Session{}
	for machine, sessions := range lists {
		for _, row := range sessions {
			rowByKey[[2]string{machine, row.SessionID}] = row
		}
	}
	retired := map[[2]string]bool{}
	for _, agent := range agents {
		key := [2]string{canonical(agent[0]), agent[1]}
		if _, listed := lists[key[0]]; !listed {
			return true
		}
		row, ok := rowByKey[key]
		stopped := stoppedAt[key]
		if ok && row.PaneID != "" && row.Status != proto.StatusOffline && (stopped.IsZero() || row.UpdatedAt.After(stopped)) {
			return true
		}
		retired[key] = true
	}
	for key, row := range rowByKey {
		if workspace != "" && row.WorkspaceID == workspace && row.PaneID != "" &&
			row.Status != proto.StatusOffline && !retired[key] {
			return true
		}
	}
	return false
}

// AfterCycleReachable reports whether the supplied todo's After edges can reach a cycle in rows.
func AfterCycleReachable(rows map[string]*Todo, todo Todo) bool {
	visiting := map[string]bool{todo.ID: true}
	visited := make(map[string]bool)
	var walk func(string) bool
	walk = func(id string) bool {
		if visiting[id] {
			return true
		}
		node := rows[id]
		if visited[id] || node == nil {
			return false
		}
		visiting[id] = true
		if slices.ContainsFunc(node.After, walk) {
			return true
		}
		delete(visiting, id)
		visited[id] = true
		return false
	}
	return slices.ContainsFunc(todo.After, walk)
}

// OpenSupervisorIDs returns supervisors of open supervised rows.
func OpenSupervisorIDs(rows map[string]*Todo) []string {
	out := make([]string, 0)
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && row.Supervision != nil && row.Supervision.Supervisor != "" {
			out = append(out, row.Supervision.Supervisor)
		}
	}
	return out
}

// SupervisorGroups copies open supervised rows grouped by supervisor.
func SupervisorGroups(rows map[string]*Todo, supervisors map[string]bool) map[string][]Todo {
	out := make(map[string][]Todo, len(supervisors))
	for id := range supervisors {
		out[id] = nil
	}
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Supervision == nil {
			continue
		}
		id := row.Supervision.Supervisor
		if supervisors[id] {
			out[id] = append(out[id], CopyTodo(row))
		}
	}
	return out
}

// UniqueLeaderSupervisor finds the unambiguous leader conversation for a leader agent reference.
func UniqueLeaderSupervisor(rows map[string]*Todo, machine, session string) (string, bool) {
	candidate := ""
	for _, lead := range rows {
		if lead == nil {
			continue
		}
		for _, agent := range lead.Agents {
			if agent.MachineID != machine || agent.SessionID != session || agent.Source != sourceLeader {
				continue
			}
			if lead.Supervision == nil || lead.Supervision.Supervisor == "" {
				continue
			}
			supervisor := lead.Supervision.Supervisor
			if _, _, ref := parseLeaderRef(supervisor); ref {
				return "", false
			}
			if candidate != "" && candidate != supervisor {
				return "", false
			}
			candidate = supervisor
		}
	}
	return candidate, candidate != ""
}

// DirectionTreeRows returns the tree's open/failed closure or every row when the index is unavailable. aliases is the
// canonical id of each leader's machine. When a row names a machine it lacks, only those machines are returned: the
// caller resolves them outside the lock and asks again.
func DirectionTreeRows(rows map[string]*Todo, children map[string]map[string]struct{}, byWork, closedBy map[string]map[string]struct{}, snap fleetinventory.TodoIndexSnapshot, useIndex bool, aliases map[string]string) (found []Todo, unresolved []string) {
	selected := map[string]bool(nil)
	if useIndex {
		selected = fleetinventory.ExpandDirectionTreeIDs(snap.OpenOrFailedIDs(), func(id string, add func(string)) {
			row := rows[id]
			if row == nil {
				return
			}
			if row.PartOf != "" && rows[row.PartOf] != nil {
				add(row.PartOf)
			}
			for child := range children[id] {
				add(child)
			}
			if row.Supervision != nil {
				if machine, session, ok := parseLeaderRef(row.Supervision.Supervisor); ok {
					if canonical, known := aliases[machine]; !known {
						unresolved = append(unresolved, machine)
					} else {
						for _, leaderID := range snap.LeaderTodos(canonical, session) {
							add(leaderID)
						}
					}
				}
			}
			if row.StartError != "" && !row.Cancelled() {
				visitRelated(rows, byWork, closedBy, row, func(rel *Todo) { add(rel.ID) })
			}
			if HasParkInteractionLink(row.Supervision) {
				for _, agent := range row.Agents {
					if agent.DismissedAt == nil && agent.StartError == "" {
						for _, closedID := range snap.ClosedTodosForSession(agent.SessionID) {
							add(closedID)
						}
					}
				}
			}
		})
	}
	if len(unresolved) != 0 {
		return nil, unresolved
	}
	for id, row := range rows {
		if row == nil || (selected != nil && !selected[id]) {
			continue
		}
		found = append(found, CopyTodo(row))
	}
	slices.SortFunc(found, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	return found, nil
}

// ClosedDirectionRows expands closed session ids through leader links and returns their rows; aliases and unresolved
// are as for DirectionTreeRows.
func ClosedDirectionRows(rows map[string]*Todo, snap fleetinventory.TodoIndexSnapshot, initial map[string]bool, aliases map[string]string) (found []Todo, unresolved []string) {
	expanded := fleetinventory.ExpandDirectionTreeIDs(slices.Collect(maps.Keys(initial)), func(id string, add func(string)) {
		row := rows[id]
		if row == nil || row.Supervision == nil {
			return
		}
		if machine, session, ok := parseLeaderRef(row.Supervision.Supervisor); ok {
			canonical, known := aliases[machine]
			if !known {
				unresolved = append(unresolved, machine)
				return
			}
			for _, leaderID := range snap.LeaderTodos(canonical, session) {
				add(leaderID)
			}
		}
	})
	if len(unresolved) != 0 {
		return nil, unresolved
	}
	for id := range expanded {
		if row := rows[id]; row != nil {
			found = append(found, CopyTodo(row))
		}
	}
	return found, nil
}

func parseLeaderRef(ref string) (machine, session string, ok bool) {
	machine, session, found := strings.Cut(ref, "/")
	return machine, session, found && machine != "" && session != ""
}

// HasParkInteractionLink reports whether supervision is parked on an external interaction.
func HasParkInteractionLink(v *Supervision) bool {
	return v != nil && v.State == ReviewParked && v.Parked != nil && v.Parked.Evidence != nil &&
		v.Parked.Evidence.Kind == ParkExternalEvent && v.Parked.Evidence.InteractionID != ""
}
