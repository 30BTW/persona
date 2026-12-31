package record

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// What a guest is, may come back as, and stays once it was revoked.

type revokedGuest struct {
	kind string
	cwd  string
}

func (s *Store) rememberRevokedLocked(id string, g revokedGuest) {
	if s.revokedGuests == nil {
		s.revokedGuests = map[string]revokedGuest{}
	}
	s.revokedGuests[id] = g
}

func (s *Store) rememberRevokedRoomLocked(roomID string, g revokedGuest) {
	if s.revokedGuestRooms == nil {
		s.revokedGuestRooms = map[string]revokedGuest{}
	}
	s.revokedGuestRooms[roomID] = g
}

// RevokedGuestKind reports whether id was revoked/aborted/deleted as a guest session in this node process.
func (s *Store) RevokedGuestKind(id string) (string, bool) {
	kind, _, ok := s.RevokedGuestInfo(id)
	return kind, ok
}

// RevokedGuestInfo reports whether id was revoked/aborted/deleted as a guest session along with its kind and cwd.
func (s *Store) RevokedGuestInfo(id string) (kind, cwd string, ok bool) {
	if s == nil || id == "" {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rev, ok := s.revokedGuests[id]
	return rev.kind, rev.cwd, ok
}

// ByGuestRoom finds a runtime guest room session previously created for the deterministic manager roomID (#20011).
func (s *Store) ByGuestRoom(roomID string) (string, bool) {
	if s == nil || roomID == "" {
		return "", false
	}
	return s.lowestID(func(v *row) bool { return v.access.guestRoomID == roomID && len(v.access.guest) > 0 })
}

// HasGuestRoomID reports whether any session (including one with empty Guest tools or a provisional in-flight
// runtime room start) is bound to deterministic roomID.
func (s *Store) HasGuestRoomID(roomID string) (View, bool) {
	if s == nil || roomID == "" {
		return View{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guestRooms == nil {
		rooms := map[string]string{}
		for id := range s.rows {
			rid := s.rows[id].access.guestRoomID
			if cur, seen := rooms[rid]; rid != "" && (!seen || id < cur) {
				rooms[rid] = id
			}
		}
		s.guestRooms = rooms
	}
	if id, ok := s.guestRooms[roomID]; ok {
		return View{id: id, row: s.rows[id]}, true
	}
	if _, ok := s.provisionalGuestRooms.FindRoom(roomID); ok {
		return View{row: row{access: roomPlaceholder(GuestMeeting, roomID, false)}}, true
	}
	if rev, ok := s.revokedGuestRooms[roomID]; ok {
		return View{row: row{launch: launchedAt("", rev.cwd, time.Time{}), access: roomPlaceholder(cmp.Or(rev.kind, GuestMeeting), roomID, true)}}, true
	}
	return View{}, false
}

// ProvisionalGuestRoom reports the in-flight deterministic room id for session id, if any.
func (s *Store) ProvisionalGuestRoom(id string) string {
	if s == nil || id == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provisionalGuestRooms.Get(id)
}

// guestRevocation is the explicit evidence for revoking a guest session. A
// nil pointer is an ordinary removal (abandoning an unstarted launch or
// deleting a non-guest record), which must not invent guest state or stamp a
// new start time.
type guestRevocation struct {
	kind string
	cwd  string
}

// RevokeGuest permanently revokes guest session id in memory and persists a
// fail-closed empty-tools record when a persisted record or explicit
// revocation evidence exists, preventing aborted/escalated/deleted guest
// sessions from losing isolation. Empty kind and cwd are still explicit
// revocation evidence: the row is tombstoned and a missing row is sent too.
func (s *Store) RevokeGuest(id, kind, cwd string) {
	s.removeSession(id, &guestRevocation{kind: kind, cwd: cwd})
}

// AbandonStart drops the record of a start that never became a delivered
// session, without treating it as a guest revocation.
func (s *Store) AbandonStart(id string) {
	s.removeSession(id, nil)
}

// removeSession is the single deletion implementation for explicit guest
// revocation, abandoning a start and ordinary session deletion. The row is
// dropped and the revocation book updated inside one persistMu→mu critical
// section, so a new start cannot claim the id between the drop and the
// tombstone book update. The pending taint/boundary books and the provisional
// room of other ids are left untouched.
func (s *Store) removeSession(id string, revoke *guestRevocation) {
	if s == nil || id == "" {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	old, had := s.rows[id]
	prev := s.revokedGuests[id]
	roomID := cmp.Or(strings.TrimSpace(old.access.guestRoomID), strings.TrimSpace(s.provisionalGuestRooms.Take(id)))
	old = s.dropLocked(id)
	explicit := revoke != nil
	if !explicit {
		revoke = &guestRevocation{}
	}
	wasGuest := explicit || had && old.access.isGuest() || roomID != ""
	kind := GuestRevocationKind(explicit, revoke.kind, old.access.guestKind, prev.kind)
	cwd := GuestRevocationCwd(explicit, revoke.cwd, old.launch.cwd, prev.cwd)
	if wasGuest {
		s.rememberRevokedLocked(id, revokedGuest{kind: cmp.Or(kind, guestRevoked), cwd: cwd})
		if roomID != "" {
			room := s.revokedGuestRooms[roomID]
			s.rememberRevokedRoomLocked(roomID, revokedGuest{kind: GuestRevocationRoomKind(room.kind, kind), cwd: cmp.Or(room.cwd, cwd)})
		}
	}
	persist, onDelete := s.persist, s.onDelete
	s.mu.Unlock()
	if wasGuest && persist != nil {
		old.access.revoke(kind, cmp.Or(roomID, strings.TrimSpace(old.access.revokedGuestRoomID)))
		old.launch.setCwd(cwd, old.launch.cwd == "")
		// Only an explicit revocation stamps a missing/zero-time row; ordinary
		// deletion never backfills a start time, even for a guest row.
		if explicit {
			old.launch.stampStart(time.Now().UTC())
		}
		persist(id, Saved{session: id, saved: old})
	} else if !wasGuest && onDelete != nil {
		onDelete(id)
	}
}

// AttestInbox renews an existing inbox-origin record from a consumed origin token. When allowTransition is set it also
// moves a record that left inbox back to inbox and writes even when nothing changed. The room and extension probes are
// only-read functions evaluated against the live row under the record lock. found reports the row; valid reports that
// it passed every inbox boundary check. A missing or revoked row is never created here.
func (s *Store) AttestInbox(id, launcher, cwd string, allowTransition bool,
	room func(kind, cwd string) bool, extension func(cwd string) bool) (found, valid bool) {
	found = s.update(id, func(v *row) bool {
		if !allowTransition && v.send.origin != OriginInbox {
			return false
		}
		if InboxAttestationExcluded(v.access.guest, v.access.guestKind, func() bool {
			return room(v.access.guestKind, v.launch.cwd) || extension(v.launch.cwd)
		}) {
			return false
		}
		valid = true
		changed := cmp.Or(v.launch.fillStart(launcher, cwd, time.Now().UTC()), v.send.markRuntimeAssistant(true), v.send.knowOrigin())
		if allowTransition {
			v.send.comeFrom(OriginInbox, true)
			changed = true
		}
		return changed
	})
	return found, valid
}

// StartInbox creates the inbox record for a fresh start or a transition whose row is missing. put rejects a revoked id
// and merges every field an existing row already keeps.
func (s *Store) StartInbox(id, launcher, cwd string) {
	s.put(id, row{launch: launchedAt(launcher, cwd, time.Now().UTC()), send: inboxAssistant()})
}

// RenewGuest updates an existing guest row from a consumed guest token: it must name either its room directory or live
// tools. Valid rows are still reported valid
// when nothing changes and then no write is sent. The room probe is evaluated against the live row under the lock.
func (s *Store) RenewGuest(id, launcher, cwd, kind string, tools []string, room func(kind, cwd string) bool) (found, valid bool) {
	found = s.update(id, func(v *row) bool {
		if GuestRenewalExcluded(false, v.access.visitor, v.access.guest, v.access.guestKind, func() bool { return room(v.access.guestKind, v.launch.cwd) }) {
			return false
		}
		valid = true
		return cmp.Or(v.launch.fillStart(launcher, cwd, time.Now().UTC()), v.send.markRuntimeAssistant(true), v.access.renewGuest(kind, tools))
	})
	return found, valid
}

// RenewVisitor is RenewGuest for a visitor's row, which must already be marked as one. assistant says it is a
// conversation, not an Agent the visitor started.
func (s *Store) RenewVisitor(id, launcher, cwd string, assistant bool) (found, valid bool) {
	found = s.update(id, func(v *row) bool {
		if GuestRenewalExcluded(true, v.access.visitor, v.access.guest, v.access.guestKind, nil) {
			return false
		}
		valid = true
		return cmp.Or(v.launch.fillStart(launcher, cwd, time.Now().UTC()), v.send.markRuntimeAssistant(assistant))
	})
	return found, valid
}

// StartGuest creates the ordinary guest record for a fresh guest token. It never writes the room: the deterministic
// room mapping stays provisional until the start reply is verified and ConfirmGuestRoom promotes it.
func (s *Store) StartGuest(id, launcher, cwd, kind string, tools []string) {
	s.put(id, row{launch: launchedAt(launcher, cwd, time.Now().UTC()), access: guestAccess(kind, tools, nil), send: runtimeAssistant(true)})
}

// ReserveGuestRoom remembers the deterministic room id for an in-flight guest start in memory only. An empty id or room,
// or a revoked session, creates nothing. It does not notify the hub.
func (s *Store) ReserveGuestRoom(id, roomID string) {
	if id == "" || roomID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, revoked := s.revokedGuests[id]; revoked {
		return
	}
	s.provisionalGuestRooms.Reserve(id, roomID)
}

// DiscardGuestRoom drops the provisional room mapping for id, regardless of revocation; the caller performs it after a
// failed or revoked start. It does not notify the hub.
func (s *Store) DiscardGuestRoom(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.provisionalGuestRooms.Discard(id)
}

// ConfirmGuestRoom promotes the room id of a successful guest start onto the record. It fills the directory only when
// missing, keeps the launcher for a newly created row, and writes once even when the stored values are unchanged.
func (s *Store) ConfirmGuestRoom(id, roomID, cwd, launcher string) {
	if id == "" || roomID == "" {
		return
	}
	s.updateOrCreate(id, row{launch: launchedAt(launcher, cwd, time.Time{})}, func(v *row) bool {
		v.access.boundTo(roomID)
		v.launch.setCwd(cwd, v.launch.cwd == "")
		return true
	})
}

// ReserveVisitor installs a fresh visitor row from start. It reports whether the id was reserved: an existing row or a
// revoked tombstone fails it. The existence check releases the record lock but keeps persistMu, so a concurrent claim
// waits for the first write to be sent and then fails on the row it sees.
func (s *Store) ReserveVisitor(id string, start recordwire.VisitorStart) bool {
	if s == nil || id == "" {
		return false
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if _, exists := s.readRow(id); exists {
		return false
	}
	initial := row{launch: visitorLaunch(start.Launcher, start.Cwd, start.Engine, start.Began), access: visitorIn(start.Process)}
	return s.changePersistLocked(id, &initial, func(*row) bool { return true })
}
