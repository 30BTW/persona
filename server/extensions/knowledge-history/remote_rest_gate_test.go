package kbhistory

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

// TestRemoteRestGateHoldsCallUntilDeadline records the fixed counterexample for
// a dual-track wait woken by newly ready local work: the remote pacer's carried
// rest deadline must still be waited out before the remote request is issued.
func TestRemoteRestGateHoldsCallUntilDeadline(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		method string
		image  bool
	}{
		{method: "history_anchors"},
		{method: "history"},
		{method: historyImageMethod, image: true},
	} {
		t.Run(tc.method, func(t *testing.T) {
			ht := newHistoryTest(t, &fakeHistory{
				info: history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
			})
			ht.plan(true, nil)

			d := ht.d
			d.source, d.zone, d.info.HistoryFill = testSource, time.UTC, "local"
			d.dualTrack = true
			d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			d.localPacer = newHistoryPacer(localPaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			// The remote track is mid-rest (slow/batch): no remote call may leave before notBefore.
			deadline := d.now().Add(30 * time.Minute)
			d.remotePacer.notBefore = deadline
			d.remotePacer.waiting = "resting"
			d.remotePacer.ready = false

			// Local work is re-enqueued while the remote rest is being waited out.
			d.pollDeferred = func(context.Context) (bool, error) { return true, nil }

			var calledAt time.Time
			called := false
			_, err := d.call(context.Background(), d.remotePacer, tc.method, testSource, "chat", tc.image,
				func(context.Context) (int, string, string, error) {
					called = true
					calledAt = d.now()
					return 0, "ok", "", nil
				})
			if err != nil {
				t.Fatalf("remote call returned error: %v", err)
			}
			if !called {
				t.Fatal("request function was not invoked")
			}
			if calledAt.Before(deadline) {
				t.Fatalf("remote request ran at %v before remote rest deadline %v (early by %v)",
					calledAt, deadline, deadline.Sub(calledAt))
			}
		})
	}
}

// TestRemoteRestGateRapidDeadlines exercises the dual-track wait/rest gate over
// bounded generated deadlines and wait states: local work waking the wait must
// never let a remote request leave before the carried notBefore deadline.
func TestRemoteRestGateRapidDeadlines(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		deadlineSec := rapid.IntRange(1, 120).Draw(rt, "deadline_seconds")
		waiting := rapid.SampledFrom([]string{"resting", "quiet"}).Draw(rt, "waiting")
		localFill := rapid.Bool().Draw(rt, "local_fill")

		info := history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true}
		if localFill {
			info.HistoryFill = "local"
		}
		ht := newHistoryTest(t, &fakeHistory{info: info})
		ht.plan(true, nil)

		d := ht.d
		d.source, d.zone = testSource, time.UTC
		if localFill {
			d.info.HistoryFill = "local"
		}
		d.dualTrack = true
		d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
		d.localPacer = newHistoryPacer(localPaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
		deadline := d.now().Add(time.Duration(deadlineSec) * time.Second)
		d.remotePacer.notBefore = deadline
		d.remotePacer.waiting = waiting
		d.remotePacer.ready = false
		d.pollDeferred = func(context.Context) (bool, error) { return true, nil }

		var calledAt time.Time
		_, err := d.call(context.Background(), d.remotePacer, "history_anchors", testSource, "chat", false,
			func(context.Context) (int, string, string, error) {
				calledAt = d.now()
				return 0, "ok", "", nil
			})
		if err != nil {
			rt.Fatalf("call error: %v", err)
		}
		if calledAt.Before(deadline) {
			rt.Fatalf("remote call at %v before %s deadline %v", calledAt, waiting, deadline)
		}
	})
}
