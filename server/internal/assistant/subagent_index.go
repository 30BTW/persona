package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ensureLegacySubagentsLoaded merges durable provenance from dispatch records, the loaded
// to-dos and the legacy todo-agent table into the subagent index once.
func (s *Service) ensureLegacySubagentsLoaded(ctx context.Context) {
	idx := &s.fleet.subagents
	if idx.LegacyLoaded() {
		return
	}
	if s.store() == nil {
		idx.SetLegacyLoaded(true)
		return
	}
	type legacySubagent struct {
		machine, session                             string
		parentMachine, parentSession, taskID, origin string
	}
	var legacy []legacySubagent
	for _, dt := range s.dispatched(ctx) {
		if dt.FromSession == "" || dt.Session == "" {
			continue
		}
		legacy = append(legacy, legacySubagent{dt.Machine, dt.Session, dt.FromMachine, dt.FromSession, "", proto.SubagentOriginDispatch})
	}
	noteAgentSource := func(machine, session, source string) {
		if machine != "" && session != "" && (source == "assistant_start" || source == sourceSpawned || source == todobook.SourceReview || source == "dispatched") {
			legacy = append(legacy, legacySubagent{machine, session, "", "", "", source})
		}
	}
	addSpawned := func(machine, session, source, via string) {
		noteAgentSource(machine, session, source)
		if source != sourceSpawned || via == "" || machine == "" || session == "" {
			return
		}
		pm, ps, ok := strings.Cut(via, "/")
		if !ok || pm == "" || ps == "" {
			return
		}
		legacy = append(legacy, legacySubagent{machine, session, pm, ps, "", proto.SubagentOriginSpawned})
	}
	// Read legacy task_spawn parent links directly instead of calling ensureTodosLoaded:
	// decorateInventory runs on the session-list hot path (and under sentMu), so it must neither
	// run todo startup side effects (supervision backfills, session-list republishing) nor pull
	// ensureTodosLoaded into decorateInventory's static call-graph SCC (which causes escape
	// analysis to spill listedSession's single-row []proto.Session{row} onto the heap).
	todosOK := false
	s.todos.mu.RLock()
	todosLoaded := s.todos.loaded
	if todosLoaded {
		for _, td := range s.todos.todos {
			for _, a := range td.Agents {
				addSpawned(a.MachineID, a.SessionID, a.Source, a.Via)
			}
		}
		todosOK = true
	}
	s.todos.mu.RUnlock()
	if !todosLoaded {
		if st := s.todoDB(); st != nil {
			if alist, err := st.ListAllTodoAgents(ctx); err != nil {
				s.logf("subagent index: load legacy todo agents: %v", err)
			} else {
				for _, a := range alist {
					addSpawned(a.MachineID, a.SessionID, a.Source, a.Via)
				}
				todosOK = true
			}
		} else {
			s.todos.mu.RLock()
			for _, td := range s.todos.todos {
				for _, a := range td.Agents {
					addSpawned(a.MachineID, a.SessionID, a.Source, a.Via)
				}
			}
			s.todos.mu.RUnlock()
			todosOK = true
		}
	}
	for _, item := range legacy {
		idx.MergeLegacy(item.machine, item.session, item.parentMachine, item.parentSession, item.taskID, item.origin)
	}

	if todosOK {
		idx.SetLegacyLoaded(true)
	}
}

// ensureSubagentsChecked resolves durable A2A launch provenance for any unchecked target
// sessions on machine via an exact target-set query (no age or global row limit).
func (s *Service) ensureSubagentsChecked(ctx context.Context, machine string, sessions []string) {
	if machine == "" || len(sessions) == 0 {
		return
	}
	s.ensureLegacySubagentsLoaded(ctx)
	if s.store() == nil {
		return
	}
	st, err := s.a2aStore()
	if err != nil {
		return
	}
	missing := s.fleet.subagents.MissingChecked(machine, sessions)
	if len(missing) == 0 {
		return
	}
	rows, err := st.A2ALaunchesForTargets(ctx, machine, missing)
	if err != nil {
		s.logf("subagent index: load A2A launches for %s: %v", machine, err)
		return
	}
	s.applyLoadedA2ALaunches(machine, missing, rows)
}

func (s *Service) applyLoadedA2ALaunches(machine string, checked []string, rows []db.A2ARow) {
	seenTarget := map[string]bool{}
	for i := range rows {
		t, err := decodeA2A(&rows[i], nil)
		if err != nil || t == nil || t.Launch == nil || t.SourceSession == "" || t.TargetSession == "" {
			continue
		}
		if seenTarget[t.TargetSession] {
			continue // rows are newest first; keep the newest launch row per target
		}
		seenTarget[t.TargetSession] = true
		origin := proto.SubagentOriginA2A
		if t.Launch.Dispatch {
			origin = proto.SubagentOriginDispatch
		}
		s.fleet.subagents.Put(t.TargetMachine, t.TargetSession,
			t.SourceMachine, t.SourceSession, t.ID, origin)
	}
	s.fleet.subagents.MarkChecked(machine, checked)
}

// recordA2ASubagent records a newly created or resolved A2A/dispatch launch in the in-memory
// subagent index so decoration immediately tags the target session without waiting for a reload, and its custody
// record beside it (custody_ledger.go). A launch not started yet has no target session and records nothing.
func (s *Service) recordA2ASubagent(t *a2aTask) {
	if t == nil || t.Launch == nil || t.SourceSession == "" || t.TargetMachine == "" || t.TargetSession == "" {
		return
	}
	origin := proto.SubagentOriginA2A
	if t.Launch.Dispatch {
		origin = proto.SubagentOriginDispatch
	}
	s.fleet.subagents.Put(t.TargetMachine, t.TargetSession,
		t.SourceMachine, t.SourceSession, t.ID, origin)
	s.noteCustody(s.runCtx(), db.CustodyRow{ChildMachine: t.TargetMachine, ChildSession: t.TargetSession,
		ParentMachine: t.SourceMachine, ParentSession: t.SourceSession, Origin: origin, A2ATaskID: t.ID})
}

// forgetA2ASubagent removes a reserved launch entry if the launch failed before starting.
func (s *Service) forgetA2ASubagent(taskID string) {
	s.fleet.subagents.ForgetTask(taskID)
}

// recordSubagentLink records a non-A2A subagent link (e.g. legacy storeless dispatch or task_spawn), and its custody
// record beside it (custody_ledger.go).
func (s *Service) recordSubagentLink(machine, session, parentMachine, parentSession, origin string) {
	if machine == "" || session == "" || parentSession == "" {
		return
	}
	s.fleet.subagents.Put(machine, session, parentMachine, parentSession, "", origin)
	kind := "" // told by noteCustody
	if origin == proto.SubagentOriginSpawned {
		kind = db.CustodyParentAgent // task_spawn: an agent started a part of its own task
	}
	s.noteCustody(s.runCtx(), db.CustodyRow{ChildMachine: machine, ChildSession: session, ParentKind: kind,
		ParentMachine: parentMachine, ParentSession: parentSession, Origin: origin})
}

// subagentLink is the read snapshot returned to root callers; the authoritative map and
// its lock are owned by fleetinventory.SubagentIndex.
type subagentLink struct {
	ParentMachine  string
	ParentSession  string
	A2ATaskID      string
	Origin         string
	ResolvedLaunch *assistantwire.ResolvedLaunchWire
}

func (s *Service) lookupSubagentLink(ctx context.Context, machine, session string) (subagentLink, bool) {
	if machine == "" || session == "" {
		return subagentLink{}, false
	}
	s.ensureSubagentsChecked(ctx, machine, []string{session})
	pm, ps, taskID, origin, launch, ok := s.fleet.subagents.Get(machine, session)
	return subagentLink{
		ParentMachine: pm, ParentSession: ps, A2ATaskID: taskID, Origin: origin, ResolvedLaunch: launch,
	}, ok
}

// isA2ASubagent reports whether ref is a session launched as a subagent by an A2A (or A2A-backed dispatch) task.
func (s *Service) isA2ASubagent(ctx context.Context, ref a2aRef) bool {
	if ref.Machine == "" || ref.Session == "" {
		return false
	}
	link, ok := s.lookupSubagentLink(ctx, ref.Machine, ref.Session)
	return ok && link.A2ATaskID != ""
}

// decorateSubagents stamps durable manager-tracked subagent parent provenance (A2A, dispatch,
// task_spawn) onto decorated sessions. Native/runtime node subagents keep their existing wire
// representation untouched, and ordinary rows allocate nothing.
func (s *Service) decorateSubagents(ctx context.Context, machine string, list []proto.Session) {
	if len(list) == 0 {
		return
	}
	s.ensureLegacySubagentsLoaded(ctx)
	if s.store() != nil {
		if st, err := s.a2aStore(); err == nil {
			if missing := s.fleet.subagents.MissingRows(machine, list); len(missing) > 0 {
				if rows, err := st.A2ALaunchesForTargets(ctx, machine, missing); err != nil {
					s.logf("subagent index: load A2A launches for %s: %v", machine, err)
				} else {
					s.applyLoadedA2ALaunches(machine, missing, rows)
				}
			}
		}
	}
	s.fleet.subagents.Decorate(machine, list)
}

// pruneSubagentChecked drops negative lookup entries for sessions no longer in machine's final
// complete list (including archived rows and archive-only tail records) while retaining known
// positive subagent hits. Entries are partitioned per machine so pruning scans only machine's
// own bucket, never the fleet.
func (s *Service) pruneSubagentChecked(machine string, list []proto.Session, archived archiveread.Part) {
	idx := &s.fleet.subagents
	if idx.Count(machine) == 0 {
		return
	}
	listed := make(map[string]struct{}, len(list)+len(archived.Rows))
	for i := range list {
		if sid := list[i].SessionID; sid != "" {
			listed[sid] = struct{}{}
		}
	}
	for i := range archived.Rows {
		if sid := archived.Rows[i].SessionID; sid != "" {
			listed[sid] = struct{}{}
		}
	}
	// Query archived.Records directly via the zero-allocation lookupRuntimeListID path so
	// Hello.ArchivedApart publishes never copy or iterate thousands of archive-only tail keys.
	defer archived.Read()()
	checkArchiveRecords := len(archived.Keys) > 0 && len(archived.Records) > 0
	archiveHit := func(sid string) bool {
		if !checkArchiveRecords {
			return false
		}
		if rec, ok := lookupRuntimeListID(archived.Records, machine, sid); ok && rec.Archived && rec.Session.MachineID == machine && rec.Session.SessionID == sid {
			return true
		}
		return false
	}
	idx.Prune(machine, func(sid string) bool { _, ok := listed[sid]; return ok }, archiveHit)
}

func (s *Service) recordAgentIntroduced(machine, session string) {
	s.fleet.subagents.MarkIntroduced(machine, session)
}
