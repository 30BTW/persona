package record

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// paneFields is the terminal the session is recorded in. Only this file changes a field of it.
type paneFields struct {
	pane                 string
	paneRun              *time.Time // local to this node, a distinct identity per confirmed terminal launch
	reclaimedHerdr       bool
	personaTab           bool
	orcaTerminal         *recordwire.OrcaTerminal
	orcaBackendWorkspace bool // restored from the node's durable backend session index, never stored
}

// clone returns f with its own copy of everything it points to.
func (f paneFields) clone() paneFields {
	f.orcaTerminal = CloneDeep(f.orcaTerminal)
	return f
}

func decodePane(w wireRow) paneFields {
	return paneFields{
		pane:           w.Pane,
		reclaimedHerdr: w.ReclaimedHerdr,
		personaTab:     w.PersonaTab,
		orcaTerminal:   w.OrcaTerminal,
	}
}

func (f paneFields) encode(w *wireRow) {
	w.Pane = f.pane
	w.ReclaimedHerdr = f.reclaimedHerdr
	w.PersonaTab = f.personaTab
	w.OrcaTerminal = f.orcaTerminal
}

func openedIn(pane string) paneFields { return paneFields{pane: pane} }

// start records where a start put its Agent.
func (f *paneFields) start(at recordwire.StartHost) {
	f.pane, f.orcaTerminal, f.orcaBackendWorkspace = at.Pane, at.Owner, at.Backend
}

// wait records the pane a Codex waits in for its thread.
func (f *paneFields) wait(at recordwire.StartHost) {
	f.pane, f.orcaBackendWorkspace = at.Pane, at.Backend
}

// ownTab says whether the tab a start runs in is Persona's: the start opened it, or it was before and stays the same.
func (f *paneFields) ownTab(at recordwire.StartHost, prev paneFields) {
	if at.Tabbed {
		f.personaTab = !at.Adopted || prev.personaTab && prev.pane == f.pane
	}
}

func (f *paneFields) inheritCleared(old paneFields) { f.personaTab = old.personaTab }

// keepExisting keeps the terminal receipts of a session that stays in its pane.
func (f *paneFields) keepExisting(old paneFields) {
	if f.pane != old.pane {
		return
	}
	if f.orcaTerminal == nil {
		f.orcaTerminal = old.orcaTerminal
	}
	f.orcaBackendWorkspace = f.orcaBackendWorkspace || old.orcaBackendWorkspace
}

// keepRun keeps the confirmed run of the pane while the record still names the same launch in it.
func (f *paneFields) keepRun(old paneFields, sameLaunch bool) {
	f.paneRun = nil
	if f.pane != "" && old.pane == f.pane && sameLaunch {
		f.paneRun = old.paneRun
	}
}

func (f *paneFields) takeSwitch(from paneFields) { f.pane = from.pane }

func (f *paneFields) resumeIn(pane string) { f.pane = pane }

func (f *paneFields) markBackend() { f.orcaBackendWorkspace = true }

func (f *paneFields) moveTo(pane string) bool {
	if f.pane == pane {
		return false
	}
	f.pane, f.reclaimedHerdr, f.orcaTerminal = pane, false, nil
	return true
}

// leave takes the session out of pane, if it is still recorded there, and keeps what else is known of the terminal.
func (f *paneFields) leave(pane string) bool {
	if f.pane != pane {
		return false
	}
	f.pane = ""
	return true
}

// promoted puts a waiting row's Agent in pane under its thread; no receipt goes with it.
func (f *paneFields) promoted(pane string) { f.pane, f.orcaTerminal = pane, nil }

// runIn is moveTo for a session seen to run in pane at seen, zero when it was not.
func (v *row) runIn(pane string, seen time.Time) bool {
	moved := v.pane.moveTo(pane)
	return v.run.seen(seen.Unix()) || moved
}

// ConfirmPaneRun follows actual readiness. Neither a restored binding nor a
// provisional start proves that this node ran the session.
func (s *Store) ConfirmPaneRun(id, pane string, boot time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.rows[id]; ok && pane != "" && v.pane.pane == pane {
		v.pane.paneRun = NewPaneRun(boot).at
		s.rows[id] = v
	}
}

// PaneRun names one confirmed launch in a pane: two are the same only when they are the same confirmation, not when
// they happened at the same time. The zero value is none.
type PaneRun struct{ at *time.Time }

// NewPaneRun is a confirmation of a launch by the node that booted at boot.
func NewPaneRun(boot time.Time) PaneRun { return PaneRun{at: &boot} }

// PaneRun is the launch in the session's pane that this node confirmed.
func (v View) PaneRun() PaneRun { return PaneRun{at: v.row.pane.paneRun} }

// PaneReclaim is the identity of a finished run sampled before its pane closes; ReclaimPane compares it against the
// row inside the record lock so a late close cannot reclaim a different run.
type PaneReclaim struct {
	pane, incarnation, creation string
	started                     time.Time
	ran, stopAt                 int64
	cause                       proto.StopCause
	run                         *time.Time
}

// FinishedRun samples the reclaimable run of id from its row: none for a missing row, an empty pane or an Orca receipt.
func (s *Store) FinishedRun(id string) (PaneReclaim, bool) {
	v, ok := s.readRow(id)
	if !ok || v.pane.pane == "" || v.pane.orcaTerminal != nil {
		return PaneReclaim{}, false
	}
	return PaneReclaim{
		pane: v.pane.pane, incarnation: v.launch.incarnation, creation: v.launch.creationID,
		started: v.launch.startedAt, ran: v.run.ranAt, stopAt: v.run.stopCauseAt, cause: v.run.stopCause, run: v.pane.paneRun,
	}, true
}

// Detachable reports whether this run may be reclaimed in pane at the host boot and restart boundary.
func (r PaneReclaim) Detachable(pane string, boot, boundary time.Time) bool {
	return r.pane == pane && canDetachReclaimedHerdrPane(r.started, r.ran, r.run, r.cause, r.stopAt, boot, boundary)
}

func (r PaneReclaim) matches(v *row) bool {
	return v.pane.paneRun == r.run && v.pane.pane == r.pane && v.pane.orcaTerminal == nil &&
		v.launch.incarnation == r.incarnation && v.launch.creationID == r.creation &&
		v.launch.startedAt.Equal(r.started) && v.run.ranAt == r.ran &&
		v.run.stopCause == r.cause && v.run.stopCauseAt == r.stopAt
}

// ReclaimPane performs the post-close record check and pane-book release in one record-lock section. finish runs with
// the node lock and calls commit with the host-current check, the pane book and grants; the record lock and book lock
// are taken inside commit. The changed row is sent once after the node lock is released but before the persist lock is.
func (s *Store) ReclaimPane(ctx context.Context, id string, run PaneReclaim,
	finish func(commit func(current func() bool, book *panes.PaneBook, grants panes.GrantStore)),
) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var send func()
	finish(func(current func() bool, book *panes.PaneBook, grants panes.GrantStore) {
		send, _ = s.updateRecordLocked(id, nil, func(v *row) bool {
			if ctx.Err() != nil || !current() || !run.matches(v) || !book.ReleaseClosed(grants, run.pane, id) {
				return false
			}
			v.pane.pane, v.pane.reclaimedHerdr, v.pane.personaTab = "", true, false
			return true
		})
	})
	if send != nil {
		send()
	}
}

// DetachPane clears the pane binding of id through moveTo(""), which also drops the reclaimed and Orca receipt state;
// no row is created.
func (s *Store) DetachPane(id string) {
	s.update(id, func(v *row) bool { return v.pane.moveTo("") })
}

// LeaveSwitchPane clears only the pane of id while it still names the pane a switched-away session left; other
// pane-related state is kept. No row is created.
func (s *Store) LeaveSwitchPane(id, pane string) {
	s.update(id, func(v *row) bool { return v.pane.leave(pane) })
}

// MarkHerdrTab records that the record at id is the Persona-owned Herdr tab currently bound to pane; no row is created.
func (s *Store) MarkHerdrTab(id, pane string) {
	s.update(id, func(v *row) bool {
		if v.pane.pane != pane || v.pane.personaTab {
			return false
		}
		v.pane.personaTab = true
		return true
	})
}

// DropOrcaReceipt clears the Orca terminal receipt of a session that left pane while the record still names that pane;
// the pane itself is kept. No row is created.
func (s *Store) DropOrcaReceipt(id, pane string) {
	s.update(id, func(v *row) bool {
		if v.pane.pane != pane || v.pane.orcaTerminal == nil {
			return false
		}
		v.pane.orcaTerminal = nil
		return true
	})
}

// MarkOrcaTab records the Orca terminal receipt owner for the record at id while it stays bound to pane; the receipt is
// only set once. No row is created.
func (s *Store) MarkOrcaTab(id, pane string, owner recordwire.OrcaTerminal) {
	s.update(id, func(v *row) bool {
		if v.pane.pane != pane || v.pane.orcaTerminal != nil {
			return false
		}
		v.pane.orcaTerminal = &owner
		return true
	})
}

// RecordBinding lets the connection perform its pane-book bind under the node lock and record the same run on id's row
// while the persistence lock is held. The connection calls record once inside the node lock with the seen instant
// (zero when the session was not newly seen there); the returned previous binding drives the connection's follow-up.
func (s *Store) RecordBinding(id, pane string, bind func(record func(time.Time)) string) string {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var send func()
	previous := bind(func(seenAt time.Time) {
		send, _ = s.updateRecordLocked(id, nil, func(v *row) bool { return v.runIn(pane, seenAt) })
	})
	if send != nil {
		send()
	}
	return previous
}

// ObservePlacement reads the current pane book under the node lock and reports the pane's holder, the pane id's own
// placement and the seen instant to the storage callback, which writes the record while the persistence lock is held.
type ObservePlacement func(pane, id string, seen func() time.Time, found func(holder, at string, ran time.Time))

// stagePanePlacement writes the record move scan/handover observed: seed (nil for a plain move) is copied onto the
// target row, and each left id loses pane only while it still names it and is not the holder. The pane book is read
// through observe while the persistence lock is held; no node lock or write function escapes the store.
func (s *Store) stagePanePlacement(id, pane string, seed *row, transfer bool, left []string,
	seen func() time.Time, observe ObservePlacement,
) {
	var writes []func()
	stage := func(id string, initial *row, change func(v *row) bool) {
		if send, _ := s.updateRecordLocked(id, initial, change); send != nil {
			writes = append(writes, send)
		}
	}
	observe(pane, id, seen, func(holder, at string, ran time.Time) {
		if holder != id && !transfer {
			return
		}
		stage(id, &row{}, func(v *row) bool {
			if seed != nil {
				next := *seed
				next.pane.moveTo(at)
				*v, _ = s.preserveLocked(id, next)
				s.indexStartAlias(id, v.launch.launchTranscript)
			}
			return v.runIn(at, ran) || seed != nil
		})
		for _, old := range left {
			stage(old, nil, func(v *row) bool { return old != id && old != holder && v.pane.leave(pane) })
		}
	})
	for _, write := range writes {
		write()
	}
}

// RecordManualWait persists a user/manual Codex wait row onto the pane it waits in; nothing is written when the pane's
// current holder is another session. No row is created beyond the wait seed.
func (s *Store) RecordManualWait(w *panes.Wait, seen func() time.Time, observe ObservePlacement) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	seed := &row{launch: launchedAt("", w.Cwd(), w.Began())}
	s.stagePanePlacement(w.ID(), w.Pane(), seed, false, nil, seen, observe)
}

// RecordPaneMove persists a scan-observed pane move for id; left lists previous ids whose pane clears while it still
// names pane. No row is created when the holder is another session.
func (s *Store) RecordPaneMove(id, pane string, seen func() time.Time, observe ObservePlacement, left ...string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.stagePanePlacement(id, pane, nil, false, left, seen, observe)
}

// TransferPaneStart hands the start record under from to id on pane when the scan matched at scan time or the source
// row still names pane. It reads the latest source row under the persistence lock, appends from to the left ids, and
// returns false without writing when there is no qualifying source.
func (s *Store) TransferPaneStart(id, pane, from string, matchedAtScan bool, seen func() time.Time,
	observe ObservePlacement, left ...string,
) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	start, ok := s.readRow(from)
	if !ok || pane == "" || (!matchedAtScan && start.pane.pane != pane) {
		return false
	}
	start = start.clone()
	left = append(left, from)
	s.stagePanePlacement(id, pane, &start, true, left, seen, observe)
	return true
}

// PromoteWait turns a waiting row's pane over to thread in the pane book and moves the wait row's record onto the
// thread's id while the persistence lock is held. attach runs once with the node lock and calls promote synchronously;
// promote takes the record lock before the pane-book lock, so readers that see the new binding wait for the row update.
// The thread record is sent first, then the wait row's old pane is cleared, with no other write between them.
func (s *Store) PromoteWait(w *panes.Wait, thread string,
	attach func(promote func(book *panes.PaneBook, grants panes.GrantStore, now time.Time)),
) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var attached bool
	var writes []func()
	attach(func(book *panes.PaneBook, grants panes.GrantStore, now time.Time) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !book.Promote(grants, w, thread, now) {
			return
		}
		attached = true
		waitID := w.ID()
		old, had := s.rows[waitID]
		if !w.Manual() {
			next := old
			next.pane.promoted(w.Pane())
			if next, ok := s.preserveLocked(thread, next); ok {
				s.indexStartAlias(thread, next.launch.launchTranscript)
				writes = append(writes, s.sendLocked(s.storeLocked(thread, next)))
			}
		}
		if had && old.pane.pane != "" {
			old.pane.promoted("")
			writes = append(writes, s.sendLocked(s.storeLocked(waitID, old)))
		}
	})
	for _, write := range writes {
		if write != nil {
			write()
		}
	}
	return attached
}

// ForgetTab takes pane off every record that names it (Node.forgetPane).
func (s *Store) ForgetTab(pane string) {
	for _, id := range s.selectIDs(func(v *row) bool { return v.pane.pane == pane }) {
		s.update(id, func(v *row) bool { return v.pane.pane == pane && v.pane.moveTo("") }) // unless in another pane since
	}
}
