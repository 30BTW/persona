package sidebar

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// treeStateOrder is the order a direction lists its tasks: needs_you, review, stuck, working, waiting, planned.
var treeStateOrder = []string{"needs_you", "review", "stuck", "working", "waiting", "planned"}

// directionTree is GET /api/v1/assistant/directions/tree.
type directionTree struct {
	Directions       []treeDirection                  `json:"directions"`
	Conversations    []treeDirection                  `json:"conversations,omitempty"`
	SpaceSupervisors []wire.SpaceSupervisorProjection `json:"space_supervisors,omitempty"`
}

// treeDirection is one direction, an ordinary conversation, or the secretary group (Secretary; ID the main
// conversation's, Name "").
type treeDirection struct {
	ID        string                          `json:"id"`
	Name      string                          `json:"name"`
	Secretary bool                            `json:"secretary,omitempty"`
	External  bool                            `json:"external,omitempty"`
	MachineID string                          `json:"machine_id,omitempty"`
	SessionID string                          `json:"session_id,omitempty"`
	Counts    wire.SupervisorProjectionCounts `json:"counts"`
	Running   bool                            `json:"running"` // sent false too, so a client tells a hub without it (it reads counts.working then)
	Tasks     []treeTask                      `json:"tasks"`
	// Deferred are the open owner decisions held for the briefing (Can wait): listed, never counted in Needs you
	// (U8 listed-not-counted). Absent when none; an older hub omits both this and counts.can_wait.
	Deferred []deferredTask     `json:"deferred_tasks,omitempty"`
	Sessions []directionSession `json:"sessions,omitempty"`
}

// deferredTask is one open owner decision held for the briefing (Can wait) as the tree lists it: enough for a
// client's low-emphasis badge tooltip, without adding a state to the closed treeTask state set older clients read.
type deferredTask struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Last  time.Time `json:"-"`
}

// treeTask is one open task of a direction.
type treeTask struct {
	ID          string                     `json:"id"`
	Title       string                     `json:"title"`
	State       string                     `json:"state"`
	Reason      assistantwire.TodoReason   `json:"reason,omitempty"`
	WaitKind    assistantwire.TodoWaitKind `json:"wait_kind,omitempty"`
	Agents      []treeAgent                `json:"agents"`
	Responsible *db.TodoResponsible        `json:"responsible,omitempty"`
	Last        time.Time                  `json:"-"` // its latest activity (the SOP's), for the order
}

// treeAgent is one Agent of a task, or one under another Agent: State is the session's state as the apps get it on
// its row ("" when the session was not found).
type treeAgent struct {
	MachineID string      `json:"machine_id"`
	SessionID string      `json:"session_id"`
	Title     string      `json:"title"`
	Agent     string      `json:"agent"`
	State     string      `json:"state"`
	Children  []treeAgent `json:"children,omitempty"`
}

// directionSession is one owner-filed or leader-opened session. State is its own state when its computer is connected
// and lists it, else one of the standings.
type directionSession struct {
	MachineID string     `json:"machine_id"`
	SessionID string     `json:"session_id"`
	Title     string     `json:"title"`
	Agent     string     `json:"agent,omitempty"`
	Assistant bool       `json:"assistant,omitempty"`
	Source    string     `json:"source"`
	At        *time.Time `json:"at"`
	State     string     `json:"state"`
}

// LegacyProjection maps the tree to the pinned-directions + secretary shape from the same build.
func (tree directionTree) LegacyProjection() directionTree {
	out := DirectionTree{Directions: slices.Clone(tree.Directions), SpaceSupervisors: tree.SpaceSupervisors}
	for i := range out.Directions {
		d := &out.Directions[i]
		if d.Secretary {
			d.Sessions = nil
			if len(tree.Conversations) > 0 {
				d.Tasks = slices.Clone(d.Tasks)
				d.Deferred = slices.Clone(d.Deferred)
				for _, chat := range tree.Conversations {
					d.Tasks = append(d.Tasks, chat.Tasks...)
					for _, task := range chat.Tasks {
						supervisionstore.AddTreeCount(&d.Counts, task.State)
					}
					d.Counts.UserCheck += chat.Counts.UserCheck
					d.Counts.CanWait += chat.Counts.CanWait
					d.Deferred = append(d.Deferred, chat.Deferred...)
				}
				d.SortTasks()
				d.SortDeferred()
			}
		} else {
			d.Sessions = slices.Clone(d.Sessions)
			for j := range d.Sessions {
				d.Sessions[j].Agent = ""
				d.Sessions[j].Assistant = false
			}
		}
		d.Running = slices.ContainsFunc(d.Tasks, func(t treeTask) bool { return TreeRunning(t.Agents) })
	}
	return out
}

// SortTasks orders a direction's tasks needs_you, review, stuck, working, waiting, planned; within a state the newest
// activity first, then id.
func (d *treeDirection) SortTasks() {
	slices.SortStableFunc(d.Tasks, func(a, b treeTask) int {
		return cmp.Or(cmp.Compare(slices.Index(treeStateOrder, a.State), slices.Index(treeStateOrder, b.State)),
			b.Last.Compare(a.Last), cmp.Compare(a.ID, b.ID))
	})
}

// SortDeferred dedupes deferred tasks by id and orders them newest activity first, then id.
func (d *treeDirection) SortDeferred() {
	d.Deferred = SortDeferred(d.Deferred)
}

// SortDeferred dedupes deferred tasks by id and orders them newest activity first, then id.
func SortDeferred(tasks []deferredTask) []deferredTask {
	if len(tasks) < 2 {
		return tasks
	}
	seen := make(map[string]bool, len(tasks))
	unique := tasks[:0]
	for _, td := range tasks {
		if td.ID == "" || seen[td.ID] {
			continue
		}
		seen[td.ID] = true
		unique = append(unique, td)
	}
	slices.SortStableFunc(unique, func(a, b deferredTask) int {
		return cmp.Or(b.Last.Compare(a.Last), cmp.Compare(a.ID, b.ID))
	})
	return unique
}

// SetSessions sets a direction's sessions and marks it running when a session is working.
func (d *treeDirection) SetSessions(sessions []directionSession) {
	d.Sessions = sessions
	d.Running = d.Running || slices.ContainsFunc(sessions, func(s directionSession) bool { return s.State == proto.StateWorking })
}

// TreeRunning reports whether one of these Agents, or one under them, is at work (its session working as its row shows it).
func TreeRunning(agents []treeAgent) bool {
	return AnyTreeNode(agents, func(a treeAgent) []treeAgent { return a.Children }, func(a treeAgent) bool { return a.State == proto.StateWorking })
}

// VisitTreeRows reports whether any row, session, task or deferred task is hidden.
func VisitTreeRows(rows []treeDirection, hiddenTasks map[string]bool, fn func(string) bool) bool {
	for _, row := range rows {
		if fn(row.ID) || slices.ContainsFunc(row.Sessions, func(s directionSession) bool { return fn(s.SessionID) }) {
			return true
		}
		if slices.ContainsFunc(row.Deferred, func(d deferredTask) bool { return hiddenTasks[d.ID] || fn(d.ID) }) {
			return true
		}
		for _, task := range row.Tasks {
			if hiddenTasks[task.ID] || AnyTreeNode(task.Agents, func(a treeAgent) []treeAgent { return a.Children }, func(a treeAgent) bool { return fn(a.SessionID) }) {
				return true
			}
		}
	}
	return false
}

// Exported aliases for the direction tree wire shapes.
type DirectionTree = directionTree
type TreeDirection = treeDirection
type DeferredTask = deferredTask
type TreeTask = treeTask
type TreeAgent = treeAgent
type DirectionSession = directionSession
