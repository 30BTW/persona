package verify

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func multiDayWindow() *Window {
	w := &Window{
		Chat:      "chats/synth-pack-dm",
		Day:       "2025-01-01..2025-01-20",
		Kind:      "dm",
		All:       map[int]norm.Line{},
		Shown:     map[int]bool{},
		Owner:     []string{"Orion"},
		LineDay:   map[int]string{},
		LineOrigN: map[int]int{},
	}
	rows := []struct {
		compN int
		day   string
		origN int
		raw   string
		shown bool
	}{
		{1, "2025-01-01", 1, "09:00 我: Service Lantern moved to Postgres.", true},
		{2, "2025-01-01", 2, "09:05 Vega: Noted, we will review next Wednesday.", true},
		{3, "2025-01-20", 1, "10:00 我: We switched the release target to harbor-west-9.", true},
		{4, "2025-01-20", 2, "10:02 Vega: Confirmed on harbor-west-9 with 42 workers.", true},
		{5, "2025-01-20", 3, "10:05 Vega: Hidden line not shown to model.", false},
	}
	for _, r := range rows {
		w.All[r.compN] = norm.Parse(r.compN, r.raw)
		if r.shown {
			w.Shown[r.compN] = true
		}
		w.LineDay[r.compN] = r.day
		w.LineOrigN[r.compN] = r.origN
	}
	return w
}

func TestWindowMultiDayPerLineDayAndOrigNMapping(t *testing.T) {
	w := multiDayWindow()

	ev, rej, flags := w.Evidence([]schema.Evidence{
		{N: 1, Quote: "Service Lantern moved to Postgres."},
		{N: 3, Quote: "switched the release target to harbor-west-9"},
	})
	if rej != "" || len(flags) != 0 {
		t.Fatalf("Evidence rejected=%q flags=%v", rej, flags)
	}
	if len(ev) != 2 {
		t.Fatalf("len(ev) = %d, want 2", len(ev))
	}
	if ev[0].Day != "2025-01-01" || ev[0].N != 1 {
		t.Errorf("ev[0] = (day=%q, n=%d), want (2025-01-01, 1)", ev[0].Day, ev[0].N)
	}
	if ev[1].Day != "2025-01-20" || ev[1].N != 1 {
		t.Errorf("ev[1] = (day=%q, n=%d), want (2025-01-20, 1)", ev[1].Day, ev[1].N)
	}

	// Out-of-scope and wrong-line checks still resolve by composite N.
	if _, rej, _ := w.Evidence([]schema.Evidence{{N: 5, Quote: "Hidden line"}}); rej != OutOfScope {
		t.Errorf("hidden line rej = %q, want %q", rej, OutOfScope)
	}
	if _, rej, _ := w.Evidence([]schema.Evidence{{N: 1, Quote: "harbor-west-9"}}); rej != QuoteWrongLine {
		t.Errorf("wrong-line quote rej = %q, want %q", rej, QuoteWrongLine)
	}
}

func TestWindowMultiDayItemDatesAndAssertionAndSupply(t *testing.T) {
	w := multiDayWindow()

	// Relative date "next Wednesday" cited on 2025-01-01 resolves near 2025-01-08 (no DateMismatch).
	ev, rej, flags := w.Item(schema.Item{
		Claim:      "Review scheduled for 2025-01-08.",
		When:       "2025-01-08",
		Evidence:   []schema.Evidence{{N: 2, Quote: "review next Wednesday"}},
		Confidence: "high",
	})
	if rej != "" || slices.Contains(flags, DateMismatch) {
		t.Fatalf("day-1 relative date failed: rej=%q flags=%v", rej, flags)
	}
	if len(ev) != 1 || ev[0].Day != "2025-01-01" || ev[0].N != 2 {
		t.Fatalf("day-1 ev = %+v, want (2025-01-01, 2)", ev)
	}

	// Exact date matching day-2 line's day ("2025-01-20") must NOT flag DateMismatch.
	ev2, rej2, flags2 := w.Item(schema.Item{
		Claim:      "Release target moved to harbor-west-9 on 2025-01-20.",
		When:       "2025-01-20",
		Evidence:   []schema.Evidence{{N: 3, Quote: "switched the release target to harbor-west-9"}},
		Confidence: "high",
	})
	if rej2 != "" || slices.Contains(flags2, DateMismatch) {
		t.Fatalf("day-2 exact date failed: rej=%q flags=%v", rej2, flags2)
	}
	if len(ev2) != 1 || ev2[0].Day != "2025-01-20" || ev2[0].N != 1 {
		t.Fatalf("day-2 ev = %+v, want (2025-01-20, 1)", ev2)
	}

	// Supply pulls missing literal detail "42" and "workers" from nearby shown line compN=4 and maps it to (2025-01-20, origN=2).
	supplied, srej := w.Supply("harbor-west-9 with 42 workers", ev2)
	if srej != "" {
		t.Fatalf("Supply rejected: %q (missing=%q)", srej, w.Missing)
	}
	if len(supplied) != 2 {
		t.Fatalf("len(supplied) = %d, want 2: %+v", len(supplied), supplied)
	}
	if supplied[1].Day != "2025-01-20" || supplied[1].N != 2 {
		t.Errorf("supplied[1] = (day=%q, n=%d), want (2025-01-20, 2)", supplied[1].Day, supplied[1].N)
	}

	// Assertion speaker-bound check must inspect composite line 3 (speaker "我"), not line 1, when origN collides.
	a := schema.Assertion{
		S:          "Vega",
		P:          "committed",
		O:          "harbor-west-9",
		Evidence:   []schema.Evidence{{N: 4, Quote: "Confirmed on harbor-west-9"}},
		Confidence: "high",
	}
	aev, arej, _ := w.Assertion(a, []string{"Vega"}, []string{"harbor-west-9"}, true)
	if arej != "" {
		t.Fatalf("Assertion on compN=4 failed: %q", arej)
	}
	if len(aev) != 1 || aev[0].Day != "2025-01-20" || aev[0].N != 2 {
		t.Errorf("assertion ev = %+v, want (2025-01-20, 2)", aev)
	}
}

func TestWindowSingleDaySpecialCaseUnchanged(t *testing.T) {
	w := window()
	ev, rej, flags := w.Evidence([]schema.Evidence{{N: 3, Quote: "发布窗口定了", Speaker: "Quasar"}})
	if rej != "" || len(flags) != 0 || len(ev) != 1 {
		t.Fatalf("single-day Evidence = (%+v, %q, %v)", ev, rej, flags)
	}
	if ev[0].Day != "2026-11-03" || ev[0].N != 3 {
		t.Errorf("single-day ev = (day=%q, n=%d), want (2026-11-03, 3)", ev[0].Day, ev[0].N)
	}
	wn, line, ok := w.LineFor(ev[0])
	if !ok || wn != 3 || line.Speaker != "Quasar" {
		t.Errorf("single-day LineFor = (wn=%d, speaker=%q, ok=%v)", wn, line.Speaker, ok)
	}
}

func TestH10_MultiDayRelativeDateStrictlyBoundToPhraseLine(t *testing.T) {
	// Counterexample from H10:
	// Day 1 (2025-01-01) says "明天发布" (relative date phrase);
	// Day 2 (2025-02-01) says "收到确认" (no relative phrase, no explicit date).
	// Claiming when="2025-02-02" while citing BOTH lines MUST be rejected with
	// DateMismatch (cannot borrow proximity from Day 2 for Day 1's relative phrase).
	w := &Window{
		Day:   "2025-02-01",
		Kind:  "dm",
		Owner: []string{"Owner"},
		All: map[int]norm.Line{
			1: {N: 1, Speaker: "Owner", Body: "明天发布项目 Cedar"},
			2: {N: 2, Speaker: "Owner", Body: "收到确认无误"},
		},
		Shown:     map[int]bool{1: true, 2: true},
		LineDay:   map[int]string{1: "2025-01-01", 2: "2025-02-01"},
		LineOrigN: map[int]int{1: 1, 2: 1},
	}

	badItem := schema.Item{
		Claim:      "项目 Cedar 发布",
		About:      "projects/cedar",
		When:       "2025-02-02",
		Kind:       "plan",
		Moment:     "kb_lookup",
		Domain:     "work",
		Confidence: "high",
		Evidence: []schema.Evidence{
			{N: 1, Quote: "明天发布项目 Cedar", Speaker: "Owner"},
			{N: 2, Quote: "收到确认无误", Speaker: "Owner"},
		},
	}
	if _, rej, flags := w.Item(badItem); rej != "" || !slices.Contains(flags, DateMismatch) {
		t.Fatalf("H10 violation: cross-day relative phrase borrowed Day 2 proximity; rej=%q flags=%v, want flag %q", rej, flags, DateMismatch)
	}

	// Same check when the date appears in Claim text rather than When.
	badClaimItem := badItem
	badClaimItem.When = ""
	badClaimItem.Claim = "项目 Cedar 将于 2025-02-02 发布"
	if _, rej, flags := w.Item(badClaimItem); rej != "" || !slices.Contains(flags, DateMismatch) {
		t.Fatalf("H10 violation: claim date borrowed Day 2 proximity for Day 1 relative phrase; rej=%q flags=%v, want flag %q", rej, flags, DateMismatch)
	}

	// Claiming when="2025-01-02" (1 day after the line that actually said "明天") MUST NOT flag DateMismatch.
	goodItem := badItem
	goodItem.When = "2025-01-02"
	if _, rej, flags := w.Item(goodItem); rej != "" || slices.Contains(flags, DateMismatch) {
		t.Fatalf("expected valid relative-date proximity to Day 1 to pass without DateMismatch, got rej=%q flags=%v", rej, flags)
	}
}
