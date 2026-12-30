package directionidle

import (
	"sync"
	"testing"
)

func TestReportGateCoalescesAndInvalidatesOnChange(t *testing.T) {
	var g ReportGate
	leads := []string{"dir-a", "dir-b"}

	if _, ok := g.CleanAt(leads); ok {
		t.Fatal("unmarked gate reported a clean pass")
	}
	// Zero generation never skips so direct test mutations without gen bumps stay visible.
	g.Mark(0, leads)
	if _, ok := g.CleanAt(leads); ok {
		t.Fatal("a pass at generation zero must never count as clean")
	}

	g.Mark(7, leads)
	if gen, ok := g.CleanAt([]string{"dir-a", "dir-b"}); !ok || gen != 7 {
		t.Fatalf("clean pass at 7 = %d, %v", gen, ok)
	}
	// Mutating caller slice must not corrupt stored leads.
	leads[0] = "mutated"
	if gen, ok := g.CleanAt([]string{"dir-a", "dir-b"}); !ok || gen != 7 {
		t.Fatal("caller slice mutation affected stored leads")
	}

	// Changing active supervisors invalidates immediately.
	if _, ok := g.CleanAt([]string{"dir-a"}); ok {
		t.Fatal("changed lead count should invalidate gate")
	}
	if _, ok := g.CleanAt([]string{"dir-b", "dir-a"}); ok {
		t.Fatal("reordered leads should invalidate gate")
	}

	g.Invalidate()
	if _, ok := g.CleanAt([]string{"dir-a", "dir-b"}); ok {
		t.Fatal("explicit Invalidate did not clear gate")
	}
}

func TestReportGateConcurrentRace(t *testing.T) {
	var g ReportGate
	leads := []string{"dir-a", "dir-b", "dir-c"}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for n := uint64(1); n <= 200; n++ {
				switch (id + int(n)) % 3 {
				case 0:
					_, _ = g.CleanAt(leads)
				case 1:
					g.Mark(n, leads)
				default:
					g.Invalidate()
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestLazyLookupMaskStuckDetailAndRunIf(t *testing.T) {
	var l LazyLookup
	calls := 0
	resolve := func() bool {
		calls++
		return true
	}
	if !l.Get("dir-a", resolve) || !l.Get("dir-a", resolve) {
		t.Fatal("LazyLookup did not return memoized true")
	}
	if calls != 1 {
		t.Fatalf("LazyLookup called resolver %d times, want 1", calls)
	}

	placeholderCalls := 0
	placeholder := func() string {
		placeholderCalls++
		return "Private space"
	}
	clipFn := func(s string, max int) string {
		if len(s) > max {
			return s[:max]
		}
		return s
	}
	got := MaskStuckDetail("Platform", "task stalled", false, placeholder, "leader_stuck", clipFn)
	if got != "Platform · task stalled" || placeholderCalls != 0 {
		t.Fatalf("non-private MaskStuckDetail = %q (placeholderCalls=%d)", got, placeholderCalls)
	}
	got = MaskStuckDetail("Secret", "secret detail", true, placeholder, "leader_stuck", clipFn)
	if got != "Private space · leader_stuck" || placeholderCalls != 1 {
		t.Fatalf("private MaskStuckDetail = %q (placeholderCalls=%d)", got, placeholderCalls)
	}

	ran := 0
	RunIf(false, func() { ran++ })
	RunIf(true, func() { ran++ })
	if ran != 1 {
		t.Fatalf("RunIf invoked %d times, want 1", ran)
	}
	if id := ReportID("review|todo-1|t0"); len(id) != len("lrep_")+16 {
		t.Fatalf("unexpected ReportID format: %q", id)
	}
}

func BenchmarkReportGateCleanAt(b *testing.B) {
	var g ReportGate
	leads := []string{"dir-a", "dir-b", "dir-c", "dir-d", "dir-e"}
	g.Mark(42, leads)
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := g.CleanAt(leads); !ok {
			b.Fatal("expected a clean pass")
		}
	}
}
