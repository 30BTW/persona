package cardpolicy

import "time"

// What one routing tick does with a card at a rung: AskCardHold returns one of these.
const (
	// HoldWait keeps the card at this rung because its hold has not run out.
	HoldWait = iota
	// HoldPause keeps the card at a busy rung without counting the elapsed time.
	HoldPause
	// HoldMove hands the card one rung up (or reminds the last rung).
	HoldMove
)

// ChainExpirySafety is how long before a chain card's expiry an undelivered rung stops waiting and moves up. It covers
// a tick interval and the relay send, leaving the next rung a final chance while the card is still answerable.
const ChainExpirySafety = 2 * time.Minute

// AskCardHold decides askTick's handling of a card at one rung: HoldWait, HoldPause or HoldMove. shown is whether
// the rung has actually seen it: delivered for a chain card, shown in its turn for a to-do card. An undelivered card
// gets the busy pause only while its rung is working and, for a chain card, its relay has not failed. A chain card
// also moves once less than ChainExpirySafety remains before expiry, even on a busy rung, so it cannot expire while
// its hold is paused.
func AskCardHold(now, held, since, expiresAt time.Time, chain, shown, busy, deliveryFailed bool,
	holdFor, busyMax time.Duration) int {
	if !shown {
		if chain && !expiresAt.IsZero() && !now.Add(ChainExpirySafety).Before(expiresAt) {
			return HoldMove
		}
		if busy && (!chain || !deliveryFailed) && now.Sub(held) < busyMax {
			return HoldPause
		}
	}
	if now.Sub(since) < holdFor {
		return HoldWait
	}
	return HoldMove
}
