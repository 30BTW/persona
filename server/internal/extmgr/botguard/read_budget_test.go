package botguard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestExactReadReplyKey(t *testing.T) {
	exact46 := strings.Repeat("a", MaxUUID-4)
	over47 := strings.Repeat("a", MaxUUID-3)
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"rd-abc_123:0", "rd-abc_123:0"},
		{exact46, exact46},
		{over47, ""},
		{"bad space", ""},
		{"bad/slash", ""},
		{"bad.dot", ""},
		{"bad\nline", ""},
	} {
		if got := ExactReadReplyKey(tc.in); got != tc.want {
			t.Errorf("ExactReadReplyKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReserveReadReplyWindowAndCap(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// Reserve 8 distinct keys.
	var slots []ReadReplySlot
	replies := 0
	for i := 1; i <= ReadRepliesMax; i++ {
		key := "rd-k" + string(rune('0'+i))
		next, nr, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, key, false, t0)
		if !ok || reused || nr != i || len(next) != i {
			t.Fatalf("slot %d: ok=%v reused=%v nr=%d len=%d", i, ok, reused, nr, len(next))
		}
		slots, replies = next, nr
	}

	// Retry 8th key at 59m59s (within 1h window): succeeds without charging even at cap.
	next, nr, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(time.Hour-time.Second))
	if !ok || !reused || nr != ReadRepliesMax || len(next) != ReadRepliesMax {
		t.Fatalf("retry at 59m59s: ok=%v reused=%v nr=%d len=%d", ok, reused, nr, len(next))
	}

	// Same key on different in_thread route at cap: refused.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", true, t0.Add(time.Minute)); ok {
		t.Fatal("different in_thread route at cap must be refused")
	}

	// At exact 1h boundary (expired): refused at cap.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(time.Hour)); ok {
		t.Fatal("expired key at 1h boundary must not reuse slot at cap")
	}

	// Negative clock skew (now < at): must not extend window.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(-time.Second)); ok {
		t.Fatal("negative clock skew must not match reservation")
	}

	// Expired reservation on non-full source: prunes stale slot and charges a new one.
	single, r1, reused, ok := ReserveReadReply(nil, 0, ReadRepliesMax, "rd-old", false, t0)
	if !ok || reused || r1 != 1 {
		t.Fatalf("initial reserve: ok=%v reused=%v r=%d", ok, reused, r1)
	}
	after, r2, reused, ok := ReserveReadReply(single, r1, ReadRepliesMax, "rd-old", false, t0.Add(time.Hour+time.Second))
	if !ok || reused || r2 != 2 || len(after) != 1 || !after[0].at.Equal(t0.Add(time.Hour+time.Second)) {
		t.Fatalf("after 1h expiry: ok=%v reused=%v r=%d slots=%+v", ok, reused, r2, after)
	}

	// JSON round-trip and CloneReadReplies isolation.
	raw, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []ReadReplySlot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || decoded[0] != after[0] {
		t.Fatalf("json round-trip: got %+v, want %+v", decoded, after)
	}
	cloned := CloneReadReplies(after)
	cloned[0].key = "mutated"
	if after[0].key == "mutated" {
		t.Fatal("CloneReadReplies shared backing array")
	}
}

func TestReserveReadReplyRapidProperties(t *testing.T) {
	type routeKey struct {
		key      string
		inThread bool
	}
	isValidExactKey := func(s string) bool {
		if s == "" || len(s) > MaxUUID-4 {
			return false
		}
		for i := 0; i < len(s); i++ {
			b := s[i]
			if !((b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == ':' || b == '_' || b == '-') {
				return false
			}
		}
		return true
	}
	keyPool := []string{
		"",
		"rd-a",
		"rd-b",
		"rd-c",
		"rd-d",
		"rd-e",
		"rd-f",
		"rd-g",
		"rd-h",
		"rd-i",
		strings.Repeat("k", MaxUUID-4),
		strings.Repeat("k", MaxUUID-3),
		"bad/slash",
		"bad space",
		"bad.dot",
	}

	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := base
		initReplies := rapid.IntRange(0, ReadRepliesMax+2).Draw(rt, "init_replies")
		replies := initReplies

		// Independent reference model: tracks active reservations as a list matching age rules.
		type refSlot struct {
			route routeKey
			at    time.Time
		}
		var slots []ReadReplySlot
		var refSlots []refSlot
		seedCount := rapid.IntRange(0, min(initReplies, ReadRepliesMax)).Draw(rt, "seed_slots")
		for i := range seedCount {
			k := rapid.SampledFrom([]string{"rd-a", "rd-b", "rd-c", "rd-seed"}).Draw(rt, "seed_key")
			inThread := rapid.Bool().Draw(rt, "seed_thread")
			var at time.Time
			switch rapid.IntRange(0, 3).Draw(rt, "seed_age_kind") {
			case 0:
				at = time.Time{} // zero timestamp: never active
			case 1:
				at = base.Add(-time.Duration(rapid.IntRange(0, 3599).Draw(rt, "seed_active_s")) * time.Second)
			case 2:
				at = base.Add(-time.Hour - time.Duration(rapid.IntRange(0, 600).Draw(rt, "seed_expired_s"))*time.Second)
			default:
				at = base.Add(time.Duration(rapid.IntRange(1, 300).Draw(rt, "seed_future_s")) * time.Second)
			}
			_ = i
			slots = append(slots, ReadReplySlot{key: k, inThread: inThread, at: at})
			refSlots = append(refSlots, refSlot{route: routeKey{key: k, inThread: inThread}, at: at})
		}

		refActive := func(at, cur time.Time) bool {
			if at.IsZero() {
				return false
			}
			d := cur.Sub(at)
			return d >= 0 && d < ReadReplyWindow
		}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 4).Draw(rt, "clock_step_kind") {
			case 0:
				// Zero step (same instant retry)
			case 1:
				now = now.Add(time.Duration(rapid.IntRange(1, 600).Draw(rt, "step_small_s")) * time.Second)
			case 2:
				now = now.Add(ReadReplyWindow - time.Second)
			case 3:
				now = now.Add(ReadReplyWindow + time.Duration(rapid.IntRange(0, 10).Draw(rt, "step_over_s"))*time.Second)
			default:
				// Negative clock jitter: must never allow reuse of future-dated slots.
				now = now.Add(-time.Duration(rapid.IntRange(1, 120).Draw(rt, "step_back_s")) * time.Second)
			}

			rawKey := rapid.SampledFrom(keyPool).Draw(rt, "raw_key")
			inThread := rapid.Bool().Draw(rt, "in_thread")
			exact := ExactReadReplyKey(rawKey)
			if (exact != "") != isValidExactKey(rawKey) {
				rt.Fatalf("ExactReadReplyKey(%q) = %q, valid=%v", rawKey, exact, isValidExactKey(rawKey))
			}

			beforeSlots := CloneReadReplies(slots)
			beforeReplies := replies

			if exact == "" {
				next, nextReplies, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "", inThread, now)
				if ok || reused || nextReplies != beforeReplies || !slices.Equal(next, beforeSlots) {
					rt.Fatalf("empty key mutated state: ok=%v reused=%v replies=%d->%d", ok, reused, beforeReplies, nextReplies)
				}
				continue
			}

			// Compute expected outcome from the independent reference model.
			target := routeKey{key: exact, inThread: inThread}
			wantReused := false
			for _, rs := range refSlots {
				if rs.route == target && refActive(rs.at, now) {
					wantReused = true
					break
				}
			}
			wantOK := wantReused || replies < ReadRepliesMax
			wantReplies := replies
			if wantOK && !wantReused {
				wantReplies = replies + 1
			}

			next, nextReplies, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, exact, inThread, now)
			if ok != wantOK || reused != wantReused || nextReplies != wantReplies {
				rt.Fatalf("ReserveReadReply(%q, inThread=%v, now=%v): got (ok=%v reused=%v replies=%d), want (ok=%v reused=%v replies=%d)",
					exact, inThread, now, ok, reused, nextReplies, wantOK, wantReused, wantReplies)
			}
			if !ok {
				if nextReplies != beforeReplies || !slices.Equal(next, beforeSlots) {
					rt.Fatalf("refused reserve mutated state: replies=%d->%d", beforeReplies, nextReplies)
				}
			} else if reused {
				if nextReplies != beforeReplies {
					rt.Fatalf("reused reservation incremented replies: %d -> %d", beforeReplies, nextReplies)
				}
			} else {
				var nextRef []refSlot
				for _, rs := range refSlots {
					if refActive(rs.at, now) {
						nextRef = append(nextRef, rs)
					}
				}
				nextRef = append(nextRef, refSlot{route: target, at: now})
				if len(nextRef) > ReadRepliesMax {
					nextRef = nextRef[len(nextRef)-ReadRepliesMax:]
				}
				refSlots = nextRef
			}

			// Check universal invariants on every step.
			if initReplies <= ReadRepliesMax && nextReplies > ReadRepliesMax {
				rt.Fatalf("replies exceeded cap: %d > %d", nextReplies, ReadRepliesMax)
			}
			if initReplies > ReadRepliesMax && nextReplies != initReplies {
				rt.Fatalf("legacy over-cap replies changed: %d -> %d", initReplies, nextReplies)
			}
			if len(next) > ReadRepliesMax {
				rt.Fatalf("ReadReplies length exceeded cap: %d > %d", len(next), ReadRepliesMax)
			}
			if !slices.Equal(slots, beforeSlots) {
				rt.Fatalf("ReserveReadReply mutated caller's input slice in place")
			}

			slots, replies = next, nextReplies
		}
	})
}
