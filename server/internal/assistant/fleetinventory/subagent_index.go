package fleetinventory

import (
	"cmp"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// link is the internal parent provenance for one child session.
type link struct {
	parentMachine  string
	parentSession  string
	a2aTaskID      string
	origin         string
	resolvedLaunch *assistantwire.ResolvedLaunchWire
}

// SubagentIndex owns the in-memory child (machine, session) -> parent provenance index,
// the per-machine check buckets and the A2A task reverse map. It has its own lock, separate
// from the session list lock. The zero value is ready. No record type with exported fields
// crosses this package: callers pass the provenance fields and receive value snapshots.
type SubagentIndex struct {
	mu           sync.RWMutex
	links        map[[2]string]link
	checked      map[string]map[string]struct{}
	byTask       map[string][2]string
	legacyLoaded bool
}

// LegacyLoaded reports whether the one-time legacy load completed.
func (x *SubagentIndex) LegacyLoaded() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.legacyLoaded
}

// SetLegacyLoaded records that the legacy load completed (or that no store exists).
func (x *SubagentIndex) SetLegacyLoaded(v bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.legacyLoaded = v
}

// MissingChecked returns the non-empty sessions not yet checked for machine.
func (x *SubagentIndex) MissingChecked(machine string, sessions []string) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	bucket := x.checked[machine]
	var missing []string
	for _, sid := range sessions {
		if sid == "" {
			continue
		}
		if _, ok := bucket[sid]; !ok {
			missing = append(missing, sid)
		}
	}
	return missing
}

// MissingRows is MissingChecked over the rows of a session list, assistant rows aside. It allocates only for a session
// not yet checked: every list decoration runs it.
func (x *SubagentIndex) MissingRows(machine string, rows []proto.Session) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	bucket := x.checked[machine]
	var missing []string
	for i := range rows {
		if sid := rows[i].SessionID; sid != "" && !rows[i].Assistant {
			if _, ok := bucket[sid]; !ok {
				missing = append(missing, sid)
			}
		}
	}
	return missing
}

// MarkChecked records the sessions as checked for machine. Store what the check found first: a checked session without
// a link reads as one that has no parent.
func (x *SubagentIndex) MarkChecked(machine string, sessions []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.checked == nil {
		x.checked = map[string]map[string]struct{}{}
	}
	bucket := x.checked[machine]
	if bucket == nil {
		bucket = make(map[string]struct{}, len(sessions))
		x.checked[machine] = bucket
	}
	for _, sid := range sessions {
		bucket[sid] = struct{}{}
	}
}

// MergeLegacy stores a legacy link for a session that has no parent yet: a link recorded since is never replaced.
func (x *SubagentIndex) MergeLegacy(machine, session, parentMachine, parentSession, taskID, origin string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	key := [2]string{machine, session}
	if cur, exists := x.links[key]; exists && (cur.parentSession != "" || parentSession == "") {
		return
	}
	x.putLocked(key, link{parentMachine: parentMachine, parentSession: parentSession, a2aTaskID: taskID, origin: origin})
}

// Put stores a provenance link; a link without a parent session is ignored.
func (x *SubagentIndex) Put(machine, session, parentMachine, parentSession, taskID, origin string) {
	if machine == "" || session == "" || parentSession == "" {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.putLocked([2]string{machine, session}, link{
		parentMachine: parentMachine, parentSession: parentSession, a2aTaskID: taskID, origin: origin,
	})
}

// MarkIntroduced records an implicit agent-introduced marker for a session with no link.
func (x *SubagentIndex) MarkIntroduced(machine, session string) {
	if machine == "" || session == "" {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.links == nil {
		x.links = map[[2]string]link{}
	}
	key := [2]string{machine, session}
	if _, ok := x.links[key]; !ok {
		x.links[key] = link{origin: "assistant_start"}
	}
}

// Get returns the provenance fields and the resolved launch for the session; the launch is read-only.
func (x *SubagentIndex) Get(machine, session string) (parentMachine, parentSession, taskID, origin string, launch *assistantwire.ResolvedLaunchWire, ok bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	cur, exists := x.links[[2]string{machine, session}]
	if !exists {
		return "", "", "", "", nil, false
	}
	return cur.parentMachine, cur.parentSession, cur.a2aTaskID, cur.origin, cur.resolvedLaunch, true
}

// Has reports whether any index entry exists for the session.
func (x *SubagentIndex) Has(machine, session string) bool {
	_, _, _, _, _, ok := x.Get(machine, session)
	return ok
}

// TasksByA2A returns a snapshot map of child key -> A2A task id.
func (x *SubagentIndex) TasksByA2A() map[[2]string]string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make(map[[2]string]string, len(x.links))
	for key, cur := range x.links {
		if cur.a2aTaskID != "" {
			out[key] = cur.a2aTaskID
		}
	}
	return out
}

// ForgetTask removes the reverse entry and the matching link for a failed launch.
func (x *SubagentIndex) ForgetTask(taskID string) {
	if taskID == "" {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if key, ok := x.byTask[taskID]; ok {
		delete(x.byTask, taskID)
		if cur, has := x.links[key]; has && cur.a2aTaskID == taskID {
			delete(x.links, key)
		}
	}
}

// NoteResolvedLaunch updates the link with a resolved launch and, for genuine subagent
// origins, the parent provenance. Unlike Put it may keep a parentless launch record.
func (x *SubagentIndex) NoteResolvedLaunch(machine, session string, launch assistantwire.ResolvedLaunchWire, origin, taskID, parentMachine, parentSession string, parentAllowed bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.links == nil {
		x.links = map[[2]string]link{}
	}
	key := [2]string{machine, session}
	cur := x.links[key]
	launchCopy := launch
	cur.resolvedLaunch = &launchCopy
	cur.origin = cmp.Or(cur.origin, origin)
	cur.a2aTaskID = cmp.Or(cur.a2aTaskID, taskID)
	if parentAllowed && cur.parentSession == "" && parentSession != "" {
		cur.parentMachine, cur.parentSession = parentMachine, parentSession
	}
	x.links[key] = cur
}

// Count is the number of links and check entries for machine (pruning fast exit).
func (x *SubagentIndex) Count(machine string) int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.checked[machine]) + len(x.links)
}

// Decorate stamps parent provenance onto the sessions in place.
func (x *SubagentIndex) Decorate(machine string, sessions []proto.Session) {
	if len(sessions) == 0 {
		return
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if len(x.links) == 0 {
		for i := range sessions {
			if !sessions[i].Assistant && sessions[i].SessionID != "" {
				stampImplicitAgentIntroduced(&sessions[i])
			}
		}
		return
	}
	for i := range sessions {
		row := &sessions[i]
		if row.Assistant || row.SessionID == "" {
			continue
		}
		cur, ok := x.links[[2]string{machine, row.SessionID}]
		if !ok {
			stampImplicitAgentIntroduced(row)
			continue
		}
		row.SetAgentIntroduced(true)
		if cur.parentSession == "" {
			continue
		}
		row.IsSubagent = true
		if row.ParentSessionID == "" {
			row.ParentSessionID = cur.parentSession
		}
		parentMachine := ""
		if cur.parentMachine != "" && cur.parentMachine != machine {
			parentMachine = cur.parentMachine
		}
		row.SetSubagentProvenance(
			cmp.Or(row.ParentMachineID(), parentMachine),
			cmp.Or(row.A2ATaskID(), cur.a2aTaskID),
			cmp.Or(row.SubagentOrigin(), cur.origin),
		)
	}
}

// Prune removes negative check entries and parentless links absent from the final list and
// the archived rows. listed and archiveHit are in-memory lookups supplied by the caller; no
// storage read happens inside the lock.
func (x *SubagentIndex) Prune(machine string, listed func(sessionID string) bool, archiveHit func(sessionID string) bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if bucket := x.checked[machine]; len(bucket) > 0 {
		for sid := range bucket {
			if listed(sid) || archiveHit(sid) {
				continue
			}
			if _, isHit := x.links[[2]string{machine, sid}]; !isHit {
				delete(bucket, sid)
			}
		}
		if len(bucket) == 0 {
			delete(x.checked, machine)
		}
	}
	for key, cur := range x.links {
		if key[0] != machine || cur.parentSession != "" {
			continue
		}
		if listed(key[1]) || archiveHit(key[1]) {
			continue
		}
		delete(x.links, key)
	}
}

func (x *SubagentIndex) putLocked(key [2]string, cur link) {
	if key[0] == "" || key[1] == "" || cur.parentSession == "" {
		return
	}
	if x.links == nil {
		x.links = map[[2]string]link{}
	}
	if x.checked == nil {
		x.checked = map[string]map[string]struct{}{}
	}
	if x.checked[key[0]] == nil {
		x.checked[key[0]] = map[string]struct{}{}
	}
	if cur.a2aTaskID != "" {
		if x.byTask == nil {
			x.byTask = map[string][2]string{}
		}
		if prev, had := x.byTask[cur.a2aTaskID]; had && prev != key {
			delete(x.links, prev)
		}
		x.byTask[cur.a2aTaskID] = key
	}
	x.links[key] = cur
	x.checked[key[0]][key[1]] = struct{}{}
}

func stampImplicitAgentIntroduced(row *proto.Session) {
	if (row.Quiet || row.IsSubagent || row.ParentSessionID != "" || row.RootSessionID != "" || row.Hierarchy != nil) && !row.AgentIntroduced() && (row.Quiet || strings.HasPrefix(row.CreationID(), "todo_") || row.IsAgentIntroduced()) {
		row.SetAgentIntroduced(true)
	}
}
