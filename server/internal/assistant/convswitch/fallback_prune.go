package convswitch

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func preparationRefused(item ConversationSwitchItem) bool {
	return item.Outcome == Refused && (item.Reason == "preparation refused" || item.Reason == proto.TurnErrorNotLoggedIn)
}

func (q Intent) RefusedLaunchers(state ConversationSwitchState, machine string) map[string]time.Time {
	refused := make(map[string]time.Time)
	for _, batch := range state.Batches {
		outage := batch.MachineFallback
		if outage == nil || q.machine == nil || outage.SourceMachine != q.machine.SourceMachine || !outage.OfflineSince.Equal(q.machine.OfflineSince) {
			continue
		}
		for _, item := range batch.Items {
			name := item.Target.Launcher
			if item.Target.Machine == machine && item.operation().ref == q.scope && preparationRefused(item) && batch.CreatedAt.After(refused[name]) {
				refused[name] = batch.CreatedAt
			}
		}
	}
	return refused
}

func (state *ConversationSwitchState) SettleMachineFallbacks(now time.Time, offlineSince func(string) (time.Time, bool), wake func(string, string)) bool {
	changed := false
	state.Batches = slices.DeleteFunc(state.Batches, func(batch ConversationSwitchBatch) bool {
		outage := batch.MachineFallback
		if outage == nil || !ItemsSettled(batch.Items) {
			return false
		}
		if !outage.Drained {
			for _, item := range batch.Items {
				if item.Outcome == Switched {
					wake(item.Machine, item.ConversationID)
				}
			}
			outage.Drained, changed = true, true
		}
		if now.Sub(batch.CreatedAt) <= 7*24*time.Hour {
			return false
		}
		if slices.ContainsFunc(batch.Items, preparationRefused) {
			if since, ok := offlineSince(outage.SourceMachine); ok && since.Equal(outage.OfflineSince) {
				return false
			}
		}
		changed = true
		return true
	})
	return changed
}

// LimitFallbackKeep is how long a finished fallback and its restore stay in the switch state.
const LimitFallbackKeep = 7 * 24 * time.Hour

// PruneLimitFallbacks forgets finished fallbacks older than LimitFallbackKeep, with their restores once those
// settled. A batch someone asked for is never pruned here.
func PruneLimitFallbacks(state *ConversationSwitchState, now time.Time) bool {
	old := map[string]bool{}
	for _, b := range state.Batches {
		if b.Fallback != nil && b.Fallback.Done && now.Sub(b.CreatedAt) > LimitFallbackKeep {
			old[b.ID] = true
		}
	}
	if len(old) == 0 {
		return false
	}
	settled := func(b ConversationSwitchBatch) bool {
		for _, item := range b.Items {
			if item.Outcome != Switched && item.Outcome != Refused {
				return false
			}
		}
		return true
	}
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b ConversationSwitchBatch) bool {
		if b.RestoreOf != "" && old[b.RestoreOf] {
			return settled(b)
		}
		return old[b.ID] && !restorePending(*state, b.ID, settled)
	})
	return len(state.Batches) != before
}

// restorePending reports whether the batch restoring id is still under way; it is kept, and so is the fallback it
// restores.
func restorePending(state ConversationSwitchState, id string, settled func(ConversationSwitchBatch) bool) bool {
	for _, b := range state.Batches {
		if b.RestoreOf == id && !settled(b) {
			return true
		}
	}
	return false
}
