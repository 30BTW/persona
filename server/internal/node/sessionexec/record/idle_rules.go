//persona:layer library
package record

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartRunningCompaction builds the running generation record for a compaction start.
func StartRunningCompaction(at time.Time) *proto.Compaction {
	return &proto.Compaction{State: proto.CompactionRunning, StartedAt: at}
}

// FillEmptyCwd returns fallback when current is empty.
func FillEmptyCwd(current, fallback string) string {
	if current == "" {
		return fallback
	}
	return current
}

// FinishRunningCompaction replaces a running record with its terminal copy. It reports whether
// this call wrote the terminal record; nil or non-running records are left untouched.
func FinishRunningCompaction(compaction **proto.Compaction, now time.Time, failure string) bool {
	c := *compaction
	if c == nil || c.State != proto.CompactionRunning {
		return false
	}
	*compaction = FinishCompaction(c, now, failure)
	return true
}

// ApplyHealedOverflow settles an overflow-only compaction record, leaving a nil record untouched
// only in the sense that HealedCompaction builds the done record from it (the row still exists).
func ApplyHealedOverflow(compaction **proto.Compaction, now time.Time) {
	*compaction = HealedCompaction(*compaction, now)
}

// StartIdleAttempt stamps one attempt on the idle clock when the conversation is managed and the
// clock has not attempted yet. It returns the next clock and whether it changed.
func StartIdleAttempt(current *recordwire.IdleCompactionState, managed bool, at time.Time) (next recordwire.IdleCompactionState, changed bool) {
	if !managed || current == nil || current.Attempted {
		return recordwire.IdleCompactionState{}, false
	}
	next = *current
	next.Retried = next.Attempted
	next.Attempted = true
	next.AttemptStartedAt = at
	return next, true
}

// NoteIdleInput applies a user or policy receipt to the idle clock. It never mutates current and
// reports whether the resulting clock differs.
func NoteIdleInput(current *recordwire.IdleCompactionState, at time.Time, policy *assistantwire.IdleCompaction, user, managed bool) (next recordwire.IdleCompactionState, changed bool) {
	if !managed {
		return recordwire.IdleCompactionState{}, false
	}
	a := recordwire.IdleCompactionState{Since: at}
	if current != nil {
		a = *current
	}
	if policy != nil && a.Policy != *policy && !at.Before(a.Since) {
		a.Policy, a.Since = *policy, at
		resetIdleAttempt(&a)
	}
	if user && at.After(a.Since) {
		a.Since = at
		resetIdleAttempt(&a)
	}
	if current != nil && a == *current {
		return a, false
	}
	return a, true
}

// RecordIdleContext applies a real token count. A decrease restarts the interval and, below the
// threshold, rearms the attempt latch. It writes nothing for unmanaged rows (side chats and
// older managers), matching the root role gate.
func RecordIdleContext(current *recordwire.IdleCompactionState, tokens int, now time.Time, managed bool) (next recordwire.IdleCompactionState, changed bool) {
	if !managed || current == nil {
		return recordwire.IdleCompactionState{}, false
	}
	if current.Tokens == tokens {
		return *current, false
	}
	a := *current
	if tokens < a.Tokens {
		a.Since = now
		if tokens < a.Policy.ContextTokens {
			resetIdleAttempt(&a)
		}
	}
	a.Tokens = tokens
	return a, true
}

// ClaimIdleAttempt evaluates the idle latch and, on a hit, records the attempt. claimed is false
// when the clock is unmanaged, missing, not due, or its failed generation is not retry-eligible.
func ClaimIdleAttempt(current *recordwire.IdleCompactionState, policy *assistantwire.IdleCompaction, now time.Time, run *proto.Compaction, managed bool) (next recordwire.IdleCompactionState, claimed bool) {
	if !managed || current == nil {
		return recordwire.IdleCompactionState{}, false
	}
	if current.Since.IsZero() || now.Sub(current.Since) < time.Duration(policy.IdleMinutes)*time.Minute || current.Tokens < policy.ContextTokens {
		return *current, false
	}
	if current.Attempted && !RetryEligible(current.Retried, current.AttemptStartedAt, run, now) {
		return *current, false
	}
	a := *current
	a.Retried = a.Attempted
	a.Attempted, a.AttemptStartedAt = true, now
	return a, true
}

func resetIdleAttempt(a *recordwire.IdleCompactionState) {
	a.Attempted, a.AttemptStartedAt, a.Retried = false, time.Time{}, false
}

// ContextCompactedNext applies the post-compaction opening replacement and recovery-number branch.
// It returns the next recovery number and hook-pending bit; newID runs only when a new number is needed.
func ContextCompactedNext(opening *OpeningRecord, guestOrVisitor bool, recovery string, hookPending bool, newID func() string) (nextOpening *OpeningRecord, nextRecovery string, nextHookPending bool) {
	nextOpening = MarkOpeningCompacted(opening, guestOrVisitor)
	if hookPending {
		return nextOpening, recovery, false
	}
	return nextOpening, newID(), hookPending
}

// BeginHookRecovery reports whether a new hook recovery number was generated and the latch set.
func BeginHookRecovery(recovery string, newID func() string) (nextRecovery string, hookPending bool, changed bool) {
	if recovery != "" {
		return recovery, false, false
	}
	return newID(), true, true
}

// DeliverHookRecovery clears the number only when it matches the delivered checkpoint.
func DeliverHookRecovery(recovery, checkpoint string) (next string, changed bool) {
	if recovery != checkpoint {
		return recovery, false
	}
	return "", true
}

// DeliverContext clears a current recovery number when block and id are present and independently
// clears AwaitingFirstMessage; changed reports any field change.
func DeliverContext(recovery, blockRecovery, checkpoint string, awaitingFirst bool) (nextRecovery string, nextAwaiting bool, changed bool) {
	nextRecovery, nextAwaiting = recovery, awaitingFirst
	if blockRecovery != "" && checkpoint != "" && recovery == checkpoint {
		nextRecovery = ""
		changed = true
	}
	if awaitingFirst {
		nextAwaiting = false
		changed = true
	}
	return nextRecovery, nextAwaiting, changed
}

// DiscussionCommitAllowed is the validation performed while holding the record lock for a captured
// discussion ledger. accepted is true when all preconditions hold, including unchanged content;
// write is false for identical content even though accepted.
func DiscussionCommitAllowed(ctx context.Context, loading bool, ledger, prior string, profile compaction.CompactionProfile, guest bool, retired bool, incarnation, expected, next string) (accepted, write bool) {
	if ctx.Err() != nil || loading || ledger != prior || profile != compaction.Discussion() || guest || retired || incarnation != expected {
		return false, false
	}
	if ledger == next {
		return true, false
	}
	return true, true
}

// ApplyOriginAttestation writes the cold-start origin decision and fills an empty cwd.
func ApplyOriginAttestation(origin *string, known *bool, visitor *bool, cwd *string, originValue string, knownValue, visitorValue bool, cwdValue string) {
	*origin, *known, *visitor = originValue, knownValue, visitorValue
	*cwd = FillEmptyCwd(*cwd, cwdValue)
}

// ApplyCompactPolicy writes the supervision instructions, role and style, filling an empty cwd.
func ApplyCompactPolicy(instructions *string, role *assistantwire.SupervisionRole, style *string, cwd *string, instructionsValue string, roleValue assistantwire.SupervisionRole, styleValue, cwdValue string) {
	*instructions, *role, *style = instructionsValue, roleValue, styleValue
	*cwd = FillEmptyCwd(*cwd, cwdValue)
}

// SaveCompactInstructions reports whether the profile/instructions pair changed and writes it.
func SaveCompactInstructions(profile *compaction.CompactionProfile, instructions *string, nextProfile compaction.CompactionProfile, nextInstructions string) bool {
	if *profile == nextProfile && *instructions == nextInstructions {
		return false
	}
	*profile, *instructions = nextProfile, nextInstructions
	return true
}

// AppendPendingAutomaticCompact appends a fresh pending attribution without deduplicating.
func AppendPendingAutomaticCompact(records []recordwire.AutomaticCompact, after int, history string) []recordwire.AutomaticCompact {
	return append(slices.Clone(records), NewAutomaticCompact(after, history))
}
