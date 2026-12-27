package kbhistory

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func twoClassFilter(mineSpan, mentionSpan int, st *history.AnchorFilterState) *anchorFilter {
	f := newAnchorFilter(mine, mineSpan, st)
	f.MentionAnchor = func(m history.SourceMessage) bool { return m.Mentioned }
	f.MentionSpan = mentionSpan
	return f
}

func twoClassExpected(n, mineSpan, mentionSpan int, msgs []history.SourceMessage) []int {
	mineW := mineSpan
	if mineW == 0 {
		mineW = AnchorSpan
	}
	if mineW < 0 {
		mineW = 0
	}
	keep := make([]bool, n)
	for i, m := range msgs {
		if m.Mine {
			for j := max(0, i-mineW); j <= min(n-1, i+mineW); j++ {
				keep[j] = true
			}
		}
		if m.Mentioned {
			for j := max(0, i-mentionSpan); j <= min(n-1, i+mentionSpan); j++ {
				keep[j] = true
			}
		}
	}
	var kept []int
	for i, ok := range keep {
		if ok {
			kept = append(kept, i)
		}
	}
	return kept
}

func runTwoClass(t *testing.T, msgs []history.SourceMessage, mineSpan, mentionSpan int, sizes []int, resume bool) (kept []int, gaps [][2]int, windows int, read, older, olderMention int, maxRing int) {
	t.Helper()
	n := len(msgs)
	f := twoClassFilter(mineSpan, mentionSpan, nil)
	var out []history.SourceMessage
	end := n
	for _, size := range sizes {
		if size <= 0 {
			continue
		}
		start := max(0, end-size)
		emitted := f.Push(msgs[start:end])
		if len(f.st.Ring) > maxRing {
			maxRing = len(f.st.Ring)
		}
		out = append(out, emitted...)
		end = start
		if resume {
			raw, err := json.Marshal(f.State())
			if err != nil {
				t.Fatal(err)
			}
			var st history.AnchorFilterState
			if err := json.Unmarshal(raw, &st); err != nil {
				t.Fatal(err)
			}
			f = twoClassFilter(mineSpan, mentionSpan, &st)
		}
	}
	out = append(out, f.Flush()...)
	kept, gaps = parseFilterOutput(t, msgs[0].At, out)
	st := f.State()
	return kept, gaps, st.Windows, f.st.Read, f.st.Older, f.st.OlderMention, maxRing
}

// TestTwoClassFilterFixedOverlappingWindows is the fixed counterexample for the
// dual-class checkpoint: a wide owner window and a narrower mention window overlap
// and share one ring, and restarting from the persisted state keeps the same set.
func TestTwoClassFilterFixedOverlappingWindows(t *testing.T) {
	msgs := conversation(12, 6) // owner anchor at 6, width 3
	msgs[2].Mentioned = true    // narrow mention window at 2, width 1
	mineSpan, mentionSpan := 3, 1

	var sizes = []int{4, 3, 5}
	want := twoClassExpected(len(msgs), mineSpan, mentionSpan, msgs)
	for _, resume := range []bool{false, true} {
		kept, gaps, windows, read, older, olderMention, maxRing := runTwoClass(t, msgs, mineSpan, mentionSpan, sizes, resume)
		if !equalInts(kept, want) {
			t.Fatalf("resume=%v kept=%v want=%v gaps=%v", resume, kept, want, gaps)
		}
		if read != len(msgs) {
			t.Fatalf("resume=%v read=%d want %d", resume, read, len(msgs))
		}
		if older > mineSpan || olderMention > mentionSpan {
			t.Fatalf("resume=%v counters older=%d olderMention=%d exceed widths %d/%d",
				resume, older, olderMention, mineSpan, mentionSpan)
		}
		if maxRing > max(mineSpan, mentionSpan) {
			t.Fatalf("resume=%v ring=%d exceeds cap %d", resume, maxRing, max(mineSpan, mentionSpan))
		}
		if windows != 1 {
			t.Fatalf("resume=%v windows=%d want 1 (overlapping windows merge)", resume, windows)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestTwoClassFilterRapidCheckpointInvariants generates bounded two-class
// conversations, spans and page boundaries and checks the kept set, gap partition,
// counter/ring bounds and checkpoint/resume equivalence.
func TestTwoClassFilterRapidCheckpointInvariants(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 140).Draw(rt, "messages")
		mineSpan := rapid.IntRange(-2, 24).Draw(rt, "mine_span")
		mentionSpan := rapid.IntRange(1, 24).Draw(rt, "mention_span")

		msgs := conversation(n)
		for range rapid.IntRange(0, 6).Draw(rt, "mine_anchors") {
			msgs[rapid.IntRange(0, n-1).Draw(rt, "mine_at")].Mine = true
		}
		for range rapid.IntRange(0, 6).Draw(rt, "mention_anchors") {
			msgs[rapid.IntRange(0, n-1).Draw(rt, "mention_at")].Mentioned = true
		}

		mineW := mineSpan
		if mineW == 0 {
			mineW = AnchorSpan
		}
		if mineW < 0 {
			mineW = 0
		}
		ringCap := max(mineW, mentionSpan)
		want := twoClassExpected(n, mineSpan, mentionSpan, msgs)

		// One shared page plan drives both runs so resume equivalence is not confounded by boundaries.
		var sizes []int
		left := n
		for left > 0 {
			size := rapid.IntRange(1, 24).Draw(rt, "page_size")
			if size > left {
				size = left
			}
			sizes = append(sizes, size)
			left -= size
		}

		for _, resume := range []bool{false, true} {
			kept, gaps, windows, read, older, olderMention, maxRing := runTwoClass(t, msgs, mineSpan, mentionSpan, sizes, resume)
			if !equalInts(kept, want) {
				rt.Fatalf("resume=%v n=%d mine=%d mention=%d kept=%v want=%v",
					resume, n, mineSpan, mentionSpan, kept, want)
			}
			if read != n {
				rt.Fatalf("resume=%v read=%d want %d", resume, read, n)
			}
			if older > mineW || olderMention > mentionSpan {
				rt.Fatalf("resume=%v counters %d/%d exceed %d/%d",
					resume, older, olderMention, mineW, mentionSpan)
			}
			if maxRing > ringCap {
				rt.Fatalf("resume=%v ring %d exceeds cap %d", resume, maxRing, ringCap)
			}
			// Gaps partition every index the kept set does not cover. A conversation with no anchor emits no
			// omission line at all (no chat is made out of nothing).
			covered := make([]bool, n)
			for _, idx := range kept {
				if idx < 0 || idx >= n || covered[idx] {
					rt.Fatalf("resume=%v duplicate/invalid kept index %d", resume, idx)
				}
				covered[idx] = true
			}
			var wantGaps [][2]int
			if len(kept) > 0 {
				for i := 0; i < n; {
					if covered[i] {
						i++
						continue
					}
					j := i
					for j < n && !covered[j] {
						j++
					}
					wantGaps = append(wantGaps, [2]int{j - i, i})
					i = j
				}
			}
			if len(gaps) != len(wantGaps) {
				rt.Fatalf("resume=%v gaps=%v want=%v", resume, gaps, wantGaps)
			}
			for i := range wantGaps {
				if gaps[i] != wantGaps[i] {
					rt.Fatalf("resume=%v gaps=%v want=%v", resume, gaps, wantGaps)
				}
			}
			wantWindows := 0
			for i, ok := range covered {
				if ok && (i == 0 || !covered[i-1]) {
					wantWindows++
				}
			}
			if windows != wantWindows {
				rt.Fatalf("resume=%v windows=%d want %d", resume, windows, wantWindows)
			}
		}
	})
}
