package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// rewindFields is the rewind the next message goes on from and the messages it took back. Only this file changes a field of it.
type rewindFields struct {
	pendingRewindAnchor  string
	pendingRewindCutUUID string
	pendingRewindReset   bool
	pendingRewindCut     *assistantwire.RewindCut
	rewindCuts           []assistantwire.RewindCut
	rewindHeld           []assistantwire.RewindHeld
}

// clone returns f with its own copy of everything it points to.
func (f rewindFields) clone() rewindFields {
	f.pendingRewindCut = CloneDeep(f.pendingRewindCut)
	f.rewindCuts = CloneSlice(f.rewindCuts)
	f.rewindHeld = CloneHeldMessages(f.rewindHeld)
	return f
}

func decodeRewind(w wireRow) rewindFields {
	return rewindFields{
		pendingRewindAnchor:  w.PendingRewindAnchor,
		pendingRewindCutUUID: w.PendingRewindCutUUID,
		pendingRewindReset:   w.PendingRewindReset,
		pendingRewindCut:     w.PendingRewindCut,
		rewindCuts:           w.RewindCuts,
		rewindHeld:           w.RewindHeld,
	}
}

func (f rewindFields) encode(w *wireRow) {
	w.PendingRewindAnchor = f.pendingRewindAnchor
	w.PendingRewindCutUUID = f.pendingRewindCutUUID
	w.PendingRewindReset = f.pendingRewindReset
	w.PendingRewindCut = f.pendingRewindCut
	w.RewindCuts = f.rewindCuts
	w.RewindHeld = f.rewindHeld
}

// goOn is a message going in: what the pending rewind left out is settled.
func (f *rewindFields) goOn() {
	f.rewindCuts = SettleCuts(f.rewindCuts, f.pendingRewindCut, f.pendingRewindReset)
	f.pendingRewindAnchor, f.pendingRewindCutUUID, f.pendingRewindReset, f.pendingRewindCut = "", "", false, nil
}

// AcceptInput records in one write what an input settles by going in: the stop before it, the rewind it went on from
// (rewound) and, when it is a held one, its place among them. Two writes would let a restart between them send it twice.
// An interrupt can be recorded before it takes the typing lock, so a stop newer than previousStopAt stays.
func (s *Store) AcceptInput(id string, previousStopAt int64, rewound bool, held assistantwire.RewindHeldID) {
	s.update(id, func(v *row) bool {
		stop := v.run.settleStop(previousStopAt)
		if rewound {
			v.rewind.goOn()
		}
		var wasHeld bool
		v.rewind.rewindHeld, wasHeld = DropHeld(v.rewind.rewindHeld, held)
		return stop || rewound || wasHeld
	})
}

// SaveRewind records the rewind plan describes, from which the next input goes on, and the messages it took back.
func (s *Store) SaveRewind(id, cwd string, plan transcript.RewindPlan, back []assistantwire.RewindHeld) {
	from, last, keep := plan.Cut()
	s.updateOrCreate(id, row{launch: launchedAt("", cwd, time.Time{})}, func(v *row) bool {
		f := &v.rewind
		v.launch.setCwd(cwd, v.launch.cwd == "")
		f.pendingRewindCutUUID, f.pendingRewindReset, f.pendingRewindAnchor = plan.TargetUUID(), plan.FirstMessage(), ""
		if !f.pendingRewindReset {
			f.pendingRewindAnchor = plan.AnchorUUID()
		}
		// An earlier rewind, with no message since: this one need not cover it.
		f.rewindCuts, f.pendingRewindCut = SettleCuts(f.rewindCuts, f.pendingRewindCut, false), nil
		if last != "" {
			f.pendingRewindCut = &assistantwire.RewindCut{From: from, Last: last, Keep: keep}
		}
		f.rewindHeld = Hold(f.rewindHeld, CloneHeldMessages(back), newUUID)
		return true
	})
}

// HoldInputs keeps the messages that go in again after a rewind, behind any that still wait for that.
func (s *Store) HoldInputs(id string, back []assistantwire.RewindHeld) {
	s.update(id, func(v *row) bool {
		v.rewind.rewindHeld = Hold(v.rewind.rewindHeld, CloneHeldMessages(back), newUUID)
		return len(back) > 0
	})
}

// The held messages (sessionassistant.HeldRecords). A read waits for a write that is on its way to the hub.

// NextHeld is the first message of conversation id still to be sent.
func (s *Store) NextHeld(id string) (m assistantwire.RewindHeld, ok bool) {
	s.update(id, func(v *row) (named bool) {
		v.rewind.rewindHeld, named = NameHeld(v.rewind.rewindHeld, newUUID)
		m, ok = NextHeld(v.rewind.rewindHeld)
		return named
	})
	if ok {
		m.Images = CloneSlice(m.Images)
	}
	return m, ok
}

// HeldMessages are the messages a rewind took back from conversation id.
func (s *Store) HeldMessages(id string) (held []assistantwire.RewindHeld) {
	s.update(id, func(v *row) bool { held = CloneHeldMessages(v.rewind.rewindHeld); return false })
	return held
}

// FailedHeld notes that a try of the message failed and says whether it is given up.
func (s *Store) FailedHeld(id string, message assistantwire.RewindHeldID, started time.Time, reason string, final bool) (over bool) {
	s.update(id, func(v *row) (changed bool) {
		v.rewind.rewindHeld, changed, over = FailHeld(v.rewind.rewindHeld, message, started, time.Now(), reason, final)
		return changed
	})
	return over
}

// DropHeld forgets a message that went in.
func (s *Store) DropHeld(id string, message assistantwire.RewindHeldID) {
	s.update(id, func(v *row) (dropped bool) {
		v.rewind.rewindHeld, dropped = DropHeld(v.rewind.rewindHeld, message)
		return dropped
	})
}

// HasRewound says the node remembers a rewind the conversation's transcript has to be read with.
func (v View) HasRewound() bool {
	return v.row.rewind.pendingRewindCutUUID != "" || len(v.row.rewind.rewindCuts) > 0
}

// RestoreRewound applies the remembered rewinds to f, just read; it says whether anything was left out.
func (v View) RestoreRewound(f *transcript.File) bool {
	return f.RestoreRewinds(v.RewindCuts(), v.PendingRewindCut(), v.PendingRewindCutUUID())
}
