package listpush

import "testing"

func TestCoalescerRunsOneBuildAndFoldsAsks(t *testing.T) {
	var builds int
	c := &Coalescer{}
	first := c.Run(func(bool) {
		builds++
	}, true)
	if !c.Building() {
		t.Fatal("expected the first build to be running")
	}
	second := c.Run(func(bool) {
		t.Fatal("follow-up build must reuse the queued request")
	}, true)
	if !c.Again() {
		t.Fatal("expected one follow-up request")
	}
	c.Drain()
	if builds != 2 {
		t.Fatalf("builds = %d, want 2", builds)
	}
	for _, ch := range []<-chan struct{}{first, second} {
		select {
		case <-ch:
		default:
			t.Fatal("request channel was not closed")
		}
	}
}
