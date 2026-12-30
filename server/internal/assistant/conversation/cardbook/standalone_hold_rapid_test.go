package cardbook

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidStandaloneHoldInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const (
			hold    = 5 * time.Minute
			busyMax = time.Hour
		)
		holds := NewHolds(hold, busyMax, 2)
		notDead := func(string) bool { return false }

		bounded := rapid.Bool().Draw(rt, "bounded")
		unattended := rapid.Bool().Draw(rt, "unattended")
		expirySec := rapid.Int64Range(90, 10800).Draw(rt, "expirySec")
		isInternalQ := rapid.Bool().Draw(rt, "isInternalQ")

		var b Book
		var ix proto.Interaction
		if isInternalQ {
			ix = question("ix_rapid")
			ix.ToolName = "ask_user"
		} else {
			ix = permission("ix_rapid")
		}
		ix.ExpiresAt = start.Add(time.Duration(expirySec) * time.Second)
		c := put(&b, ix)

		rev := NewReview("", "mac", "rev")
		if bounded {
			rev = rev.For(hold, 30*time.Second)
		}
		if unattended {
			rev = rev.Unattended()
		}
		if _, got := b.RouteReview(ix, rev, start); got != RouteAttached {
			rt.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		if unattended {
			c.route.MarkDeliveredAt(start, false)
		}

		initialUntil := c.route.StandaloneUntil()
		heldAt := c.route.Held()
		safetyLine := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
		maxBusyUntil := ix.ExpiresAt
		if bounded {
			if cap := heldAt.Add(busyMax); cap.Before(maxBusyUntil) {
				maxBusyUntil = cap
			}
			if safetyLine.Before(maxBusyUntil) {
				maxBusyUntil = safetyLine
			}
		}

		now := start
		shownCount := 0
		releasedExplicitly := false
		var releasedAt time.Time
		steps := rapid.IntRange(4, 16).Draw(rt, "steps")

		for i := 0; i < steps; i++ {
			stepSec := rapid.Int64Range(-120, 900).Draw(rt, "stepSec")
			candNow := now.Add(time.Duration(stepSec) * time.Second)
			if candNow.Before(start) {
				candNow = start
			}
			now = candNow
			action := rapid.IntRange(0, 5).Draw(rt, "action")

			switch action {
			case 0, 1: // busy tick
				working := &sessionList{state: map[string]string{c.route.At(): stateWorking}}
				if c.route == nil {
					continue
				}
				prevSince := c.route.Since()
				out := b.AdvanceOverdue(now, holds, working, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					if shownCount > 1 {
						rt.Fatalf("card shown more than once (%d)", shownCount)
					}
					if !now.Before(ix.ExpiresAt) {
						rt.Fatalf("expired card shown at %v (ExpiresAt=%v)", now, ix.ExpiresAt)
					}
					continue
				}
				if c.route == nil {
					continue
				}
				// Normal pause must never change Held or rewind Since.
				if !c.route.Held().Equal(heldAt) {
					rt.Fatalf("pause mutated Held: got %v, want %v", c.route.Held(), heldAt)
				}
				if c.route.Since().Before(prevSince) {
					rt.Fatalf("busy tick rewound Since from %v to %v at now=%v", prevSince, c.route.Since(), now)
				}
				if releasedExplicitly && now.Before(ix.ExpiresAt) {
					rt.Fatalf("explicitly released card was re-held at %v (releasedAt=%v until=%v)", now, releasedAt, c.route.StandaloneUntil())
				}
				if bounded && !now.Before(safetyLine) && now.Before(ix.ExpiresAt) {
					rt.Fatalf("bounded card stayed held past safetyLine %v at busy now=%v (ExpiresAt=%v)", safetyLine, now, ix.ExpiresAt)
				}
				until := c.route.StandaloneUntil()
				if until.After(ix.ExpiresAt) {
					rt.Fatalf("StandaloneUntil %v exceeded ExpiresAt %v", until, ix.ExpiresAt)
				}
				if bounded && until.After(maxBusyUntil) && until.After(initialUntil) {
					rt.Fatalf("bounded StandaloneUntil %v exceeded cap %v (initial=%v held=%v busyMax=%v expires=%v)",
						until, maxBusyUntil, initialUntil, heldAt, busyMax, ix.ExpiresAt)
				}
				// During any active pause extension before expiry, the wake must remain bound; once explicitly
				// released, the old wake must never bind even on an out-of-order earlier timestamp.
				if now.Before(ix.ExpiresAt) {
					w := NewWake(ix.ID, c.route.At(), ix.CreatedAt, c.route.RoutedAt(), false)
					_, ok := b.Woken(w, now)
					if releasedExplicitly && ok {
						rt.Fatalf("Woken returned true after explicit release (now=%v releasedAt=%v)", now, releasedAt)
					}
					if !releasedExplicitly && now.Before(until) && !ok {
						rt.Fatalf("Woken returned false while still held (now=%v until=%v)", now, until)
					}
				}

			case 2: // idle tick
				if c.route == nil {
					continue
				}
				idle := &sessionList{state: map[string]string{c.route.At(): "idle"}}
				out := b.AdvanceOverdue(now, holds, idle, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					if shownCount > 1 {
						rt.Fatalf("card shown more than once (%d)", shownCount)
					}
					if !now.Before(ix.ExpiresAt) {
						rt.Fatalf("expired card shown at %v (ExpiresAt=%v)", now, ix.ExpiresAt)
					}
				} else if releasedExplicitly && now.Before(ix.ExpiresAt) {
					rt.Fatalf("explicitly released card was not shown while idle at %v (releasedAt=%v)", now, releasedAt)
				}

			case 3: // explicit failed unattended release
				if c.route == nil || !unattended || releasedExplicitly {
					continue
				}
				w := NewWake(ix.ID, c.route.At(), ix.CreatedAt, c.route.RoutedAt(), false)
				if _, carried, rel := b.AfterWake(w, true, now); carried && rel {
					releasedExplicitly = true
					releasedAt = now
				}

			case 4: // failed Transfer + busy tick + UndoTransfer
				if c.route == nil || shownCount > 0 || releasedExplicitly {
					continue
				}
				before := c.route.Snapshot()
				failed := b.Transfer("xfer_next", now, func(todo, _ string, _ proto.Interaction) string { return "todo-rapid" })
				if len(failed.Moves) == 0 {
					continue
				}
				busy := &sessionList{state: map[string]string{"xfer_next": stateWorking}}
				// Advance slightly while busy; a pause alone must not block UndoTransfer.
				out := b.AdvanceOverdue(now.Add(time.Second), holds, busy, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					continue
				}
				b.UndoTransfer(failed)
				if !reflect.DeepEqual(c.route.Snapshot(), before) {
					rt.Fatalf("UndoTransfer failed after busy tick: got %+v, want %+v", c.route.Snapshot(), before)
				}

			case 5: // failed TakeOver + busy tick + PutBack
				if c.route == nil || shownCount > 0 || releasedExplicitly || !now.Before(c.route.StandaloneUntil()) || !now.Before(ix.ExpiresAt) {
					continue
				}
				before := c.route.Snapshot()
				oldAt := c.route.At()
				w := NewWake(ix.ID, oldAt, ix.CreatedAt, c.route.RoutedAt(), false)
				found, _, taken := b.TakeOver(w, ix, "mac", NewReviewer("main_take", "mac", ""), "mac", b.Ownership(), now, func(a, b string) bool { return a == b })
				if found != TakeoverQueue {
					rt.Fatalf("TakeOver while still held (now=%v until=%v) = %v, want TakeoverQueue", now, c.route.StandaloneUntil(), found)
				}
				busy := &sessionList{state: map[string]string{"main_take": stateWorking}}
				out := b.AdvanceOverdue(now.Add(time.Second), holds, busy, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					continue
				}
				b.PutBack(taken)
				if !reflect.DeepEqual(c.route.Snapshot(), before) {
					rt.Fatalf("PutBack failed after busy tick: got %+v, want %+v", c.route.Snapshot(), before)
				}
			}

			if c.route == nil {
				break
			}
		}
	})
}
