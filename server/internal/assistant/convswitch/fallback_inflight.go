package convswitch

import "context"

// StateLimitFallbackInFlight reports whether state has an active, uncompleted limit-fallback
// batch for (machine, sid). It reuses item.pending() (Queued, Switching, Ready) and also treats
// a Switched batch whose first continuation has not yet been accepted as in flight.
func StateLimitFallbackInFlight(state ConversationSwitchState, machine, sid string, sameMachine func(a, b string) bool) bool {
	if sameMachine == nil {
		sameMachine = func(a, b string) bool { return a == b }
	}
	for _, batch := range state.Batches {
		if batch.Fallback == nil || batch.Fallback.Done || len(batch.Items) != 1 {
			continue
		}
		item := batch.Items[0]
		if !sameMachine(item.Machine, machine) || item.ConversationID != sid {
			continue
		}
		if item.pending() || (item.Outcome == Switched && !batch.Fallback.Continued) {
			return true
		}
	}
	return false
}

// LimitFallbackSnapshot reads whether a limit-fallback switch is currently in flight for
// (machine, sid) alongside the switch book's revision token for commit-time revalidation.
// On store errors or concurrent commits during the read it fails closed (inFlight = true).
func (c *Component) LimitFallbackSnapshot(ctx context.Context, machine, sid string) (inFlight bool, rev uint64) {
	if c.host.Store() == nil {
		return false, 0
	}
	book := &c.conversationSwitches
	rev = book.revision()
	state, _, err := c.Load(ctx)
	if err != nil {
		return true, rev
	}
	if rev2 := book.revision(); rev2 != rev {
		return true, rev2
	}
	return StateLimitFallbackInFlight(state, machine, sid, c.sameMachine), rev
}

// LimitFallbackCommitAllowed rechecks that no switch batch committed since seenRev and that
// no limit-fallback switch is in flight for (machine, sid). It fails closed on store errors.
// Because assistant.relay and assistant.conversation_switches are stored under separate keys,
// this is an optimistic commit-time revalidation rather than a cross-key atomic mutex.
func (c *Component) LimitFallbackCommitAllowed(ctx context.Context, machine, sid string, seenRev uint64) bool {
	if c.host.Store() == nil {
		return true
	}
	if c.conversationSwitches.revision() != seenRev {
		return false
	}
	state, _, err := c.Load(ctx)
	if err != nil {
		return false
	}
	if c.conversationSwitches.revision() != seenRev {
		return false
	}
	return !StateLimitFallbackInFlight(state, machine, sid, c.sameMachine)
}
