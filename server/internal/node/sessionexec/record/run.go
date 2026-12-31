package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// runFields is when the session was last seen running, why it stopped and what was observed of its process. Only this file changes a field of it.
type runFields struct {
	stopCause      proto.StopCause
	stopCauseAt    int64
	ranAt          int64
	ultracode      *recordwire.Ultracode
	codexGoalPause *recordwire.GoalPause
}

// clone returns f with its own copy of everything it points to.
func (f runFields) clone() runFields {
	f.ultracode = CloneDeep(f.ultracode)
	f.codexGoalPause = CloneDeep(f.codexGoalPause)
	return f
}

func decodeRun(w wireRow) runFields {
	return runFields{
		stopCause:      w.StopCause,
		stopCauseAt:    w.StopCauseAt,
		ranAt:          w.RanAt,
		ultracode:      w.Ultracode,
		codexGoalPause: w.CodexGoalPause,
	}
}

func (f runFields) encode(w *wireRow) {
	w.StopCause = f.stopCause
	w.StopCauseAt = f.stopCauseAt
	w.RanAt = f.ranAt
	w.Ultracode = f.ultracode
	w.CodexGoalPause = f.codexGoalPause
}

// RanAtEvery is how often a run that goes on is written to the record at most.
const RanAtEvery = 5 * time.Minute

// advanceStop writes the next monotonic stop version inside the record lock and returns it.
func (f *runFields) advanceStop(cause proto.StopCause, now time.Time) int64 {
	next, at := AdvanceStop(string(cause), now.UnixNano(), f.stopCauseAt)
	f.stopCause, f.stopCauseAt = proto.StopCause(next), at
	return at
}

// settleStop ends the stop a message goes in after, unless a newer one than at was recorded since.
func (f *runFields) settleStop(at int64) bool {
	if f.stopCauseAt != at || !f.stopCause.UserStopped() && f.stopCause != proto.StopRestart {
		return false
	}
	f.advanceStop(proto.StopUnknown, time.Now())
	return true
}

// seen notes that the session ran at ran (Unix seconds), never moving back.
func (f *runFields) seen(ran int64) bool {
	changed := ran > f.ranAt
	f.ranAt = max(f.ranAt, ran)
	return changed
}

func (f *runFields) resumeFrom(prev runFields) { f.ultracode = prev.ultracode }

// keepDuringRetry keeps an ultracode observation made since before was read.
func (f *runFields) keepDuringRetry(cur, before runFields) {
	if cur.ultracode != before.ultracode {
		f.ultracode = cur.ultracode
	}
}

// resetUnchanged drops an ultracode observation that is still the one before had.
func (f *runFields) resetUnchanged(before runFields) {
	if f.ultracode == before.ultracode {
		f.ultracode = nil
	}
}

func (f *runFields) keepExisting(old runFields) {
	f.codexGoalPause = old.codexGoalPause
	// A send can save its metadata after an interrupt recorded a newer Stop.
	if f.stopCauseAt < old.stopCauseAt {
		f.stopCause, f.stopCauseAt = old.stopCause, old.stopCauseAt
	}
	if f.ranAt == 0 {
		f.ranAt = old.ranAt // owned by ObserveRunning and RecordBinding
	}
}

func (f *runFields) keepLoaded(stored runFields) {
	if f.codexGoalPause == nil {
		f.codexGoalPause = stored.codexGoalPause
	}
}

// Ultracode is the stored ultracode observation of a session Persona started.
func (s *Store) Ultracode(id string) (recordwire.Ultracode, bool) {
	v, ok := s.readRow(id)
	if !ok || v.run.ultracode == nil {
		return recordwire.Ultracode{}, false
	}
	return *CloneDeep(v.run.ultracode), true
}

// SetUltracode changes the ultracode observation of a session Persona started and nothing else of its record, under
// the lock, so a copy read before another writer's change is never written back over it. A session without a record
// is not Persona's, or not loaded yet: nothing is written for it (false).
func (s *Store) SetUltracode(id string, seen recordwire.Ultracode) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.rows[id]
	if !ok {
		s.mu.Unlock()
		return false
	}
	v.run.ultracode = CloneDeep(&seen)
	s.storeAndUnlock(id, v)
	return true
}

// NoteCodexGoalPause stores the goal sync book's ownership proof; a release stays a non-nil record.
func (s *Store) NoteCodexGoalPause(id string, released bool, generation, digest string) {
	s.updateOrCreate(id, row{launch: launchedAt("codex", "", time.Time{})}, func(v *row) bool {
		v.run.codexGoalPause = &recordwire.GoalPause{Released: released, Generation: generation, Digest: digest}
		return true
	})
}

// ObserveRunning records a run at the sampled time, clearing a stale stop and the fresh-fork mark.
func (s *Store) ObserveRunning(id string, now time.Time) {
	s.update(id, func(v *row) bool {
		changed := v.lineage.ran()
		if v.run.stopCause != proto.StopUnknown {
			v.run.advanceStop(proto.StopUnknown, now)
			changed = true
		}
		if now.Unix()-v.run.ranAt >= int64(RanAtEvery/time.Second) {
			v.run.ranAt = now.Unix()
			changed = true
		}
		return changed
	})
}

// ObserveGatewayRun records a gateway error's later run on the same pane, even outside the ranAt frequency window.
func (s *Store) ObserveGatewayRun(id, pane string, updated time.Time) {
	s.update(id, func(v *row) bool {
		if !GatewayRunAllowed(string(v.run.stopCause), v.pane.pane, pane, v.run.stopCauseAt, v.run.ranAt,
			updated.UnixNano(), updated.Unix()) {
			return false
		}
		v.run.ranAt = time.Now().Unix()
		return true
	})
}

// StopAfterGateway records a gateway stop only while the original pane and the observed run still match the error.
func (s *Store) StopAfterGateway(id, pane string, updated time.Time, cause proto.StopCause) {
	s.update(id, func(v *row) bool {
		if !GatewayStopAllowed(string(v.run.stopCause), v.pane.pane, pane, v.run.stopCauseAt, v.run.ranAt,
			updated.UnixNano(), updated.Unix()) {
			return false
		}
		v.run.advanceStop(cause, time.Now())
		return true
	})
}

// Stopped records cause and returns its version and the replaced cause; the version never moves backwards. The clock
// is read inside the write, after the lock wait, so an input queued while waiting lands before the stop version.
func (s *Store) Stopped(id string, cause proto.StopCause) (at int64, was proto.StopCause) {
	s.update(id, func(v *row) bool {
		was = v.run.stopCause
		at = v.run.advanceStop(cause, time.Now())
		return true
	})
	return at, was
}

// RestoreStopCause puts cause back over the stop written at the version @at, unless the record moved on; the version
// still advances so the hub keeps the newer value. The clock is read after the match, inside the write.
func (s *Store) RestoreStopCause(id string, cause, written proto.StopCause, at int64) {
	s.update(id, func(v *row) bool {
		if v.run.stopCause != written || v.run.stopCauseAt != at {
			return false
		}
		v.run.advanceStop(cause, time.Now())
		return true
	})
}

// StopForRestart writes the planned Restart revision only when the row still has an unknown stop at the previous
// version and the same incarnation start. A newer explicit stop or generation change is not overwritten.
func (s *Store) StopForRestart(id string, started time.Time, previous, at int64) {
	s.update(id, func(v *row) bool {
		return v.launch.startedAt.Equal(started) && v.run.stopForRestart(previous, at)
	})
}

// ReplayRestart applies a restart receipt by its incarnation start (microseconds) and previous revision. It reports
// whether the row was actually written, so a missing/superseded row does not keep the receipt.
func (s *Store) ReplayRestart(id string, startedMicros, previous, at int64) (applied bool) {
	s.update(id, func(v *row) bool {
		applied = v.launch.startedAt.UnixMicro() == startedMicros && v.run.stopForRestart(previous, at)
		return applied
	})
	return applied
}

func (f *runFields) stopForRestart(previous, at int64) bool {
	if f.stopCause != proto.StopUnknown || f.stopCauseAt != previous {
		return false
	}
	f.stopCause, f.stopCauseAt = proto.StopRestart, at
	return true
}
