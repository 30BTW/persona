package record

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// accessFields is what the session is restricted to. A write only tightens it; dropping the record is what ends a restriction. Only this file changes a field of it.
type accessFields struct {
	dispatchReadonly         bool
	enforceReadonlyRuntime   string
	enforceReadonlyOSSandbox bool
	remoteAgent              bool
	visitor                  bool
	visitorProcess           string
	guest                    []string
	guestKind                string
	guestWebRead             *bool
	guestRoomID              string
	revokedGuestRoomID       string
	boundaryConstraints      *proto.BoundaryConstraints
	contentTaint             *proto.ContentTaint
	contentTaintCleared      bool // local to this node: an owner cleared the taint
}

// clone returns f with its own copy of everything it points to.
func (f accessFields) clone() accessFields {
	f.guest = CloneSlice(f.guest)
	f.guestWebRead = CloneDeep(f.guestWebRead)
	f.boundaryConstraints = CloneDeep(f.boundaryConstraints)
	f.contentTaint = CloneDeep(f.contentTaint)
	return f
}

func decodeAccess(w wireRow) accessFields {
	return accessFields{
		dispatchReadonly:         w.DispatchReadonly,
		enforceReadonlyRuntime:   w.EnforceReadonlyRuntime,
		enforceReadonlyOSSandbox: w.EnforceReadonlyOSSandbox,
		remoteAgent:              w.RemoteAgent,
		visitor:                  w.Visitor,
		visitorProcess:           w.VisitorProcess,
		guest:                    w.Guest,
		guestKind:                w.GuestKind,
		guestWebRead:             w.GuestWebRead,
		guestRoomID:              w.GuestRoomID,
		revokedGuestRoomID:       w.RevokedGuestRoomID,
		boundaryConstraints:      w.BoundaryConstraints,
		contentTaint:             w.ContentTaint,
	}
}

func (f accessFields) encode(w *wireRow) {
	w.DispatchReadonly = f.dispatchReadonly
	w.EnforceReadonlyRuntime = f.enforceReadonlyRuntime
	w.EnforceReadonlyOSSandbox = f.enforceReadonlyOSSandbox
	w.RemoteAgent = f.remoteAgent
	w.Visitor = f.visitor
	w.VisitorProcess = f.visitorProcess
	w.Guest = f.guest
	w.GuestKind = f.guestKind
	w.GuestWebRead = f.guestWebRead
	w.GuestRoomID = f.guestRoomID
	w.RevokedGuestRoomID = f.revokedGuestRoomID
	w.BoundaryConstraints = f.boundaryConstraints
	w.ContentTaint = f.contentTaint
}

// GuestMeeting is the kind of a meeting's room conversation.
const GuestMeeting = "meeting"

const guestRevoked = "revoked"

// limited is the restrictions a start hands to a record made for it.
func limited(readonly bool, bc *proto.BoundaryConstraints) accessFields {
	return accessFields{dispatchReadonly: readonly, boundaryConstraints: bc}
}

func visiting(visitor bool) accessFields { return accessFields{visitor: visitor} }

func startAccess(readonly, visitor bool) accessFields {
	return accessFields{dispatchReadonly: readonly, visitor: visitor}
}

func visitorIn(process string) accessFields {
	return accessFields{visitor: true, visitorProcess: process}
}

// guestAccess is the restrictions of a guest conversation: tools are the only ones it has.
func guestAccess(kind string, tools []string, web *bool) accessFields {
	return accessFields{guest: slices.Clone(tools), guestKind: kind, guestWebRead: CloneDeep(web)}
}

// forkAccess is the restrictions of a branch. guest is its source's tool list, nil for an ordinary conversation.
func forkAccess(readonly bool, limits recordwire.ForkLimits, guest []string) accessFields {
	f := limited(readonly, limits.Boundary)
	f.guest = guest
	return f
}

func runtimeForkAccess(from recordwire.ForkSource, fork recordwire.RuntimeFork, limits recordwire.ForkLimits) accessFields {
	f := limited(from.Dispatch || fork.Enforced, limits.Boundary)
	f.enforceReadonlyRuntime, f.enforceReadonlyOSSandbox, f.remoteAgent = fork.Binding, fork.Sandbox, fork.Remote
	return f
}

// isolated says the conversation is a guest's or a visitor's, which holds nothing of the owner's.
func (f *accessFields) isolated() bool { return f.guest != nil || f.visitor }

func (f *accessFields) isGuest() bool {
	return f.guest != nil || f.guestKind != "" || f.guestRoomID != ""
}

// revokedGuest says the record is a revoked guest's: an empty tool list is one whose tools were taken away.
func (f *accessFields) revokedGuest() bool { return f.guest != nil && len(f.guest) == 0 }

func (f *accessFields) holds(readonly bool, bc *proto.BoundaryConstraints) bool {
	return (!readonly || f.dispatchReadonly) &&
		(!bc.Active() || f.boundaryConstraints.Equal(proto.MergeBoundaryConstraints(f.boundaryConstraints, bc)))
}

// limit adds restrictions.
func (f *accessFields) limit(readonly bool, bc *proto.BoundaryConstraints) {
	f.dispatchReadonly = f.dispatchReadonly || readonly
	f.boundaryConstraints = proto.MergeBoundaryConstraints(f.boundaryConstraints, bc)
}

func (f *accessFields) bindReadonly(runtime string, sandbox bool) {
	MergeReadonlyBinding(&f.enforceReadonlyRuntime, &f.enforceReadonlyOSSandbox, runtime, sandbox)
}

// readonly says a mode that writes is not for this session.
func (f *accessFields) readonly() bool { return f.dispatchReadonly || f.enforceReadonlyRuntime != "" }

// admit tightens f by what an accepted start proves.
func (f *accessFields) admit(st recordwire.AcceptedStart) bool {
	runtime, sandbox := f.enforceReadonlyRuntime, f.enforceReadonlyOSSandbox
	f.bindReadonly(st.Runtime, st.Sandbox)
	bound := f.enforceReadonlyRuntime != runtime || f.enforceReadonlyOSSandbox != sandbox
	return cmp.Or(bound, setIf(&f.dispatchReadonly, true, st.Dispatch), setIf(&f.remoteAgent, true, st.Remote))
}

// enforceOn has the runtime that started a conversation keep it read-only. Only an Antigravity one says whether it is
// sandboxed.
func (f *accessFields) enforceOn(runtime string, agy, sandboxed bool) {
	if runtime == "" {
		return
	}
	f.dispatchReadonly, f.enforceReadonlyRuntime = true, runtime
	if agy {
		f.enforceReadonlyOSSandbox = sandboxed
	}
}

func (f *accessFields) markRemote(remote bool) bool { return setIf(&f.remoteAgent, true, remote) }

func (f *accessFields) markVisitor(visitor bool) bool { return setIf(&f.visitor, true, visitor) }

// setVisitor writes what the manager says of a send; keepRestrictions holds a visitor's record to staying one.
func (f *accessFields) setVisitor(visitor bool) { f.visitor = visitor }

// adoptGuest gives a record that is no guest's yet its kind and tools.
func (f *accessFields) adoptGuest(g *recordwire.GuestTools) {
	if g == nil {
		return
	}
	if f.guest == nil { // an empty list is one whose tools were taken away
		f.guest = slices.Clone(g.Tools)
	}
	f.guestKind = cmp.Or(f.guestKind, string(g.Kind))
}

// renewGuest gives a live guest the tools and kind of its newest token.
func (f *accessFields) renewGuest(kind string, tools []string) bool {
	changed := !slices.Equal(f.guest, tools)
	if changed {
		f.guest = slices.Clone(tools)
	}
	return setIf(&f.guestKind, kind, true) || changed
}

func (f *accessFields) boundTo(roomID string) { f.guestRoomID = roomID }

func (f *accessFields) inheritCleared(old accessFields) {
	f.limit(old.dispatchReadonly, old.boundaryConstraints)
}

// takeSwitch merges the restrictions a launcher switch wrote on another connection: none is lifted.
func (f *accessFields) takeSwitch(from accessFields) {
	f.limit(from.dispatchReadonly, from.boundaryConstraints)
	f.bindReadonly(from.enforceReadonlyRuntime, from.enforceReadonlyOSSandbox)
	f.remoteAgent, f.visitor = f.remoteAgent || from.remoteAgent, f.visitor || from.visitor
	if from.contentTaint.Active() {
		f.taint(from.contentTaint)
	}
}

func (f *accessFields) restore(r *LaunchRestore) {
	f.limit(r.dispatchReadonly, r.boundaryConstraints)
	f.bindReadonly(r.readonlyRuntime, r.readonlyOSSandbox)
}

func (f *accessFields) taint(ct *proto.ContentTaint) {
	f.contentTaint, f.contentTaintCleared = proto.MergeContentTaint(f.contentTaint, ct), false
}

func (f *accessFields) clearTaint() { f.contentTaint, f.contentTaintCleared = nil, true }

// takePending applies what was pending for the session before it had a record. changed says the hub is to know.
func (f *accessFields) takePending(id string, taint *PendingTaintBook, boundary *PendingBoundaryBook) (changed bool) {
	tainted := taint.Reconcile(id, &f.contentTaint, &f.contentTaintCleared)
	return boundary.Reconcile(id, &f.boundaryConstraints) || tainted
}

func (f *accessFields) takePendingTaint(id string, taint *PendingTaintBook) {
	if !f.contentTaintCleared {
		taint.Reconcile(id, &f.contentTaint, &f.contentTaintCleared)
	}
}

func (f *accessFields) takePendingBoundary(id string, boundary *PendingBoundaryBook) {
	boundary.Reconcile(id, &f.boundaryConstraints)
}

// addPending is takePending for a record that is dropped: the pending entries stay, for reads of the id without one.
func (f *accessFields) addPending(id string, taint *PendingTaintBook, boundary *PendingBoundaryBook) {
	f.contentTaint = proto.MergeContentTaint(f.contentTaint, taint.Get(id))
	f.boundaryConstraints = proto.MergeBoundaryConstraints(f.boundaryConstraints, boundary.Get(id))
}

// keep takes over from prev, the record a start or a switch replaces, what holds whoever writes next.
func (f *accessFields) keep(prev accessFields) {
	f.visitor = f.visitor || prev.visitor
	f.visitorProcess = cmp.Or(f.visitorProcess, prev.visitorProcess)
	if !f.contentTaintCleared {
		f.contentTaint = proto.MergeContentTaint(f.contentTaint, prev.contentTaint)
	}
}

// keepCleared keeps a taint an owner cleared away until something taints the session again.
func (f *accessFields) keepCleared(old accessFields) {
	if old.contentTaintCleared && !f.contentTaint.Active() {
		f.contentTaintCleared = true
	}
}

// keepExisting keeps the guest old is: a put does not alter the list either; RenewGuest may.
func (f *accessFields) keepExisting(old accessFields) {
	if old.guest != nil {
		f.guest = slices.Clone(old.guest)
	}
	f.guestKind = cmp.Or(SpecificGuestKind(old.guestKind, f.guestKind), f.guestKind)
	if old.guestWebRead != nil {
		f.guestWebRead = CloneDeep(old.guestWebRead)
	}
	f.guestRoomID = cmp.Or(old.guestRoomID, f.guestRoomID)
	f.revokedGuestRoomID = cmp.Or(old.revokedGuestRoomID, f.revokedGuestRoomID)
}

// keepRestrictions holds f to what old, the record it replaces, already restricts; only dropping the record ends that.
func (f *accessFields) keepRestrictions(old accessFields) {
	PreserveReadonlyBinding(&f.dispatchReadonly, &f.enforceReadonlyRuntime, &f.enforceReadonlyOSSandbox,
		old.dispatchReadonly, old.enforceReadonlyRuntime, old.enforceReadonlyOSSandbox)
	if !f.boundaryConstraints.Equal(old.boundaryConstraints) {
		f.boundaryConstraints = proto.MergeBoundaryConstraints(f.boundaryConstraints, old.boundaryConstraints)
	}
	f.remoteAgent, f.visitor = f.remoteAgent || old.remoteAgent, f.visitor || old.visitor
	f.guestKind = cmp.Or(SpecificGuestKind(f.guestKind, old.guestKind), f.guestKind, old.guestKind)
	if old.guest != nil && (f.guest == nil || len(old.guest) == 0) { // RenewGuest may give a live guest other tools
		f.guest = slices.Clone(old.guest)
	}
}

// keepLoaded adds the restrictions of the hub's copy.
func (f *accessFields) keepLoaded(stored accessFields) {
	f.limit(stored.dispatchReadonly, stored.boundaryConstraints)
	f.bindReadonly(stored.enforceReadonlyRuntime, stored.enforceReadonlyOSSandbox)
	f.remoteAgent = f.remoteAgent || stored.remoteAgent
}

// keepLoadedGuest completes a guest that is not revoked with the hub's copy.
func (f *accessFields) keepLoadedGuest(stored accessFields) {
	if f.guest == nil && stored.guest != nil {
		f.guest = slices.Clone(stored.guest)
	}
	f.guestKind = cmp.Or(SpecificGuestKind(f.guestKind, stored.guestKind), f.guestKind, stored.guestKind)
	f.guestRoomID = cmp.Or(f.guestRoomID, stored.guestRoomID)
	f.revokedGuestRoomID = cmp.Or(f.revokedGuestRoomID, stored.revokedGuestRoomID)
}

// room is the room id a revocation closes: one revoked before goes first.
func (f *accessFields) room() string {
	return cmp.Or(strings.TrimSpace(f.revokedGuestRoomID), strings.TrimSpace(f.guestRoomID))
}

// revoke takes the guest's tools away for good.
func (f *accessFields) revoke(kind, roomID string) {
	f.guest, f.guestKind, f.guestRoomID, f.revokedGuestRoomID = []string{}, cmp.Or(kind, guestRevoked), "", roomID
}

// roomPlaceholder answers for a meeting room whose runtime session has no record: one on its way to a start, or, with
// no tools, a revoked one.
func roomPlaceholder(kind, roomID string, revoked bool) accessFields {
	f := accessFields{guestKind: kind, guestRoomID: roomID}
	if revoked {
		f.guest = []string{}
	}
	return f
}

// BoundaryConstraints is what session id is held to, on its record or pending until it has one.
func (s *Store) BoundaryConstraints(id string) *proto.BoundaryConstraints {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.rows[id]; ok {
		return v.access.boundaryConstraints.Clone()
	}
	return s.pendingBoundary.Get(id)
}

// SetBoundaryConstraints adds bc to what session id is held to: on its record, else pending until it has one.
func (s *Store) SetBoundaryConstraints(id string, bc *proto.BoundaryConstraints) {
	if s == nil || id == "" || !bc.Active() {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.rows[id]
	if !ok {
		s.pendingBoundary.Record(id, bc)
		s.mu.Unlock()
		return
	}
	s.pendingBoundary.Delete(id)
	v.access.boundaryConstraints = bc.Clone() // storeLocked adds the record's own
	s.storeAndUnlock(id, v)
}

// ContentTaint is what tainted session id, on its record or pending until it has one.
func (s *Store) ContentTaint(id string) *proto.ContentTaint {
	if s == nil || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.rows[id]; ok {
		return v.access.contentTaint.Clone()
	}
	return s.pendingTaint.Get(id)
}

// SetContentTaint adds ct to session id's taint or, without one, clears it: on its record, else pending until it has one.
func (s *Store) SetContentTaint(id string, ct *proto.ContentTaint, clear bool) {
	if s == nil || id == "" || (!ct.Active() && !clear) {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.rows[id]
	if !ok {
		s.pendingTaint.Record(id, ct, clear)
		s.mu.Unlock()
		return
	}
	s.pendingTaint.Delete(id)
	if ct.Active() {
		v.access.taint(ct)
	} else {
		v.access.clearTaint()
	}
	s.storeAndUnlock(id, v)
}

// AcceptRemote marks a branch of a remote agent's session, which is one too.
func (s *Store) AcceptRemote(id string) {
	s.update(id, func(v *row) bool { return v.access.markRemote(true) })
}

// ConfirmMeetingKind records that guest id was found to be a meeting's room.
func (s *Store) ConfirmMeetingKind(id string) {
	s.update(id, func(v *row) bool { v.access.guestKind = GuestMeeting; return true })
}

// AttestVisitor creates or re-affirms a visitor row for a fresh visitor token; assistant says it is a conversation, not
// an Agent the visitor started. An existing non-visitor row is a conflict
// and is left untouched; an existing visitor row is written once even when its values are unchanged. A revoked id never
// runs the change and therefore never reports a conflict.
func (s *Store) AttestVisitor(id, launcher, cwd string, assistant bool) (conflict bool) {
	initial := row{launch: launchedAt(launcher, cwd, time.Now().UTC()), access: visiting(true), send: runtimeAssistant(assistant)}
	s.updateOrCreate(id, initial, func(v *row) bool {
		conflict = !v.access.visitor
		return !conflict
	})
	return conflict
}

// NoteVisitorStart marks the resolved session id(s) of an unisolated visitor start. Pane resolution may map the asked
// id to a live placeholder, so WriteCurrent writes the current id and, when resolution changed meanwhile, the new id too.
// A row the before snapshot held as non-visitor conflicts; the conflict accumulates across both writes instead of
// stopping the second one. Revocation rejects the updateOrCreate writes inside the store.
func (s *Store) NoteVisitorStart(id, cwd, launcher string, before map[string]bool, resolve func(string) string) (conflict bool) {
	if id == "" {
		return false
	}
	panes.WriteCurrent(id, resolve, func(current string) {
		s.updateOrCreate(current, row{launch: launchedAt(launcher, cwd, time.Time{}), access: visiting(true)}, func(v *row) bool {
			known := !v.access.visitor && before[current]
			conflict, v.access.visitor = conflict || known, true
			return !known
		})
	})
	return conflict
}

// Visitors are the visitors' records.
func (s *Store) Visitors() map[string]View {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]View{}
	for id, v := range s.rows {
		if v.access.visitor {
			out[id] = View{id: id, row: v}
		}
	}
	return out
}

// NoteVisitorProcesses refreshes where each visitor session runs. visitorNotes serializes whole rounds; the record lock
// is held only to copy the values and again for each write. runsIn runs outside the record locks. A process string that
// changed since the copy is not overwritten, and a missing, replaced or revoked row writes nothing.
func (s *Store) NoteVisitorProcesses(runsIn func(id, kept string) string) {
	if s == nil || runsIn == nil {
		return
	}
	s.visitorNotes.Lock()
	defer s.visitorNotes.Unlock()
	for id, seen := range s.Visitors() {
		kept := seen.VisitorProcess()
		now := runsIn(id, kept)
		if now == kept {
			continue
		}
		s.update(id, func(v *row) bool {
			return setIf(&v.access.visitorProcess, now, v.access.visitorProcess == kept)
		})
	}
}
