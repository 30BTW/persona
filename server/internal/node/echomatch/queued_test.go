package echomatch

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestApplyQueuedStatus(t *testing.T) {
	t1 := time.Unix(1_700_000_001, 0).UTC()
	t2 := time.Unix(1_700_000_002, 0).UTC()
	t3 := time.Unix(1_700_000_003, 0).UTC()

	// Matched transcript line is never modified.
	w, c, changed, matched := ApplyQueuedStatus("line-1", time.Time{}, time.Time{}, false, t1)
	if !w.IsZero() || !c.IsZero() || changed || !matched {
		t.Fatalf("matched line withdraw = (%v,%v,%v,%v), want zero/false/true", w, c, changed, matched)
	}
	w, c, changed, matched = ApplyQueuedStatus("line-1", time.Time{}, time.Time{}, true, t1)
	if !w.IsZero() || !c.IsZero() || changed || !matched {
		t.Fatalf("matched line consume = (%v,%v,%v,%v), want zero/false/true", w, c, changed, matched)
	}

	// Withdraw -> Send-now consume supersedes withdrawal -> subsequent withdraw rejected.
	w, c, changed, matched = ApplyQueuedStatus("", time.Time{}, time.Time{}, false, t1)
	if !w.Equal(t1) || !c.IsZero() || !changed || matched {
		t.Fatalf("initial withdraw = (%v,%v,%v,%v)", w, c, changed, matched)
	}
	w, c, changed, matched = ApplyQueuedStatus("", w, c, true, t2)
	if !w.IsZero() || !c.Equal(t2) || !changed || matched {
		t.Fatalf("consume after withdraw = (%v,%v,%v,%v)", w, c, changed, matched)
	}
	w, c, changed, matched = ApplyQueuedStatus("", w, c, true, t3)
	if !w.IsZero() || !c.Equal(t2) || changed || matched {
		t.Fatalf("repeat consume = (%v,%v,%v,%v), want no-op preserving t2", w, c, changed, matched)
	}
	w, c, changed, matched = ApplyQueuedStatus("", w, c, false, t3)
	if !w.IsZero() || !c.Equal(t2) || changed || matched {
		t.Fatalf("withdraw after consume = (%v,%v,%v,%v), want rejected", w, c, changed, matched)
	}
}

func TestMergeAndNormalizeQueuedStatus(t *testing.T) {
	t1 := time.Unix(1_700_000_001, 0).UTC()
	t2 := time.Unix(1_700_000_002, 0).UTC()

	// Consumed supersedes existing withdrawal on unmatched record.
	w, c := MergeQueuedStatus("", t1, time.Time{}, "", time.Time{}, t2)
	if !w.IsZero() || !c.Equal(t2) {
		t.Fatalf("merge consumed over withdrawn = (%v,%v), want (0,%v)", w, c, t2)
	}
	// Late withdrawal cannot overwrite consumed unmatched record.
	w, c = MergeQueuedStatus("", time.Time{}, t2, "", t1, time.Time{})
	if !w.IsZero() || !c.Equal(t2) {
		t.Fatalf("merge withdrawn over consumed = (%v,%v), want (0,%v)", w, c, t2)
	}
	// Matched line ignores incoming unmatched consumption and preserves line-level withdrawal rule.
	w, c = MergeQueuedStatus("line-1", time.Time{}, time.Time{}, "", t1, t2)
	if !w.IsZero() || !c.IsZero() {
		t.Fatalf("merge unmatched status onto matched line = (%v,%v), want (0,0)", w, c)
	}
	w, c = MergeQueuedStatus("line-1", time.Time{}, time.Time{}, "line-1", t1, time.Time{})
	if !w.Equal(t1) || !c.IsZero() {
		t.Fatalf("merge matched-line withdrawal = (%v,%v), want (%v,0)", w, c, t1)
	}
	// Normalize clears stale queued withdrawal when unmatched record is consumed.
	if got := NormalizeQueuedWithdrawn("", t1, t2); !got.IsZero() {
		t.Fatalf("NormalizeQueuedWithdrawn(unmatched consumed) = %v, want zero", got)
	}
	if got := NormalizeQueuedWithdrawn("line-1", t1, t2); !got.Equal(t1) {
		t.Fatalf("NormalizeQueuedWithdrawn(matched) = %v, want %v", got, t1)
	}
}

func TestRapidQueuedStatusInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		var withdrawn, consumed time.Time
		consumedEver := false
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := range steps {
			at := base.Add(time.Duration(i+1) * time.Second)
			switch rapid.IntRange(0, 3).Draw(rt, "op") {
			case 0:
				withdrawn, consumed, _, _ = ApplyQueuedStatus("", withdrawn, consumed, false, at)
			case 1:
				withdrawn, consumed, _, _ = ApplyQueuedStatus("", withdrawn, consumed, true, at)
				consumedEver = true
			case 2:
				withdrawn, consumed = MergeQueuedStatus("", withdrawn, consumed, "", at, time.Time{})
			case 3:
				withdrawn, consumed = MergeQueuedStatus("", withdrawn, consumed, "", time.Time{}, at)
				consumedEver = true
			}
			if consumedEver && (!withdrawn.IsZero() || consumed.IsZero()) {
				rt.Fatalf("after consumption, got withdrawn=%v consumed=%v", withdrawn, consumed)
			}
		}
	})
}
