package record

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// segmentFields is the segment the conversation runs in, its accepted inputs and its background tasks. Only this file changes a field of it.
type segmentFields struct {
	segmentOperation string
	segmentRetired   bool
	retiredAtEpoch   int64
	minSegmentEpoch  int64
	segmentInputs    []string
	tasks            []string
}

// clone returns f with its own copy of everything it points to.
func (f segmentFields) clone() segmentFields {
	f.segmentInputs = CloneSlice(f.segmentInputs)
	f.tasks = CloneSlice(f.tasks)
	return f
}

func decodeSegment(w wireRow) segmentFields {
	return segmentFields{
		segmentOperation: w.SegmentOperation,
		segmentRetired:   w.SegmentRetired,
		retiredAtEpoch:   w.RetiredAtEpoch,
		minSegmentEpoch:  w.MinSegmentEpoch,
		segmentInputs:    w.SegmentInputs,
		tasks:            w.Tasks,
	}
}

func (f segmentFields) encode(w *wireRow) {
	w.SegmentOperation = f.segmentOperation
	w.SegmentRetired = f.segmentRetired
	w.RetiredAtEpoch = f.retiredAtEpoch
	w.MinSegmentEpoch = f.minSegmentEpoch
	w.SegmentInputs = f.segmentInputs
	w.Tasks = f.tasks
}

func (f *segmentFields) state() SegmentState {
	return SegmentState{found: true, retired: f.segmentRetired, minEpoch: f.minSegmentEpoch, retiredAt: f.retiredAtEpoch}
}

// retire ends the segment at epoch, unless epoch is below the fence.
func (f *segmentFields) retire(epoch int64) (stale bool) {
	retiredAt, stale := RetireEpoch(epoch, f.minSegmentEpoch, f.retiredAtEpoch)
	if !stale {
		f.segmentRetired, f.retiredAtEpoch = true, retiredAt
	}
	return stale
}

// raiseFence keeps the higher of two fences: neither mark ever falls.
func (f *segmentFields) raiseFence(prev segmentFields) {
	f.retiredAtEpoch = max(f.retiredAtEpoch, prev.retiredAtEpoch)
	f.minSegmentEpoch = max(f.minSegmentEpoch, prev.minSegmentEpoch)
}

// tidyInputs drops double and surplus receipts from a list another node or a start sent.
func (f *segmentFields) tidyInputs() {
	if len(f.segmentInputs) > 0 {
		f.segmentInputs = MergeSegmentInputs(nil, f.segmentInputs)
	}
}

func (f *segmentFields) keepExisting(old segmentFields) {
	f.segmentRetired = old.segmentRetired
	f.segmentOperation = cmp.Or(old.segmentOperation, f.segmentOperation)
	if len(old.segmentInputs) > 0 {
		f.segmentInputs = old.segmentInputs
	} else {
		f.tidyInputs()
	}
}

// keepLoaded completes f with the hub's copy, whose receipts are the older ones.
func (f *segmentFields) keepLoaded(stored segmentFields) {
	f.segmentOperation = cmp.Or(f.segmentOperation, stored.segmentOperation)
	if len(stored.segmentInputs) > 0 {
		f.segmentInputs = MergeSegmentInputs(stored.segmentInputs, f.segmentInputs)
	}
}

// takeSwitch adds the receipts a launcher switch wrote on another connection.
func (f *segmentFields) takeSwitch(from segmentFields) {
	if len(from.segmentInputs) > 0 {
		f.segmentInputs = MergeSegmentInputs(f.segmentInputs, from.segmentInputs)
	}
}

// keepDuringRetry keeps background tasks that changed since before was read.
func (f *segmentFields) keepDuringRetry(cur, before segmentFields) {
	if !slices.Equal(cur.tasks, before.tasks) {
		f.tasks = slices.Clone(cur.tasks)
	}
}

// resetUnchanged drops background tasks that are still the ones before had.
func (f *segmentFields) resetUnchanged(before segmentFields) {
	if slices.Equal(f.tasks, before.tasks) {
		f.tasks = nil
	}
}

// PrepareSegment records operation as the generation that prepared id's segment. It writes even when the same
// operation is already stored, and reports whether the row exists: a missing or revoked row writes nothing and the
// caller reports a missing generation instead of creating a row.
func (s *Store) PrepareSegment(id, operation string) bool {
	return s.update(id, func(v *row) bool {
		v.segment.segmentOperation = operation
		return true
	})
}

// RememberSegmentInput appends one accepted client message id to the segment's input list. An empty or duplicate id
// writes nothing; a new id writes once and the list keeps its newest capped entries.
func (s *Store) RememberSegmentInput(id, client string) {
	s.update(id, func(v *row) (changed bool) {
		v.segment.segmentInputs, changed = AppendSegmentInput(v.segment.segmentInputs, client)
		return changed
	})
}

// MergeSegmentInputs unions receipts snapshotted outside the write lock with the list current under it. Merging the
// snapshot into the current value keeps receipts accepted meanwhile instead of overwriting them with a stale snapshot.
func (s *Store) MergeSegmentInputs(id string, accepted []string) {
	s.update(id, func(v *row) bool {
		merged := MergeSegmentInputs(v.segment.segmentInputs, accepted)
		if slices.Equal(v.segment.segmentInputs, merged) {
			return false
		}
		v.segment.segmentInputs = merged
		return true
	})
}

// SegmentState reads the segment retired flag and epoch fence in one record lock. A missing row returns the zero
// value, whose Found is false.
func (s *Store) SegmentState(id string) SegmentState {
	if s == nil || id == "" {
		return SegmentState{}
	}
	v, ok := s.readRow(id)
	if !ok {
		return SegmentState{}
	}
	return v.segment.state()
}

// SealSegment retires a segment after an activation and raises its minimum epoch. The high-water mark only rises and
// the retirement's own epoch is untouched; writing the same values still persists once. A missing row is a no-op.
func (s *Store) SealSegment(id string, superseded int64) {
	s.update(id, func(v *row) bool {
		v.segment.segmentRetired = true
		v.segment.minSegmentEpoch = max(v.segment.minSegmentEpoch, superseded)
		return true
	})
}

// RetireSegment performs the retirement commit once the caller has verified the idle process under the process
// owner's locks and holds P. whileIdle runs synchronously and calls commit only after that verification; a false
// result means the process was busy or replaced and nothing is written. The fence is rechecked against the row current
// under R inside commit, so a seal that landed first makes it stale. The returned persist callback runs after the
// process and N locks are released but still under P, and the real stored row is notified once.
func (s *Store) RetireSegment(id string, epoch int64, whileIdle func(commit func()) bool) (busy, stale bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	var send func()
	commit := func() {
		send, _ = s.updateRecordLocked(id, nil, func(v *row) bool {
			stale = v.segment.retire(epoch)
			return !stale
		})
	}
	if !whileIdle(commit) {
		return true, false
	}
	if send != nil {
		send()
	}
	return false, stale
}

// RestoreSegment clears the retired flag when epoch passes the fence current under the write lock. It returns stale
// when the epoch is below the fence and writes nothing then; a missing row or one that is not retired is success with
// no write. Neither epoch mark falls and no notification is emitted.
func (s *Store) RestoreSegment(id string, epoch int64) (stale bool) {
	s.update(id, func(v *row) bool {
		if stale = v.segment.state().Stale(epoch, true); stale {
			return false
		}
		return setIf(&v.segment.segmentRetired, false, true)
	})
	return stale
}

// SetAssistantTasks puts the background tasks of l's conversation on its record.
func (s *Store) SetAssistantTasks(l recordwire.AssistantLaunch, tasks []string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.setAssistantTasksPersistLocked(l, tasks)
}

func (s *Store) setAssistantTasksPersistLocked(l recordwire.AssistantLaunch, tasks []string) {
	s.changePersistLocked(string(l.ID), nil, func(v *row) bool {
		filled := v.launch.fill(l.Launcher, l.Cwd)
		if slices.Equal(v.segment.tasks, tasks) && !filled {
			return false
		}
		v.segment.tasks = slices.Clone(tasks)
		return true
	})
}

// CommitProcessTasks is the only way a process's list reaches its record: apply runs once, under the lock that orders
// what the hub is sent, which comes before every lock apply takes and is the only one held as the record is written, so
// lists reach the hub in the order they were committed. recorded says whether the conversation has a record. apply
// returns the list and the conversation it is of, whether to save it, and here: that the process is still on
// this connection. Nothing is saved for one that is not, and the caller asks the connection it moved to.
func (s *Store) CommitProcessTasks(id string, apply func(recorded bool) (launch recordwire.AssistantLaunch, tasks []string, save, here bool)) (here bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	_, recorded := s.readRow(id)
	launch, tasks, save, here := apply(recorded)
	if save {
		s.setAssistantTasksPersistLocked(launch, tasks)
	}
	return here
}

// ClearStoppedTasks clears the tasks of the conversations take names, which stopped before this connection had their
// records.
func (s *Store) ClearStoppedTasks(take func() []recordwire.AssistantLaunch) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	for _, stopped := range take() {
		s.setAssistantTasksPersistLocked(stopped, nil)
	}
}

// ForgetToldTasks clears the lost tasks the conversation was just told about (recoverAssistantTasks), only while the
// record still holds them: what the woken conversation re-armed in the meantime is its new list and stays.
func (s *Store) ForgetToldTasks(id string, told []string) {
	s.update(id, func(v *row) bool {
		if !slices.Equal(v.segment.tasks, told) {
			return false
		}
		v.segment.tasks = nil
		return true
	})
}

// SegmentInputReceiptCap bounds the accepted-input list persisted on a segment record: the newest receipts are kept.
const SegmentInputReceiptCap = 64

// AppendSegmentInput appends client to list unless it is empty or already present, keeping the newest
// SegmentInputReceiptCap entries. It never mutates list.
func AppendSegmentInput(list []string, client string) ([]string, bool) {
	if client == "" || slices.Contains(list, client) {
		return list, false
	}
	next := make([]string, 0, min(len(list)+1, SegmentInputReceiptCap))
	if len(list) >= SegmentInputReceiptCap {
		next = append(next, list[len(list)-(SegmentInputReceiptCap-1):]...)
	} else {
		next = append(next, list...)
	}
	return append(next, client), true
}

// MergeSegmentInputs returns the union of older then newer without sorting. Duplicates keep their first position and
// the result is bounded by the same cap as AppendSegmentInput. Neither input slice is shared or mutated.
func MergeSegmentInputs(older, newer []string) []string {
	var out []string
	for _, id := range older {
		out, _ = AppendSegmentInput(out, id)
	}
	for _, id := range newer {
		out, _ = AppendSegmentInput(out, id)
	}
	return out
}

// SegmentState is the storage projection a segment operation reads under the record lock. Found is false when the row
// is absent; the zero value is the state of a missing record.
type SegmentState struct {
	found     bool
	retired   bool
	minEpoch  int64
	retiredAt int64
}

// NewSegmentState builds a segment projection for a stored row.
func NewSegmentState(found, retired bool, minEpoch, retiredAt int64) SegmentState {
	return SegmentState{found: found, retired: retired, minEpoch: minEpoch, retiredAt: retiredAt}
}

// Found reports whether the segment's record exists.
func (s SegmentState) Found() bool { return s.found }

// Retired reports whether the segment is currently retired.
func (s SegmentState) Retired() bool { return s.retired }

// Stale reports whether epoch names a generation the record no longer accepts. An epoch of zero (an older manager) is
// never refused. An epoch below the minimum comes from a manager that lost its lease to an activation (a GC pause or a
// late packet), which the caller refuses as conversation_retired. A restore additionally cannot name an epoch below
// the one retirement recorded.
func (s SegmentState) Stale(epoch int64, restore bool) bool {
	return epoch > 0 && (epoch < s.minEpoch || restore && epoch < s.retiredAt)
}

// RetireEpoch returns the retirement high-water mark and whether epoch is below the current minimum fence. The
// retirement flag itself is a constant the caller sets; the fence comparison is the judgment this rule owns.
func RetireEpoch(epoch, minEpoch, retiredAt int64) (retiredAtOut int64, stale bool) {
	return max(retiredAt, epoch), SegmentState{minEpoch: minEpoch}.Stale(epoch, false)
}

// StaleModelFingerprint marks a model reset to the launcher default.
const StaleModelFingerprint = "launcher-default"

// ClearStaleModel reports whether the persisted model still names badModel on the same launcher (an empty launcher on
// either side matches). The cleared field values are constants the caller writes; the returned bit is the actual
// clear, never the row-existence bit.
func ClearStaleModel(model, launcher, rowLauncher, badModel string) bool {
	if model != badModel {
		return false
	}
	return launcher == "" || rowLauncher == "" || launcher == rowLauncher
}
