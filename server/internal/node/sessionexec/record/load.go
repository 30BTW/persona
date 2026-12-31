package record

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StateBatch is the records of a state.load answer or of a sessions.json from before Postgres. It is only ever decoded
// and given to a store.
type StateBatch struct{ rows map[string]row }

// UnmarshalJSON decodes records by session id.
func (b *StateBatch) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &b.rows) }

// MarkBackend notes the sessions whose Orca workspace a workspace backend opened, as found says of a session and the
// pane it was recorded in: the stored record does not carry it.
func (b *StateBatch) MarkBackend(found func(id, pane string) bool) {
	for id, v := range b.rows {
		if found(id, v.pane.pane) {
			v.pane.markBackend()
			b.rows[id] = v
		}
	}
}

// StopStamp is the stop the hub has stored of session id, with whether it has a record of it.
func (b *StateBatch) StopStamp(id string) (cause proto.StopCause, at int64, found bool) {
	v, ok := b.rows[id]
	return v.run.stopCause, v.run.stopCauseAt, ok
}

// PendingCarry leads from one connection's store to the next one's.
type PendingCarry struct{ store atomic.Pointer[Store] }

// AdoptPending makes s, which nothing uses yet, the newest connection's store, with what the one before still holds for
// sessions without a record: no hub was sent it. s stays locked until it is filled: the next connection may ask at once.
func (s *Store) AdoptPending(newest *PendingCarry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last := newest.store.Swap(s); last != nil {
		last.mu.Lock()
		defer last.mu.Unlock()
		recorded := func(id string) bool { _, ok := last.rows[id]; return ok }
		s.pendingTaint, s.pendingBoundary = last.pendingTaint.ForNext(recorded), last.pendingBoundary.ForNext(recorded)
	}
}

// BeginLoad and EndLoad bracket loading the hub's copy.
func (s *Store) BeginLoad() {
	s.mu.Lock()
	if s.loading == nil {
		s.loading = make(chan struct{})
	}
	s.mu.Unlock()
}

// EndLoad lets go of what waits for the hub's copy.
func (s *Store) EndLoad() {
	s.mu.Lock()
	if s.loading != nil {
		close(s.loading)
		s.loading = nil
	}
	s.mu.Unlock()
}

// Connect installs the callbacks that persist or delete a row for one hub connection.
func (s *Store) Connect(persist func(id string, v Saved), onDelete func(id string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persist = persist
	s.onDelete = onDelete
}

// IsLoading says the hub's copy has yet to come.
func (s *Store) IsLoading() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loading != nil
}

// Loaded waits until the hub's copy is loaded (or failed to load: loadState gives up after 20 seconds).
func (s *Store) Loaded(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	ch := s.loading
	s.mu.Unlock()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RememberOlderStarts names the sessions the hub knows Persona started before it kept records of them.
func (s *Store) RememberOlderStarts(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A state load that began before a live enable can arrive after its compact provenance.
	if s.olderStarts == nil {
		s.olderStarts = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		if !s.waiting(id) {
			s.olderStarts[id] = true
		}
	}
}

// Unconfirmed is the writes the hub has not confirmed (resident.StateDirty), as a reload asks for them.
type Unconfirmed interface {
	// ReconcileRemote are the writes to reconcile with the hub's copy, whose records come as encoded.
	ReconcileRemote(remote map[string][]byte) []recordwire.PendingWrite
	ConnEpoch() uint64
	ClearClean(session string, version uint64)
}

// Reconcile merges the manager copy with unacknowledged writes under persistMu and resends missing records. unconfirmed
// is nil for a copy nothing was written over yet; matches says two encoded records differ in nothing that is to be kept.
func (s *Store) Reconcile(remote StateBatch, unconfirmed Unconfirmed, matches func(local, stored []byte) bool,
	resend func(id string, v Saved, version, epoch uint64)) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if unconfirmed == nil {
		s.merge(remote.rows)
		return
	}
	encoded := make(map[string][]byte, len(remote.rows))
	for id, v := range remote.rows {
		if raw, err := json.Marshal(v); err == nil {
			encoded[id] = raw
		}
	}
	reconcileRemote(remote.rows, remoteReconcileDeps[row]{
		pending: unconfirmed.ReconcileRemote(encoded), epoch: unconfirmed.ConnEpoch(), merge: s.merge, inspect: s.inspectForLoad,
		isRevoked: func(v row) bool { return v.access.revokedGuest() },
		matches: func(a, b row) bool {
			local, errA := json.Marshal(a)
			stored, errB := json.Marshal(b)
			return errA == nil && errB == nil && matches(local, stored)
		},
		clearClean: unconfirmed.ClearClean,
		send: func(id string, v row, version, epoch uint64) {
			resend(id, Saved{session: id, saved: v}, version, epoch)
		},
	})
}

func (s *Store) inspectForLoad(id string) (v row, ok, revoked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok = s.rows[id]
	_, revoked = s.revokedGuests[id]
	return v, ok, revoked
}

// ImportLegacy takes over the sessions.json of an installation from before Postgres: it sends every row through send,
// merges them, and archives the file once every row was sent. A nil send means there is no connection.
func (s *Store) ImportLegacy(path string, send func(id string, v Saved) error, logf func(string, ...any)) {
	var sendRow func(id string, v row) error
	if send != nil {
		sendRow = func(id string, v row) error { return send(id, Saved{session: id, saved: v}) }
	}
	importLegacySessions(path, sendRow, s.merge, logf)
}

// observationOnly: a record holding nothing but an ultracode observation, as a node of #3782 wrote for a session the
// user started. Persona's own records always have a directory and a launcher (checkStart fills both in), and the hub
// gives back a zero start time only for a record stored without one next to an ultracode observation
// (db.PutNodeSession's started_at_unknown). Such a record is dropped when loaded, observation and all: nothing would
// ever write it again (the user's sessions get no record), so a resume notice dismissed now, or a value of a process
// long gone, would come back from it with every node restart. What the node sees of the session from then on stays in
// memory, as for any session the user started.
func (v *row) observationOnly() bool {
	return v.run.ultracode != nil && v.launch.startedAt.IsZero() && v.launch.launcher == "" && v.launch.cwd == ""
}

// merge adds sessions loaded from the hub without overwriting ones touched since the node started.
// Callers holding persistMu (such as Reconcile) invoke merge directly; persist callbacks run after releasing s.mu.
func (s *Store) merge(m map[string]row) {
	var overrides []Saved
	s.mu.Lock()
	for id, v := range m {
		if v.observationOnly() {
			continue // not Persona's, and what it says of the user's session is not kept either (observationOnly)
		}
		if _, revoked := s.revokedGuests[id]; revoked {
			s.learnRevokedLocked(id, v)
			continue
		}
		cur, recorded := s.rows[id]
		if recorded {
			cur.mergeLoaded(id, v)
		} else {
			cur = v
			cur.segment.tidyInputs()
		}
		if v.access.revokedGuest() {
			s.revokeLoadedLocked(id, &cur, v, recorded)
		} else if recorded {
			cur.access.keepLoadedGuest(v.access)
		}
		if cur.access.takePending(id, &s.pendingTaint, &s.pendingBoundary) {
			overrides = append(overrides, Saved{session: id, saved: cur})
		}
		s.storeLocked(id, cur)
		s.indexStartAlias(id, s.rows[id].launch.launchTranscript)
	}
	persist := s.persist
	s.mu.Unlock()
	if persist != nil {
		for _, v := range overrides {
			persist(v.session, v)
		}
	}
}

// mergeLoaded completes v, a record written since the node started, with the hub's copy of it. What v is a guest of is
// left to the caller.
func (v *row) mergeLoaded(id string, stored row) {
	v.keepLaunchMetadata(stored)
	v.compact.keepLoaded(id, stored.compact)
	v.lineage.keepLoaded(stored.lineage)
	v.run.keepLoaded(stored.run)
	v.segment.keepLoaded(stored.segment)
	v.launch.keepLoaded(stored.launch)
	v.access.keepLoaded(stored.access)
	v.send.keepRuntimeAssistant(stored.send, v.pane.pane != "")
}

// revokeLoadedLocked makes cur the tombstone the hub's copy v says the guest is, and remembers the revocation.
func (s *Store) revokeLoadedLocked(id string, cur *row, v row, recorded bool) {
	stored := strings.TrimSpace(v.launch.cwd)
	kind, cwd, room := SpecificGuestKind(v.access.guestKind), stored, v.access.room()
	if recorded {
		kind = SpecificGuestKind(cur.access.guestKind, v.access.guestKind)
		cwd = cmp.Or(strings.TrimSpace(cur.launch.cwd), stored)
		room = cmp.Or(strings.TrimSpace(cur.access.revokedGuestRoomID), strings.TrimSpace(v.access.revokedGuestRoomID),
			strings.TrimSpace(cur.access.guestRoomID), strings.TrimSpace(v.access.guestRoomID))
	}
	cur.access.revoke(kind, room)
	s.rememberRevokedLocked(id, revokedGuest{kind: cur.access.guestKind, cwd: cwd})
	if room != "" {
		prev := s.revokedGuestRooms[room]
		s.rememberRevokedRoomLocked(room, revokedGuest{kind: cmp.Or(SpecificGuestKind(prev.kind, kind), GuestMeeting), cwd: cmp.Or(prev.cwd, cwd)})
	}
}

// learnRevokedLocked completes what is remembered of a guest revoked here with the hub's copy of its record.
func (s *Store) learnRevokedLocked(id string, v row) {
	rev, stored := s.revokedGuests[id], strings.TrimSpace(v.launch.cwd)
	rev.cwd = cmp.Or(rev.cwd, stored)
	rev.kind = cmp.Or(SpecificGuestKind(rev.kind, v.access.guestKind), rev.kind)
	s.revokedGuests[id] = rev
	if room := v.access.room(); room != "" {
		prev := s.revokedGuestRooms[room]
		s.rememberRevokedRoomLocked(room, revokedGuest{kind: cmp.Or(SpecificGuestKind(prev.kind, rev.kind, v.access.guestKind), GuestMeeting),
			cwd: cmp.Or(prev.cwd, rev.cwd, stored)})
	}
}
