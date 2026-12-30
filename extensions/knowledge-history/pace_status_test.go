package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHistoryPaceStatusIndependentRecovery(t *testing.T) {
	for _, first := range []string{"remote", "local"} {
		t.Run(first, func(t *testing.T) {
			ht := newHistoryTest(t, &fakeHistory{})
			ht.plan(true, nil)
			d := ht.d
			d.source, d.zone, d.info.HistoryFill = testSource, time.UTC, "local"
			d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			d.localPacer = newHistoryPacer(localPaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			call := func(pc *historyPacer, took time.Duration) {
				t.Helper()
				_, err := d.call(context.Background(), pc, "history", testSource, "", false, func(context.Context) (int, string, string, error) {
					ht.clock.Advance(took)
					return 0, "ok", "", nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			check := func(remote, local, latest string) {
				t.Helper()
				st := readStatus(ht.data)[testSource]
				if st.LastSlow == nil || st.LastSlow.Args["ms"] != latest {
					t.Fatalf("source slowdown = %+v, want %s ms", st.LastSlow, latest)
				}
				for _, track := range []struct {
					want string
					pc   *historyPaceState
					ev   *statusEvent
					ms   string
				}{{remote, st.Pace, st.RemoteLastSlow, "3000"}, {local, st.LocalPace, st.LocalLastSlow, "6000"}} {
					mult, slow, _ := strings.Cut(track.want, "] ")
					if track.pc == nil || strconv.FormatFloat(track.pc.Mult, 'g', 5, 64) != mult || (track.ev == nil) != (slow == "status_no_slow") {
						t.Fatal(track.want, track.pc, track.ev)
					}
					if e := track.ev; e != nil && (e.At.IsZero() || e.Args["method"] != "history" || e.Args["ms"] != track.ms) {
						t.Fatal("slow request", e)
					}
				}
			}

			call(d.remotePacer, time.Millisecond)
			call(d.localPacer, time.Millisecond)
			latest := "6000"
			if first == "remote" {
				call(d.remotePacer, 3*time.Second)
				check("2] status_slow_request", "1] status_no_slow", "3000")
				call(d.localPacer, 6*time.Second)
			} else {
				call(d.localPacer, 6*time.Second)
				check("1] status_no_slow", "2] status_slow_request", "6000")
				call(d.remotePacer, 3*time.Second)
				latest = "3000"
			}
			st := readStatus(ht.data)[testSource]
			if st.RemoteLastSlow == nil || st.RemoteLastSlow.Args["ms"] != "3000" ||
				st.LocalLastSlow == nil || st.LocalLastSlow.Args["ms"] != "6000" {
				t.Fatalf("slow requests crossed tracks: %+v", st)
			}
			check("2] status_slow_request", "2] status_slow_request", latest)
			// Restore the snapshots, then let each track recover on its own schedule.
			d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			d.localPacer = newHistoryPacer(localPaceFor(ht.cfg.Sources[0]), d.rng, d.zone, d.now(), time.Time{})
			d.remotePacer.restore(*st.Pace, d.now())
			d.localPacer.restore(*st.LocalPace, d.now())
			recoverTrack := func(pc *historyPacer) {
				for range pc.pace.NormalRun {
					pc.observe("history", "ok", time.Millisecond, d.now())
				}
				d.persistPaceStates()
			}
			recoverTrack(d.localPacer)
			check("2] status_slow_request", "1] status_slow_request", latest)
			recoverTrack(d.remotePacer)
			check("1.6] status_slow_request", "1] status_slow_request", latest)
			for range 3 {
				recoverTrack(d.remotePacer)
			}
			check("1] status_slow_request", "1] status_slow_request", latest)
		})
	}
}
