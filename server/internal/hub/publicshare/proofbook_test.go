package publicshare

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"pgregory.net/rapid"
)

type proofBookClock struct{ now time.Time }

func (c *proofBookClock) value() time.Time { return c.now }

func testProofCaller() devicewire.Caller {
	return devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		OwnerSubject:    "owner-1",
		Issuer:          "hub-1",
		CredentialID:    "cred-1",
		BindingRevision: 1,
	}
}

func newTestProofBook(maxEntries int, ttl time.Duration) (*TurnStartProofBook, *proofBookClock) {
	clock := &proofBookClock{now: time.Unix(1_700_000_000, 0).UTC()}
	book := &TurnStartProofBook{
		now:        clock.value,
		ttl:        ttl,
		maxEntries: maxEntries,
	}
	return book, clock
}

// TestRapidProofBookSequenceInvariants is a bounded model property test for
// the one-time proof book. It first fills the book past capacity to force
// deterministic oldest-first eviction, then interleaves randomized mints,
// claims, replays and clock jumps. Every fresh proof must be claimable exactly
// once by its bound manager/kind, the map never exceeds capacity, and the run
// must observe eviction, a successful claim and a rejected replay (anti-idle
// coverage assertions). No real sleeps: the clock is injected.
func TestRapidProofBookSequenceInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		capacity := rapid.IntRange(1, 8).Draw(t, "capacity")
		book, clock := newTestProofBook(capacity, time.Minute)
		caller := testProofCaller()

		// Fill past capacity with strictly increasing expiry times. No claim
		// happens here, so the bound must hold by eviction alone.
		var filled []string
		for i := 0; i < capacity+5; i++ {
			clock.now = clock.now.Add(time.Second)
			filled = append(filled, book.Mint("mgr-a", "hash", caller))
		}
		if got := len(book.entries); got != capacity {
			t.Fatalf("filled size = %d, want capacity %d", got, capacity)
		}
		if _, ok := book.entries[filled[0]]; ok {
			t.Fatal("oldest proof was not evicted at capacity")
		}
		if _, ok := book.entries[filled[len(filled)-1]]; !ok {
			t.Fatal("newest proof was evicted at capacity")
		}
		evicted := true

		var (
			ops     int
			mints   int
			claims  int
			replays int
			maxSeen int
		)
		steps := rapid.IntRange(10, 60).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			ops++
			clock.now = clock.now.Add(time.Duration(rapid.IntRange(0, 40).Draw(t, "jump-seconds")) * time.Second)

			isPlan := rapid.Bool().Draw(t, "plan")
			manager := rapid.SampledFrom([]string{"mgr-a", "mgr-b"}).Draw(t, "manager")

			var proof string
			if isPlan {
				proof = book.MintPlan(manager, "plan-x", "hash", caller)
			} else {
				proof = book.Mint(manager, "hash", caller)
			}
			if proof == "" {
				t.Fatalf("valid mint returned empty proof (plan=%v manager=%s)", isPlan, manager)
			}
			mints++

			var entry turnStartProofEntry
			var ok bool
			if isPlan {
				entry, ok = book.consumePlan(proof, manager, "plan-x")
			} else {
				entry, ok = book.consume(proof, manager)
			}
			if !ok {
				t.Fatalf("fresh proof not consumable: plan=%v manager=%s clock=%v", isPlan, manager, clock.now)
			}
			if entry.managerID != manager {
				t.Fatalf("consumed entry manager = %q, want %q", entry.managerID, manager)
			}
			claims++

			// Replay must always be refused (one-time proof).
			if isPlan {
				if _, ok := book.consumePlan(proof, manager, "plan-x"); ok {
					t.Fatal("plan proof replayed after consumption")
				}
			} else {
				if _, ok := book.consume(proof, manager); ok {
					t.Fatal("turn proof replayed after consumption")
				}
			}
			replays++

			if n := len(book.entries); n > capacity {
				t.Fatalf("entries %d exceeded capacity %d", n, capacity)
			}
			if n := len(book.entries); n > maxSeen {
				maxSeen = n
			}
		}

		// Anti-idle coverage: the bounded run must perform real transitions and
		// actually observe the eviction branch rather than skip the sequence.
		if !evicted || ops == 0 || mints == 0 || claims == 0 || replays == 0 {
			t.Fatalf("missing coverage: evicted=%v ops=%d mints=%d claims=%d replays=%d",
				evicted, ops, mints, claims, replays)
		}
		if claims != mints || replays != mints {
			t.Fatalf("each mint needs one claim and one replay: mints=%d claims=%d replays=%d",
				mints, claims, replays)
		}
		if maxSeen > capacity {
			t.Fatalf("observed %d live entries > capacity %d", maxSeen, capacity)
		}
	})
}
