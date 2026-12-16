package convswitch

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// What the conversation switch book keeps of the automatic batches the fallbacks open: the mark each batch carries
// (the usage-limit fallback's, limit_fallback.go; the cross-machine failover's, machine_fallback.go; the idle
// fresh_segment rotation's, internal/assistant/autofresh), and what the book reads of a usage-limit fallback's mark
// itself: when it is due again, whether its continuation is still to hand over and which epoch its forward switch left.

// LimitFallbackRecheck: how long a restore waits again while its original launcher still shows a failure with no later
// reset known, or its plan could not be read.
const LimitFallbackRecheck = 15 * time.Minute

func (c *Component) AgyFallbackHandoffPending(ctx context.Context, machine, sid string, epoch int64) bool {
	state, _, err := c.Load(ctx)
	if err != nil {
		return false
	}
	for _, batch := range state.Batches {
		if batch.Fallback == nil || batch.Fallback.Done || batch.Fallback.Continued || len(batch.Items) != 1 {
			continue
		}
		item := batch.Items[0]
		if item.Machine == machine && item.ConversationID == sid && proto.IsAgyAccountLauncher(item.Before.Launcher) &&
			((item.Outcome == Queued || item.Outcome == Switching) && item.ExpectedEpoch == epoch ||
				(item.Outcome == Switching || item.Outcome == Switched) && item.EpochAfter() == epoch) {
			return true
		}
	}
	return false
}

func (state ConversationSwitchState) LimitFallbackBlocked(machine, sid string, now, failedAt time.Time) string {
	for _, batch := range state.Batches {
		if batch.Fallback == nil || len(batch.Items) != 1 || batch.Items[0].Machine != machine || batch.Items[0].ConversationID != sid {
			continue
		}
		refused := batch.Items[0].Outcome == Refused
		switch {
		case !batch.Fallback.Done && !refused:
			return "already on a backup launcher, or about to be"
		case refused && !failedAt.IsZero() && batch.Fallback.FailedTurnAt.Equal(failedAt):
			return "a backup launcher could not take this failed turn"
		case refused && now.Before(batch.Fallback.ResetsAt):
			return "a backup launcher could not take it for this limit: it waits for the reset"
		}
	}
	return ""
}

// ConversationSwitchFallback marks a backup launcher batch with one stopped conversation.
type ConversationSwitchFallback struct {
	// PickRevision is the one write this operation may make from its planned
	// choice. Zero is a legacy batch without proof of ownership.
	PickRevision int64 `json:"pick_revision,omitempty"`
	// ResetsAt is the quota reset reported by the stopped turn, or zero for a gateway failure.
	ResetsAt time.Time `json:"resets_at"`
	// RestoreAt is when to recheck the original launcher for a return.
	RestoreAt time.Time `json:"restore_at"`
	// FailedTurnAt fences a model-route or gateway fallback to its failed turn, including a refused switch or a queued replay.
	FailedTurnAt time.Time `json:"failed_turn_at,omitzero"`
	// ReturnRepeats counts quick recurrences after automatic returns.
	ReturnRepeats int `json:"return_repeats,omitempty"`
	// ContinueID is the continuation's client_msg_id. Continued: it was handed over, the owner spoke first, or it
	// was given up after limitFallbackContinueTries tries.
	ContinueID    string `json:"continue_id"`
	Continued     bool   `json:"continued,omitempty"`
	ContinueTries int    `json:"continue_tries,omitempty"`
	// RestoreBatch is the batch that restores this one, once made. Done: nothing more to do (restore made, nothing
	// moved, or nothing left to restore).
	RestoreBatch string `json:"restore_batch,omitempty"`
	Done         bool   `json:"done,omitempty"`
}

// ConversationSwitchMachineFallback marks a batch opened by automatic cross-machine failover.
type ConversationSwitchMachineFallback struct {
	SourceMachine string `json:"source_machine"`
	TargetMachine string `json:"target_machine"`
	Drained       bool   `json:"drained,omitempty"`
}

// ConversationSwitchAutoFresh marks a rotation initiated by idle policy or a failed compaction.
type ConversationSwitchAutoFresh struct {
	Reason       string     `json:"reason,omitempty"`
	Settled      bool       `json:"settled,omitempty"`
	CompactionAt *time.Time `json:"compaction_at,omitempty"`
}

// A return must still own the successful forward choice, including when a
// later selection has exactly the same execution and epoch.
func (s SwitchSnapshot) ownsFallback(ctx context.Context, m SwitchModels, state *ConversationSwitchState, forwardID string) bool {
	for i := range state.Batches {
		b := &state.Batches[i]
		if b.ID != forwardID {
			continue
		}
		if b.Fallback == nil || len(b.Items) != 1 || b.Fallback.PickRevision == 0 {
			return false
		}
		item := b.Items[0]
		return item.Outcome == Switched && item.Phase == "accepted" && item.operation().ref == s.logical &&
			item.OperationID != "" && item.OperationID == s.pick.OperationID && item.Level == s.pick.Level &&
			item.EpochAfter() == s.epoch && s.pick.Epoch == s.epoch && s.pick.SegmentID == s.segment &&
			s.pick.Revision == b.Fallback.PickRevision && m.SameExecutionNow(ctx, s.execution, item.Target)
	}
	return false
}

// limitFallbackPending: a fallback batch still has its continuation to hand over, which no item state shows.
func limitFallbackPending(state ConversationSwitchState) bool {
	for _, b := range state.Batches {
		if fb := b.Fallback; fb != nil && !fb.Done && !fb.Continued && len(b.Items) == 1 &&
			(b.Items[0].Outcome == Switching || b.Items[0].Outcome == Switched) {
			return true
		}
	}
	return false
}

// limitFallbackDeadline bounds how long a forward switch can wait in the busy queue.
func (b ConversationSwitchBatch) limitFallbackDeadline() time.Time {
	if !b.Fallback.FailedTurnAt.IsZero() {
		return b.CreatedAt.Add(LimitFallbackRecheck)
	}
	return b.Fallback.ResetsAt
}

// limitFallbackDue is the earliest restore or queued-switch deadline, or zero when none waits.
func limitFallbackDue(state ConversationSwitchState) time.Time {
	var due time.Time
	for _, b := range state.Batches {
		fb := b.Fallback
		if fb == nil || fb.Done || len(b.Items) != 1 {
			continue
		}
		at := fb.RestoreAt
		if b.Items[0].Outcome == Queued {
			at = b.limitFallbackDeadline()
		}
		if due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due
}
