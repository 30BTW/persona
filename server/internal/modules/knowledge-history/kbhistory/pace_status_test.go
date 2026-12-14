package kbhistory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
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
				st := ReadStatus(ht.data)[testSource]
				if st.LastSlow == nil || st.LastSlow.Args["ms"] != latest {
					t.Fatalf("source slowdown = %+v, want %s ms", st.LastSlow, latest)
				}
				out, err := historyToolsForDeferredTest(ht).Call(context.Background(), "kb_history_status", nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"Remote reads — Current interval ×" + remote, "Local reads — Current interval ×" + local} {
					if !strings.Contains(out, want) {
						t.Fatalf("missing %q in %s", want, out)
					}
				}
				for _, event := range []*Event{st.RemoteLastSlow, st.LocalLastSlow} {
					if event != nil && !strings.Contains(out, event.At.Format("2006-01-02 15:04")+" (history, "+event.Args["ms"]+" ms)") {
						t.Fatalf("missing slow request %+v in %s", event, out)
					}
				}
			}

			call(d.remotePacer, time.Millisecond)
			call(d.localPacer, time.Millisecond)
			latest := "6000"
			if first == "remote" {
				call(d.remotePacer, 3*time.Second)
				check("2. Last slow request", "1. No slow request recorded.", "3000")
				call(d.localPacer, 6*time.Second)
			} else {
				call(d.localPacer, 6*time.Second)
				check("1. No slow request recorded.", "2. Last slow request", "6000")
				call(d.remotePacer, 3*time.Second)
				latest = "3000"
			}
			st := ReadStatus(ht.data)[testSource]
			if st.RemoteLastSlow == nil || st.RemoteLastSlow.Args["ms"] != "3000" ||
				st.LocalLastSlow == nil || st.LocalLastSlow.Args["ms"] != "6000" {
				t.Fatalf("slow requests crossed tracks: %+v", st)
			}
			check("2. Last slow request", "2. Last slow request", latest)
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
			check("2. Last slow request", "1. Last slow request", latest)
			recoverTrack(d.remotePacer)
			check("1.6. Last slow request", "1. Last slow request", latest)
			for range 3 {
				recoverTrack(d.remotePacer)
			}
			check("1. Last slow request", "1. Last slow request", latest)
		})
	}
}

func TestHistoryPaceStatusMissingTracks(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	tools := historyToolsForDeferredTest(ht)
	status := func() string {
		return tools.historyStatusText(context.Background(), i18n.En, ht.e, ht.cfg, testSource)
	}
	if got := status(); strings.Contains(got, "Current interval") || strings.Contains(got, "slow request") {
		t.Fatalf("empty status invented a track: %s", got)
	}
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
		st.Pace = &historyPaceState{Mult: 1}
		st.LastSlow = &Event{At: ht.clock.Now(), historyReason: NewReason("very_slow_list", "method", "history_chats", "ms", "6500", "limit", "5000")}
	})
	if got := status(); !strings.Contains(got, "track unknown") || !strings.Contains(got, "6500") ||
		!strings.Contains(got, "Current interval ×1. No slow request recorded.") || strings.Contains(got, "Local reads") {
		t.Fatalf("legacy slowdown attributed to a track: %s", got)
	}
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
		st.Pace = nil
		st.RemoteLastSlow = st.LastSlow
		st.LocalPace = &historyPaceState{}
	})
	if got := status(); !strings.Contains(got, "Remote reads — Interval not recorded. Last slow request") ||
		!strings.Contains(got, "Local reads — Interval not recorded. No slow request recorded.") || strings.Contains(got, "×0") {
		t.Fatalf("missing multiplier reported as active: %s", got)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := tools.historyStatusText(context.Background(), lang, ht.e, ht.cfg, testSource)
		if strings.ContainsAny(got, "{}") || strings.Contains(got, "assistant-kb_history.") || strings.Count(got, "6500") != 1 {
			t.Fatalf("incomplete or duplicate event in %s: %s", lang, got)
		}
	}
}
