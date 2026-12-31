package record

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// The queries are what other code reads of the records: copies, made under mu and used without it. n.mu may be held.

// Get is session id's record, with whether it has one.
func (s *Store) Get(id string) (View, bool) {
	if s == nil {
		return View{}, false
	}
	v, ok := s.readRow(id)
	return View{id: id, row: v}, ok
}

// ResumeRead returns the view of a record together with the stored pick a resume settles.
func (s *Store) ResumeRead(id string) (View, PickClaim, bool) {
	if s == nil {
		return View{}, PickClaim{}, false
	}
	v, ok := s.readRow(id)
	return View{id: id, row: v}, PickClaim{pick: v.model.pendingModel}, ok
}

// PersonaStart is Get for a session Persona started.
func (s *Store) PersonaStart(id string) (View, bool) {
	v, ok := s.Get(id)
	if ok && v.row.launch.launcher == "" && (s.observed(id) || v.row.launch.externalResume) {
		return View{}, false // a manually discovered waiting/Cursor pane row or external stopped mode pick
	}
	return v, ok
}

// LaunchOrigin says whether Persona started session id, when that is known.
func (s *Store) LaunchOrigin(id string) (owned, known bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.olderStarts[id] {
		return true, true
	}
	if v, ok := s.rows[id]; ok && (v.launch.launcher != "" || !s.observed(id)) {
		return !v.launch.externalResume, true
	}
	if alias := s.startAliases[id]; alias != "" {
		if v, ok := s.rows[alias]; ok {
			return !v.launch.externalResume, true
		}
	}
	return false, false
}

// OwnsLaunch says that Persona is known to have started session id.
func (s *Store) OwnsLaunch(id string) bool {
	owned, _ := s.LaunchOrigin(id)
	return owned
}

// selectIDs are the sessions whose record ok takes, in no order.
func (s *Store) selectIDs(ok func(v *row) bool) (ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, v := range s.rows {
		if ok(&v) {
			ids = append(ids, id)
		}
	}
	return ids
}

// lowestID is the first session by id whose record ok takes.
func (s *Store) lowestID(ok func(v *row) bool) (string, bool) {
	ids := s.selectIDs(ok)
	if len(ids) == 0 {
		return "", false
	}
	return slices.Min(ids), true
}

// ByStartOp finds the session started with opID, if any (#10674).
func (s *Store) ByStartOp(opID string) (string, View, bool) {
	if s == nil || opID == "" {
		return "", View{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found, at := "", false
	for id, v := range s.rows {
		if v.launch.startOpID == opID && (!at || id < found) {
			found, at = id, true
		}
	}
	if !at {
		return "", View{}, false
	}
	return found, View{id: found, row: s.rows[found]}, true
}

// BySegmentOperation finds the session prepared by operation, if any.
func (s *Store) BySegmentOperation(operation string) (string, bool) {
	return s.lowestID(func(v *row) bool { return v.segment.segmentOperation == operation })
}

// SessionIDs are the sessions with a record.
func (s *Store) SessionIDs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.rows))
}

// QueuedModelIDs are the sessions a model pick waits for.
func (s *Store) QueuedModelIDs() []string {
	return s.selectIDs(func(v *row) bool { return v.model.pendingModel != nil })
}

// CompactingIDs are the sessions whose compaction runs.
func (s *Store) CompactingIDs() []string {
	if s == nil {
		return nil
	}
	return s.selectIDs(func(v *row) bool { return v.compact.compaction.Running() })
}

// OwnsTaskSpace: a session of task was started in workspace id of this computer's own herdr.
func (s *Store) OwnsTaskSpace(task, id string) bool {
	return len(s.selectIDs(func(v *row) bool {
		return v.lineage.workspaceHost == "" && v.lineage.taskID == task && v.lineage.workspaceID == id
	})) > 0
}

// HostedTaskSpace is the panes of task's sessions in a workspace of the terminal host on, and the sessions in the
// terminals it opened.
func (s *Store) HostedTaskSpace(on, task, workspace string) (members map[string]bool, targets map[string]View) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members, targets = map[string]bool{}, map[string]View{}
	for id, v := range s.rows {
		if v.lineage.workspaceHost != on || v.lineage.taskID != task || v.lineage.workspaceID != workspace {
			continue
		}
		pane := v.pane.pane
		members[pane] = true
		if o := v.pane.orcaTerminal; o != nil && string(o.TaskID) == task && o.Workspace == workspace && o.Pane == pane {
			targets[id] = View{id: id, row: v}
		}
	}
	return members, targets
}

// ConfigDirs are the Claude config directories named by the records, one for each that names one.
func (s *Store) ConfigDirs() (dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.rows {
		if dir := s.rows[id].launch.configDir; dir != "" && dir != "default" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// MainRuntimeCwds are the directories of the main conversations a runtime runs.
func (s *Store) MainRuntimeCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.rows {
		if v.send.isMain && v.send.runtimeAssistant && v.send.origin != OriginInbox && v.access.guest == nil && !v.segment.segmentRetired {
			cwds[id] = v.launch.cwd
		}
	}
	return cwds
}

// CodexAssistantCwds are the directories ("" for one still to be found) of what may be the assistant's Codex sessions.
func (s *Store) CodexAssistantCwds() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cwds := map[string]string{}
	for id, v := range s.rows {
		if nodeclient.ValidSessionID(id) && (v.launch.cwd != "" || v.canRestoreCodexAssistant()) {
			cwds[id] = v.launch.cwd
		}
	}
	return cwds
}

// InterruptedWork is the directory and tasks of the sessions with background tasks, and who has messages a rewind took back.
func (s *Store) InterruptedWork() (lost map[string]recordwire.LostTasks, held []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lost = map[string]recordwire.LostTasks{}
	for id, v := range s.rows {
		if len(v.segment.tasks) > 0 {
			lost[id] = recordwire.LostTasks{Cwd: v.launch.cwd, Tasks: slices.Clone(v.segment.tasks)}
		}
		if len(v.rewind.rewindHeld) > 0 {
			held = append(held, id)
		}
	}
	return lost, held
}

// ModelSessions is what model recovery reads of every session, nil without a store.
func (s *Store) ModelSessions() map[string]recordwire.ModelSession {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]recordwire.ModelSession, len(s.rows))
	for id, v := range s.rows {
		out[id] = recordwire.ModelSession{Launcher: v.launch.launcher, Main: v.send.isMain, FollowsSetting: v.send.followsSetting,
			FromRecovery: v.model.modelFromRecovery, Recovery: CloneDeep(v.model.modelRecovery)}
	}
	return out
}

// EngineHistories are the records that carry earlier stretches, by session id (nil when none does): one look for a
// whole session list (sessions.go).
func (s *Store) EngineHistories() map[string][]proto.EngineLeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string][]proto.EngineLeg
	for id, v := range s.rows {
		if len(v.model.engineHistory) == 0 {
			continue
		}
		if out == nil {
			out = map[string][]proto.EngineLeg{}
		}
		out[id] = CloneSlice(v.model.engineHistory)
	}
	return out
}

// SideLinks returns the side chats with the session each was opened from, or nil when there are none.
func (s *Store) SideLinks() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out map[string]string
	for id, v := range s.rows {
		if v.lineage.sideOf == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[id] = v.lineage.sideOf
	}
	return out
}

// StopStamp returns only the stop cause, version and existence from the record lock.
func (s *Store) StopStamp(id string) (cause proto.StopCause, at int64, found bool) {
	v, ok := s.readRow(id)
	return v.run.stopCause, v.run.stopCauseAt, ok
}

// Panes is the session each remembered pane was given to last, to bind it to again after a restart (herdr pane ids are not
// reused while the server lives). A record keeps the pane its session left, so several can name one: the last to start or
// to be seen running there has it.
func (s *Store) Panes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, v := range s.rows {
		cur := out[v.pane.pane]
		had := s.rows[cur]
		later := lastSeen(v.launch.startedAt, v.run.ranAt).Compare(lastSeen(had.launch.startedAt, had.run.ranAt))
		if v.pane.pane != "" && (cur == "" || cmp.Or(later, v.launch.startedAt.Compare(had.launch.startedAt), cmp.Compare(cur, id)) > 0) {
			out[v.pane.pane] = id
		}
	}
	return out
}

// Retained returns each record's frozen JSON encoding for update-inventory digesting, and whether the hub's copy is
// loading. The bytes are an independent copy.
func (s *Store) Retained() (map[string]json.RawMessage, bool, error) {
	s.mu.Lock()
	rows, loading := maps.Clone(s.rows), s.loading != nil
	s.mu.Unlock()
	records := make(map[string]json.RawMessage, len(rows))
	for id, v := range rows {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, loading, err
		}
		records[id] = raw
	}
	return records, loading, nil
}

// LegacyTodoCreationID keeps to-do auto-linking working on pre-upgrade records (agent_start stored the todo_ ID in
// the creation id) without leaking opaque sharing creation IDs onto proto.Session.Hierarchy.CreationID.
func LegacyTodoCreationID(id string) string {
	if strings.HasPrefix(id, "todo_") {
		return id
	}
	return ""
}
