package record

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compaction/discussion"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// compactFields is the compactions of the conversation and what it is to be told after one. Only this file changes a field of it.
type compactFields struct {
	recoveryPending      string
	recoveryHookPending  bool
	discussionLedger     string
	compactProfile       compaction.CompactionProfile
	compactInstructions  string
	compaction           *proto.Compaction
	automaticCompacts    []recordwire.AutomaticCompact
	idleCompaction       *recordwire.IdleCompactionState
	agyIdleUncompactable *recordwire.AgyIdleMarker
	agyIdleCompacted     *recordwire.AgyIdleMarker
}

// clone returns f with its own copy of everything it points to.
func (f compactFields) clone() compactFields {
	f.compaction = CloneDeep(f.compaction)
	f.automaticCompacts = CloneSlice(f.automaticCompacts)
	f.idleCompaction = CloneDeep(f.idleCompaction)
	f.agyIdleUncompactable = CloneDeep(f.agyIdleUncompactable)
	f.agyIdleCompacted = CloneDeep(f.agyIdleCompacted)
	return f
}

func decodeCompact(w wireRow) compactFields {
	return compactFields{
		recoveryPending:      w.RecoveryPending,
		recoveryHookPending:  w.RecoveryHookPending,
		discussionLedger:     w.DiscussionLedger,
		compactProfile:       w.CompactProfile,
		compactInstructions:  w.CompactInstructions,
		compaction:           w.Compaction,
		automaticCompacts:    w.AutomaticCompacts,
		idleCompaction:       w.IdleCompaction,
		agyIdleUncompactable: w.AgyIdleUncompactable,
		agyIdleCompacted:     w.AgyIdleCompacted,
	}
}

func (f compactFields) encode(w *wireRow) {
	w.RecoveryPending = f.recoveryPending
	w.RecoveryHookPending = f.recoveryHookPending
	w.DiscussionLedger = f.discussionLedger
	w.CompactProfile = f.compactProfile
	w.CompactInstructions = f.compactInstructions
	w.Compaction = f.compaction
	w.AutomaticCompacts = f.automaticCompacts
	w.IdleCompaction = f.idleCompaction
	w.AgyIdleUncompactable = f.agyIdleUncompactable
	w.AgyIdleCompacted = f.agyIdleCompacted
}

// keepProfile keeps the compaction profile, with its instructions, of a record whose successor names none.
func (f *compactFields) keepProfile(prev compactFields) {
	if !f.compactProfile.Known() {
		f.compactProfile, f.compactInstructions = prev.compactProfile, prev.compactInstructions
	}
}

// keepExisting: older process snapshots cannot replace the
// idle clock, the latest compaction result, or the compaction latches.
func (f *compactFields) keepExisting(old compactFields) {
	f.idleCompaction, f.compaction = old.idleCompaction, old.compaction
	f.automaticCompacts = old.automaticCompacts
	f.discussionLedger = old.discussionLedger
	f.agyIdleUncompactable, f.agyIdleCompacted = old.agyIdleUncompactable, old.agyIdleCompacted
}

func (f *compactFields) keepLoaded(id string, stored compactFields) {
	f.discussionLedger = discussion.Reconcile(id, stored.discussionLedger, f.discussionLedger)
}

// startOver drops the marks of a conversation whose context was cleared.
func (f *compactFields) startOver() {
	f.automaticCompacts, f.compaction, f.idleCompaction = nil, nil, nil
	f.agyIdleUncompactable, f.agyIdleCompacted = nil, nil
}

// noteIdle stores the next idle clock when a rule says it changed.
func (f *compactFields) noteIdle(next recordwire.IdleCompactionState, changed bool) bool {
	if changed {
		f.idleCompaction = &next
	}
	return changed
}

// FinishCompaction moves a running compaction record to its terminal state once. It reports
// whether this call wrote that terminal record: a missing row, a revoked guest, a nil or
// already-ended compaction changes nothing, so a concurrent or repeated ending cannot
// overwrite the first terminal result.
func (s *Store) FinishCompaction(id, failure string) (ended bool) {
	s.update(id, func(v *row) bool {
		ended = FinishRunningCompaction(&v.compact.compaction, time.Now().UTC(), failure)
		return ended
	})
	return ended
}

// StartCompaction records a running in-place compaction generation for an existing or new row. The cwd is only
// filled when the row lacks one; the write always persists when a row exists or is created.
func (s *Store) StartCompaction(id, cwd string, at time.Time) {
	s.updateOrCreate(id, row{launch: launchedAt("", cwd, time.Time{})}, func(v *row) bool {
		v.compact.compaction = StartRunningCompaction(at)
		v.launch.setCwd(cwd, v.launch.cwd == "")
		return true
	})
}

// StartIdleCompaction records the idle compaction generation on the current row (it never creates one) and stamps
// the attempt in the same write for a current main or leader conversation that has not attempted yet.
func (s *Store) StartIdleCompaction(id string, at time.Time) {
	s.update(id, func(v *row) bool {
		v.compact.compaction = StartRunningCompaction(at)
		v.compact.noteIdle(StartIdleAttempt(v.compact.idleCompaction, v.send.managed(), at))
		return true
	})
}

// HealOnlyOverflow settles an overflow-only compaction, touching an existing row only, and returns its cwd.
func (s *Store) HealOnlyOverflow(id string, now time.Time) (cwd string) {
	s.update(id, func(v *row) bool {
		v.compact.compaction = HealedCompaction(v.compact.compaction, now)
		cwd = v.launch.cwd
		return true
	})
	return cwd
}

// BeginAutomaticCompact appends a pending attribution; repeated requests append rather than deduplicating.
func (s *Store) BeginAutomaticCompact(id string, after int, history string) {
	s.update(id, func(v *row) bool {
		v.compact.automaticCompacts = AppendPendingAutomaticCompact(v.compact.automaticCompacts, after, history)
		return true
	})
}

// BindAutomaticCompact binds every matching pending row in one write; an empty boundary or no match writes nothing.
func (s *Store) BindAutomaticCompact(id string, after int, history, boundary string) {
	s.update(id, func(v *row) bool {
		next, changed := BindAutomaticCompactBoundary(v.compact.automaticCompacts, after, history, boundary)
		if changed {
			v.compact.automaticCompacts = next
		}
		return changed
	})
}

// FinishAutomaticCompact drops all unresolved attributions, keeping rows that already bound a boundary.
func (s *Store) FinishAutomaticCompact(id string) {
	s.update(id, func(v *row) bool {
		v.compact.automaticCompacts = DropPendingAutomaticCompacts(v.compact.automaticCompacts)
		return true
	})
}

// NoteIdleCompactionInput records user activity on receipt, before typing/lifecycle locks that may be held
// by a background send waiting for compaction. A later replay cannot move it back.
//
// The role is manager-authoritative and persisted (main or leader); a request that merely
// carries an idle_compaction policy never opens the gate for an Inbox or ordinary side
// conversation. Main is admitted even without a policy (legacy managers keep its record).
func (s *Store) NoteIdleCompactionInput(id string, at time.Time, policy *assistantwire.IdleCompaction, user bool) {
	s.update(id, func(v *row) bool {
		return v.compact.noteIdle(NoteIdleInput(v.compact.idleCompaction, at, policy, user, v.send.managed()))
	})
}

// RecordIdleContext takes the last real main-model request (input plus both cache components),
// never result.usage/modelUsage's cumulative totals. A reduction restarts the idle interval;
// dropping below the threshold also rearms the attempt latch. Negative or implausible counts are
// ignored before taking the store lock.
func (s *Store) RecordIdleContext(id string, tokens int) {
	if tokens < 0 || !transcript.PlausibleContext(tokens, 0) {
		return
	}
	s.update(id, func(v *row) bool {
		return v.compact.noteIdle(RecordIdleContext(v.compact.idleCompaction, tokens, time.Now().UTC(), v.send.managed()))
	})
}

// ClaimIdleAttempt atomically applies the idle attempt latch and reports whether this delivery owns the compaction start.
func (s *Store) ClaimIdleAttempt(id string, c *assistantwire.IdleCompaction, now time.Time) (start bool) {
	s.update(id, func(v *row) bool {
		start = v.compact.noteIdle(ClaimIdleAttempt(v.compact.idleCompaction, c, now, v.compact.compaction, v.send.managed()))
		return start
	})
	return start
}

func (f compactFields) agyIdleMarkers() AgyIdleMarkers {
	markedAt := func(m *recordwire.AgyIdleMarker) *time.Time {
		if m == nil {
			return nil
		}
		return &m.RowUpdatedAt
	}
	return NewAgyIdleMarkers(markedAt(f.agyIdleUncompactable), markedAt(f.agyIdleCompacted))
}

// AgyIdleMarkers are the two watermarks of session id, none for a nil store or an unknown id.
func (s *Store) AgyIdleMarkers(id string) AgyIdleMarkers {
	if s == nil {
		return AgyIdleMarkers{}
	}
	v, _ := s.Get(id)
	return v.row.compact.agyIdleMarkers()
}

// ObserveAgyIdle applies the agy compactor marker observation to the two persisted watermarks in one
// write. It never creates a row and ignores an empty id, a nil store or a sample that asks for no change.
func (s *Store) ObserveAgyIdle(id string, sample AgyIdleObservation) {
	if s == nil || id == "" || sample == (AgyIdleObservation{}) {
		return
	}
	marker := func(set bool, at time.Time) *recordwire.AgyIdleMarker {
		if !set {
			return nil
		}
		return &recordwire.AgyIdleMarker{RowUpdatedAt: at}
	}
	s.update(id, func(v *row) bool {
		f := &v.compact
		next, changed := f.agyIdleMarkers().Observe(sample)
		if !changed {
			return false
		}
		if sample.ClearsUnreadable() || sample.SetsUnreadable() {
			f.agyIdleUncompactable = marker(next.Unreadable(), next.UnreadableAt())
		}
		if sample.ClearsCompacted() || sample.SetsCompacted() {
			f.agyIdleCompacted = marker(next.Compacted(), next.CompactedAt())
		}
		return true
	})
}

// SaveCompactInstructions stores the hub-attested profile and instructions when they differ.
func (s *Store) SaveCompactInstructions(id string, profile compaction.CompactionProfile, instructions string) {
	s.update(id, func(v *row) bool {
		changed := setIf(&v.compact.compactProfile, profile, true)
		return setIf(&v.compact.compactInstructions, instructions, true) || changed
	})
}

// AttestCompactOrigin records the launch origin and visitor decision a cold compaction resolved, creating the row
// only when it is missing and filling an empty cwd.
func (s *Store) AttestCompactOrigin(id, launcher, cwd, origin string, known, visitor bool) {
	s.updateOrCreate(id, row{launch: launchedAt(launcher, cwd, time.Time{}), access: visiting(visitor)}, func(v *row) bool {
		v.send.comeFrom(origin, known)
		v.access.setVisitor(visitor)
		v.launch.setCwd(cwd, v.launch.cwd == "")
		return true
	})
}

// ContextCompacted replaces the opening record after compaction and advances the recovery number
// unless a hook-generated recovery is still pending.
func (s *Store) ContextCompacted(id string, newID func() string) {
	s.update(id, func(v *row) bool {
		f := &v.compact
		opening, recovery, hookPending := ContextCompactedNext(v.send.opening, v.access.isolated(), f.recoveryPending, f.recoveryHookPending, newID)
		v.send.reopen(opening)
		f.recoveryPending, f.recoveryHookPending = recovery, hookPending
		return true
	})
}

// BeginHookRecovery generates a number only while none exists and sets the hook latch in one write.
// Claude can run SessionStart before its compact_boundary reaches the stream reader, so the latch
// records that this number came from the hook ahead of the boundary.
func (s *Store) BeginHookRecovery(id string, newID func() string) {
	s.update(id, func(v *row) bool {
		next, hookPending, changed := BeginHookRecovery(v.compact.recoveryPending, newID)
		if changed {
			v.compact.recoveryPending, v.compact.recoveryHookPending = next, hookPending
		}
		return changed
	})
}

// HookRecoveryDelivered clears the number only for the matching delivered checkpoint.
func (s *Store) HookRecoveryDelivered(id, checkpoint string) {
	s.update(id, func(v *row) (changed bool) {
		v.compact.recoveryPending, changed = DeliverHookRecovery(v.compact.recoveryPending, checkpoint)
		return changed
	})
}

// ContextDelivered consumes a matching recovery number and independently clears the wait for a first message.
func (s *Store) ContextDelivered(id, recovery, checkpoint string) {
	s.update(id, func(v *row) bool {
		next, awaiting, changed := DeliverContext(v.compact.recoveryPending, recovery, checkpoint, v.send.awaitingFirstMessage)
		v.compact.recoveryPending = next
		v.send.await(awaiting)
		return changed
	})
}

// RecordDiscussion validates and stores a captured discussion ledger; identical content is accepted
// but not written. A missing/revoked row or any mismatch returns false.
func (s *Store) RecordDiscussion(ctx context.Context, id, prior, next, incarnation string) (accepted bool) {
	s.update(id, func(v *row) (write bool) {
		accepted, write = DiscussionCommitAllowed(ctx, s.loading != nil, v.compact.discussionLedger, prior,
			v.compact.compactProfile, v.access.guest != nil, v.segment.segmentRetired, v.launch.incarnation, incarnation, next)
		if write {
			v.compact.discussionLedger = next
		}
		return write
	})
	return accepted
}
