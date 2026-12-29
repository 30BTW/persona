package kbhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/extensions/knowledge-history/bgjobwire"
	"pgregory.net/rapid"
)

func stagingEntryCount(t *testing.T, data string) int {
	t.Helper()
	entries, err := os.ReadDir(mediaStagingDir(data))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			n++
		}
	}
	return n
}

func TestLiveMediaDisableStopsMidRunAndMidPageDownloads(t *testing.T) {
	t.Run("between_pages", func(t *testing.T) {
		const n = 20
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[2].Type, msgs[2].Media = "IMAGE", []string{"img-old"}
		msgs[18].Type, msgs[18].Media = "IMAGE", []string{"img-new"}
		var fetched []string
		src := &fakeHistory{
			info:    history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
			media: func(ref string) (history.Media, error) {
				fetched = append(fetched, ref)
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, nil)

		src.hook = func(i int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			if i == 2 {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			return history.HistoryPage{}, nil, false
		}
		ht.run()

		if !slices.Equal(fetched, []string{"img-new"}) {
			t.Fatalf("fetched media = %v, want only [img-new] before live media=off", fetched)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
	})

	t.Run("mid_page_purges_staging_and_reschedules", func(t *testing.T) {
		const n = 10
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[8].Type, msgs[8].Media = "IMAGE", []string{"img-1", "img-2"}
		var fetched []string
		ht := newHistoryTest(t, &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		})
		ht.src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-1" {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, nil)
		ht.run()

		if !slices.Equal(fetched, []string{"img-1"}) {
			t.Fatalf("fetched media = %v, want only [img-1] (img-2 must not be fetched after media=off)", fetched)
		}
		if stop, stopped := readStop(ht.e); stopped {
			t.Fatalf("live media=off must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("unexpected notices on live media=off: %v", ht.notices)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media entries left on disk after media=off: %d", left)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
	})
}

func TestDownloadConsentRevocationAndNarrowingGuards(t *testing.T) {
	t.Run("chat_excluded_mid_page_blocks_next_media_and_purges_staging", func(t *testing.T) {
		msgsA := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgsA[7].Type, msgsA[7].Media = "IMAGE", []string{"img-a1", "img-a2"}
		msgsB := historyConv("b", 5, recentStart(5, time.Hour), time.Hour)
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgsA, "b": msgsB},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		var fetched []string
		src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-a1" {
				// Narrowing: exclude chat a while keeping chat b approved.
				ht.selection(func(s *testSelection) {
					s.SetItem(testSelectionItem{Source: testSource, ID: "a", Read: false})
				})
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.plan(true, nil)
		ht.run()

		if !slices.Equal(fetched, []string{"img-a1"}) {
			t.Fatalf("fetched = %v, want only [img-a1] (img-a2 must not be fetched after chat a exclusion)", fetched)
		}
		if ht.text("a") != "" {
			t.Fatalf("excluded chat a must not be archived, got:\n%s", ht.text("a"))
		}
		if got := ht.kept("b"); !slices.Equal(got, span(0, 4)) {
			t.Fatalf("approved chat b must still complete, kept = %v", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media for excluded chat survived on disk: %d", left)
		}
		if stop, stopped := readStop(ht.e); stopped {
			t.Fatalf("narrowing exclusion must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("narrowing exclusion must not emit not_approved alert: %v", ht.notices)
		}
		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() == nil {
			t.Fatal("narrowing exclusion must keep plan approved")
		}
	})

	t.Run("widened_selection_mid_page_revokes_and_purges_staging", func(t *testing.T) {
		msgsA := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgsA[7].Type, msgsA[7].Media = "IMAGE", []string{"img-w1", "img-w2", "img-w3"}
		msgsG := historyConv("g", 8, recentStart(8, time.Hour), time.Hour)
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"a": msgsA, "g": msgsG},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		var fetched []string
		stagedAfterFirst := 0
		src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-w2" {
				// Confirm img-w1 was actually staged on disk before widening triggers during img-w2.
				stagedAfterFirst = stagingEntryCount(t, ht.data)
				ht.selection(func(s *testSelection) {
					r := s.Messages.Rules["group"]
					r.On = true
					s.Messages.Rules["group"] = r
				})
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.plan(true, nil)
		ht.run()

		if stagedAfterFirst != 1 {
			t.Fatalf("staged entries after img-w1 = %d, want 1", stagedAfterFirst)
		}
		if !slices.Equal(fetched, []string{"img-w1", "img-w2"}) {
			t.Fatalf("fetched = %v, want [img-w1 img-w2] (img-w3 must not be fetched after widening)", fetched)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media survived widening revocation: %d", left)
		}
		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() != nil {
			t.Fatal("widened plan approval was not revoked")
		}
		if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "plan_changed") {
			t.Fatalf("notices = %v, want single plan_changed notice", ht.notices)
		}
	})

	t.Run("write_history_read_changed_reschedules_without_not_approved", func(t *testing.T) {
		const n = 20
		msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 10)
		msgs[18].Type, msgs[18].Media = "IMAGE", []string{"img-narrow"}
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"g": msgs},
			media: func(ref string) (history.Media, error) {
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, map[string]string{"g": "full"})

		var fired atomic.Bool
		ht.e.writeError = func(context.Context) error {
			if fired.CompareAndSwap(false, true) {
				// Simulate narrowing from whole -> personal right before WriteHistory commits.
				ht.selection(func(s *testSelection) {
					s.RemoveItem(testSource, "g")
				})
				return fmt.Errorf("write authorize: %w", history.ErrHistoryReadChanged)
			}
			return nil
		}
		ht.run()

		if !fired.Load() {
			t.Fatal("writeError hook did not run")
		}
		if stop, stopped := readStop(ht.e); stopped {
			t.Fatalf("ErrHistoryReadChanged during WriteHistory wrote STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("ErrHistoryReadChanged during WriteHistory emitted false alert: %v", ht.notices)
		}
		if st := ht.state("g"); st.State != history.HistoryDone || st.Mode != history.HistoryAnchorMode {
			t.Fatalf("state = %+v, want done in anchor mode after narrowing", st)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
			t.Fatalf("source status = %+v, want done (not not_approved)", ss)
		}
	})

	t.Run("write_history_not_approved_on_widening_revokes_plan_and_purges_staging", func(t *testing.T) {
		msgs := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgs[7].Type, msgs[7].Media = "IMAGE", []string{"img-w"}
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"a": msgs, "g": historyConv("g", 5, recentStart(5, time.Hour), time.Hour)},
			media: func(ref string) (history.Media, error) {
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, nil)

		ht.e.writeError = func(context.Context) error {
			// Stage a file to verify cleanup on WriteHistory ErrHistoryNotApproved.
			_ = storeMediaStaging(ht.data, testSource, "a", "img-w", history.Media{Mime: "image/png", Data: []byte("png")}, ht.clock.Now())
			ht.selection(func(s *testSelection) {
				r := s.Messages.Rules["group"]
				r.On = true
				s.Messages.Rules["group"] = r
			})
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() != nil {
			t.Fatal("widened plan approval stayed on disk after WriteHistory ErrHistoryNotApproved")
		}
		if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "plan_changed") {
			t.Fatalf("notices = %v, want single plan_changed notice", ht.notices)
		}
	})

	t.Run("write_history_not_approved_after_media_disable_reschedules_and_purges_staging", func(t *testing.T) {
		const n = 8
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[7].Type, msgs[7].Media = "IMAGE", []string{"img-m1"}
		var mediaCalls atomic.Int32
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
			media: func(ref string) (history.Media, error) {
				mediaCalls.Add(1)
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, nil)

		// Pre-stage a leftover image from an earlier interrupted attempt to verify purge even when
		// WriteHistory rejects before invoking opt.Download.
		if err := storeMediaStaging(ht.data, testSource, "a", "img-m1", history.Media{Mime: "image/png", Data: []byte("png-stale")}, ht.clock.Now()); err != nil {
			t.Fatal(err)
		}
		if got := stagingEntryCount(t, ht.data); got != 1 {
			t.Fatalf("pre-staged entries = %d, want 1", got)
		}

		var writeCalls atomic.Int32
		ht.e.writeError = func(context.Context) error {
			if writeCalls.Add(1) == 1 {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
				return fmt.Errorf("host media window denied: %w", history.ErrHistoryNotApproved)
			}
			return nil
		}
		ht.run()

		if got := writeCalls.Load(); got != 2 {
			t.Fatalf("WriteHistory calls = %d, want 2 (reschedule once, then text-only commit)", got)
		}
		if got := mediaCalls.Load(); got != 0 {
			t.Fatalf("media RPCs = %d, want 0 after media=off reschedule", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media entries left on disk after media=off WriteHistory rejection: %d", left)
		}
		if stop, stopped := readStop(ht.e); stopped {
			t.Fatalf("media=off WriteHistory reschedule must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("media=off WriteHistory reschedule must not emit not_approved alert: %v", ht.notices)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
			t.Fatalf("source status = %+v, want done (not not_approved)", ss)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
		if strings.Contains(ht.text("a"), "(fetched:") {
			t.Fatalf("archived text must not include fetched media after media=off:\n%s", ht.text("a"))
		}
	})

	t.Run("plain_text_write_history_not_approved_refuses_without_loop", func(t *testing.T) {
		msgs := historyConv("a", 6, recentStart(6, time.Hour), time.Hour)
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
		ht.plan(true, nil)

		var writeCalls atomic.Int32
		ht.e.writeError = func(context.Context) error {
			writeCalls.Add(1)
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if got := writeCalls.Load(); got != 1 {
			t.Fatalf("WriteHistory calls = %d, want 1 (must refuse, not loop-reschedule)", got)
		}
		if ht.text("a") != "" {
			t.Fatalf("unapproved write must not archive text, got:\n%s", ht.text("a"))
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
			t.Fatalf("source status = %+v, want not_approved", ss)
		}
		if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "not_approved") {
			t.Fatalf("notices = %v, want single not_approved notice", ht.notices)
		}
	})

	t.Run("media_enabled_write_history_not_approved_without_media_disable_refuses_without_loop", func(t *testing.T) {
		msgs := historyConv("a", 6, recentStart(6, time.Hour), time.Hour)
		msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-keep"}
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		}
		ht := newHistoryTest(t, src)
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.plan(true, nil)
		if err := storeMediaStaging(ht.data, testSource, "a", "img-keep", history.Media{Mime: "image/png", Data: []byte("png")}, ht.clock.Now()); err != nil {
			t.Fatal(err)
		}

		var writeCalls atomic.Int32
		ht.e.writeError = func(context.Context) error {
			writeCalls.Add(1)
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if got := writeCalls.Load(); got != 1 {
			t.Fatalf("WriteHistory calls = %d, want 1 (media stayed enabled, must refuse without loop)", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media left on disk after WriteHistory ErrHistoryNotApproved: %d", left)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
			t.Fatalf("source status = %+v, want not_approved", ss)
		}
		if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "not_approved") {
			t.Fatalf("notices = %v, want single not_approved notice", ht.notices)
		}
	})
}

func TestPositionalModeCutoffAndNarrowingGuardrails(t *testing.T) {
	t.Run("no_backward_window_chaining_past_days_cutoff", func(t *testing.T) {
		// One message every 2 days over 60 messages (120 days). Days = 10, mine context = 5.
		// Position 58 is 2 days old (inside cutoff). Positions 54, 50, 46, 42, ... are all Mine
		// and within span=5 of each other, but strictly older than the 10-day cutoff.
		// Without a cutoff check on page-discovered anchors, positional mode chains all the way
		// back to position 0 across unconsented history.
		const n = 60
		start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -(n-1)*2)
		var mine []int
		for p := 2; p < n; p += 4 {
			mine = append(mine, p)
		}
		msgs := historyConv("g", n, start, 48*time.Hour, mine...)
		src := positionalSource("g", msgs, 58)
		src.pageCap = 2
		ht := newHistoryTest(t, src)
		ht.selection(func(s *testSelection) {
			s.History[testSource] = testHistorySelection{BackDays: intPtr(10)}
			r := s.Messages.Rules["mine"]
			ctx := 5
			r.Context = &ctx
			s.Messages.Rules["mine"] = r
		})
		ht.plan(true, nil)
		// Seed completed anchor search with only the in-cutoff anchor at pos 58.
		cut := ht.e.CutoffFor(10)
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   true,
			Anchors: []history.HistoryAnchor{
				{Chat: "g", Position: "58", At: msgs[58].At, Mine: true},
			},
			Years: historyYears(ht.clock.Now(), cut, time.UTC),
		}
		for i := range cache.Years {
			cache.Years[i].Done = true
			cache.Years[i].Hits = 1
			cache.Years[i].Periods = nil
		}
		saveAnchorJournalTestCache(t, ht.data, cache, 0)
		ht.run()

		st := ht.state("g")
		if st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		for _, a := range st.Positions.Anchors {
			if !a.At.IsZero() && a.At.Before(cut) {
				t.Fatalf("out-of-cutoff anchor %+v (cut=%v) leaked into ps.Anchors", a, cut)
			}
		}
		for _, q := range src.queries {
			for _, raw := range []string{q.Around, q.Before, q.After} {
				if raw == "" {
					continue
				}
				p, err := strconv.ParseInt(raw, 10, 64)
				if err == nil && p < 50 {
					t.Fatalf("positional mode chained past Days cutoff into old position %d (query=%+v)", p, q)
				}
			}
		}
	})

	t.Run("narrowing_prunes_stale_anchors_and_fallback_years", func(t *testing.T) {
		const n = 200
		now := time.Now().UTC().Truncate(24 * time.Hour)
		msgs := historyConv("g", n, now.AddDate(0, 0, -400), 48*time.Hour, 20, 195)
		msgs[190].Mentioned = true
		src := positionalSource("g", msgs, 20, 195)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)

		// Pre-populate a checkpoint saved under a wider personal plan (Mine+Mentions, 730 days)
		// with an old mine anchor (pos 20, ~360d old), a recent mine anchor (pos 195), a recent
		// mention anchor (pos 190), and an uncovered fallback year 2 years ago.
		oldYear := now.Year() - 2
		widePlan := Need(ht.e.Selection(), testSource, planChat{ID: "g", Kind: "group", FiledAs: testSource})
		st := history.HistoryState{
			Source: testSource, Connector: testSource, SourceID: "g",
			Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
			Plan: &widePlan,
			Positions: &history.PositionState{
				Anchors: []history.PositionAnchor{
					{Pos: 20, At: msgs[20].At, Mine: true},
					{Pos: 190, At: msgs[190].At, Mine: false, MentionChecked: true},
					{Pos: 195, At: msgs[195].At, Mine: true},
				},
				Fallback: []int{oldYear},
				Probed:   true,
			},
		}
		if err := ht.e.PutHistoryState(archiveID(testSource, "g"), st); err != nil {
			t.Fatal(err)
		}
		cut := ht.e.CutoffFor(30)
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   true,
			Anchors: []history.HistoryAnchor{
				{Chat: "g", Position: "195", At: msgs[195].At, Mine: true},
			},
			Years: historyYears(ht.clock.Now(), cut, time.UTC),
		}
		for i := range cache.Years {
			cache.Years[i].Done = true
			cache.Years[i].Hits = 1
			cache.Years[i].Periods = nil
		}
		saveAnchorJournalTestCache(t, ht.data, cache, 0)

		// Now narrow selection: turn OFF mentions and shorten BackDays to 30 days.
		ht.selection(func(s *testSelection) {
			r := s.Messages.Rules["mentions"]
			r.On = false
			s.Messages.Rules["mentions"] = r
			s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
		})
		ht.run()

		gotSt := ht.state("g")
		if gotSt.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", gotSt)
		}
		for _, a := range gotSt.Positions.Anchors {
			if !a.Mine {
				t.Fatalf("disabled mention anchor %+v survived narrowing", a)
			}
			if !a.At.IsZero() && a.At.Before(cut) {
				t.Fatalf("expired anchor %+v (cut=%v) survived narrowing", a, cut)
			}
		}
		for _, q := range src.queries {
			if q.Around == "20" || q.Around == "190" {
				t.Fatalf("fetched pruned anchor query %+v after narrowing", q)
			}
			if q.Before == "" && q.Around == "" && q.After == "" {
				t.Fatalf("unexpected fallback full-history scan %+v for expired year %d", q, oldYear)
			}
		}
	})

	t.Run("refresh_anchor_hits_respects_narrowed_cutoff", func(t *testing.T) {
		now := time.Now().UTC().Truncate(24 * time.Hour)
		oldAt := now.AddDate(0, 0, -200)
		recentAt := now.AddDate(0, 0, -5)
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
			chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
		}
		ht := newHistoryTest(t, src)
		ht.selection(func(s *testSelection) {
			s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
		})
		ht.plan(true, nil)

		var gotQuery history.HistoryAnchorsQuery
		src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			gotQuery = q
			return history.HistoryAnchors{}, nil, true
		}

		chat := planChat{ID: "g", Kind: "group", FiledAs: testSource}
		w := historyWork{chat: chat, id: archiveID(testSource, "g"), need: Need(ht.e.Selection(), testSource, chat)}
		st := &history.HistoryState{
			Source: testSource, Connector: testSource, SourceID: "g",
			State: history.HistoryRunning,
			Positions: &history.PositionState{
				Anchors: []history.PositionAnchor{
					{Pos: 10, At: oldAt, Mine: true},
					{Pos: 100, At: recentAt, Mine: true},
				},
			},
		}
		ht.d.source = testSource
		ht.d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})
		ht.d.key = make([]byte, 32)
		if err := ht.d.refreshAnchorHits(context.Background(), ht.e, w, st); err != nil {
			t.Fatalf("refreshAnchorHits: %v", err)
		}
		cut := ht.e.CutoffFor(30)
		if gotQuery.Since.Before(cut) {
			t.Fatalf("refreshAnchorHits queried Since=%v before narrowed cutoff %v", gotQuery.Since, cut)
		}
	})

	t.Run("narrowing_prunes_zero_at_anchor_using_cached_message_at", func(t *testing.T) {
		const n = 200
		now := time.Now().UTC().Truncate(24 * time.Hour)
		msgs := historyConv("g", n, now.AddDate(0, 0, -400), 48*time.Hour, 20, 195)
		src := positionalSource("g", msgs, 20, 195)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)

		widePlan := Need(ht.e.Selection(), testSource, planChat{ID: "g", Kind: "group", FiledAs: testSource})
		st := history.HistoryState{
			Source: testSource, Connector: testSource, SourceID: "g",
			Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
			Plan: &widePlan,
			Positions: &history.PositionState{
				Anchors: []history.PositionAnchor{
					// Resumed anchor with zero PositionAnchor.At; its pre-cutoff timestamp lives only in Message.At.
					{Pos: 20, Mine: true},
					{Pos: 195, At: msgs[195].At, Mine: true},
				},
				Probed: true,
			},
		}
		if err := ht.e.PutHistoryState(archiveID(testSource, "g"), st); err != nil {
			t.Fatal(err)
		}
		cut := ht.e.CutoffFor(30)
		oldMsg := msgs[20]
		recentMsg := msgs[195]
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   true,
			Anchors: []history.HistoryAnchor{
				{Chat: "g", Position: "20", Mine: true, Message: &oldMsg},
				{Chat: "g", Position: "195", Mine: true, Message: &recentMsg},
			},
			Years: historyYears(ht.clock.Now(), cut, time.UTC),
		}
		for i := range cache.Years {
			cache.Years[i].Done = true
			cache.Years[i].Hits = 1
			cache.Years[i].Periods = nil
		}
		saveAnchorJournalTestCache(t, ht.data, cache, 0)

		ht.selection(func(s *testSelection) {
			s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
		})

		// First verify refreshAnchorHits skips zero-At anchors whose cached Message.At precedes cut.
		var gotQuery history.HistoryAnchorsQuery
		src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			gotQuery = q
			return history.HistoryAnchors{}, nil, true
		}
		chat := planChat{ID: "g", Kind: "group", FiledAs: testSource}
		refreshWork := historyWork{chat: chat, id: archiveID(testSource, "g"), need: Need(ht.e.Selection(), testSource, chat), cache: cache}
		refreshState := st
		ht.d.source = testSource
		ht.d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})
		ht.d.key = make([]byte, 32)
		if err := ht.d.refreshAnchorHits(context.Background(), ht.e, refreshWork, &refreshState); err != nil {
			t.Fatalf("refreshAnchorHits: %v", err)
		}
		if gotQuery.Since.Before(cut) {
			t.Fatalf("refreshAnchorHits queried Since=%v before narrowed cutoff %v via Message.At anchor", gotQuery.Since, cut)
		}
		src.anchorHook = nil

		// Next verify syncPositions prunes pos 20 and positional mode never fetches it.
		ht.run()
		gotSt := ht.state("g")
		if gotSt.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", gotSt)
		}
		for _, a := range gotSt.Positions.Anchors {
			if a.Pos == 20 {
				t.Fatalf("expired zero-At anchor (Message.At=%v < cut=%v) survived narrowing: %+v", msgs[20].At, cut, a)
			}
			if !a.At.IsZero() && a.At.Before(cut) {
				t.Fatalf("expired anchor %+v survived narrowing", a)
			}
		}
		for _, q := range src.queries {
			if q.Around == "20" || q.Before == "20" || q.After == "20" {
				t.Fatalf("positional mode queried expired Message.At anchor: %+v", q)
			}
		}
	})
}

func TestCheckpointCollisionBlocksFalseCompletionAndStatusAttribution(t *testing.T) {
	// Raw IDs "chat/1" and "chat_1" normalize to the exact same archiveID ("src-chat_1").
	if archiveID(testSource, "chat/1") != archiveID(testSource, "chat_1") {
		t.Fatalf("expected colliding archiveIDs for chat/1 and chat_1")
	}
	msgs1 := historyConv("chat/1", 10, recentStart(10, time.Hour), time.Hour)
	msgs2 := historyConv("chat_1", 10, recentStart(10, time.Hour), time.Hour)
	src := &fakeHistory{
		info: history.ArchiveSource{ID: testSource, History: true},
		chats: []history.HistoryChat{
			{ID: "chat/1", Name: "Slash One", Kind: "dm"},
			{ID: "chat_1", Name: "Under One", Kind: "dm"},
		},
		convs: map[string][]history.SourceMessage{"chat/1": msgs1, "chat_1": msgs2},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)

	// Persist a completed checkpoint owned strictly by "chat/1".
	need := Need(ht.e.Selection(), testSource, planChat{ID: "chat/1", Kind: "dm", FiledAs: testSource})
	doneState := history.HistoryState{
		Connector: testSource,
		SourceID:  "chat/1",
		Source:    testSource,
		Mode:      history.HistoryFull,
		State:     history.HistoryDone,
		Read:      10,
		Written:   10,
		Plan:      &need,
	}
	if err := ht.e.PutHistoryState(archiveID(testSource, "chat/1"), doneState); err != nil {
		t.Fatal(err)
	}

	// 1. completion() must NOT treat "chat_1" as done via "chat/1"'s colliding checkpoint.
	p, _, err := ht.e.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	if got := completion(ht.data, testSource, p, &src.info, ht.e, ht.e.Selection()); got == "done" {
		t.Fatalf("completion() falsely returned %q despite checkpoint ownership collision", got)
	}

	// 2. JobSnapshots must NOT emit terminal StateCompleted.
	snaps := ht.driver.JobSnapshots(context.Background())
	if len(snaps) != 1 || snaps[0].State == bgjobwire.StateCompleted {
		t.Fatalf("JobSnapshots() = %+v, must not report completed on collision", snaps)
	}

	// 3. historyProgress must not attribute chat/1's done/read/written counts to chat_1.
	prog := historyProgress(testLanguage{}, ht.e, testSource, p, ht.e.Selection())
	if !strings.Contains(prog, "done:1") || !strings.Contains(prog, "todo:1") || !strings.Contains(prog, "read:10") {
		t.Fatalf("historyProgress misattributed colliding checkpoint: %s", prog)
	}

	// 4. runOnce must actually enter runSource and surface state_unreadable instead of silently skipping chat_1.
	ht.run()
	stop, stopped := readStop(ht.e)
	if !stopped || stop.Code != "state_unreadable" {
		t.Fatalf("expected STOP(state_unreadable) on checkpoint collision, got stopped=%v stop=%+v", stopped, stop)
	}
}

type readOnlyAssets struct {
	Assets
}

func (readOnlyAssets) ReadOnly() bool { return true }

func TestLiveSlowResumePressureLifecycleAndReadOnlyChats(t *testing.T) {
	t.Run("live_slow_resume_applies_during_active_run", func(t *testing.T) {
		const n = 25
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		src := &fakeHistory{
			info:    history.ArchiveSource{ID: testSource, History: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
		}
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)

		slowApplied := false
		var observedMultAfterSlow float64
		var observedSlowPendingAfterSlow bool
		src.hook = func(i int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			if i == 1 {
				// Owner calls kb_history_resume(slow: true) while the import is actively running.
				args, _ := json.Marshal(map[string]any{"source": testSource, "slow": true})
				if _, err := ht.driver.control.Call(context.Background(), "kb_history_resume", args); err != nil {
					t.Errorf("kb_history_resume(slow:true): %v", err)
				}
				slowApplied = true
			}
			if i == 2 && slowApplied {
				observedMultAfterSlow = ht.d.remotePacer.mult
				observedSlowPendingAfterSlow = readStatus(ht.data)[testSource].SlowPending
			}
			return history.HistoryPage{}, nil, false
		}
		ht.run()

		if !slowApplied {
			t.Fatal("slow resume hook did not run")
		}
		wantMax := ht.d.remotePacer.maxMult()
		if observedMultAfterSlow < wantMax {
			t.Fatalf("pacer mult on next call after live slow:true = %.2f, want >= %.2f", observedMultAfterSlow, wantMax)
		}
		if observedSlowPendingAfterSlow {
			t.Fatal("SlowPending was not consumed when activating slow window on the next live call")
		}
		ss := readStatus(ht.data)[testSource]
		if ss.SlowPending || !ss.SlowUntil.After(ht.clock.Now()) {
			t.Fatalf("expected active SlowUntil and cleared SlowPending after live slow:true, got %+v", ss)
		}
	})

	t.Run("pressure_level_cleared_on_restart_at_l0", func(t *testing.T) {
		msgs := historyConv("a", 15, recentStart(15, time.Hour), time.Hour)
		src := &fakeHistory{
			info:    history.ArchiveSource{ID: testSource, History: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
		}
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var polls int
		ht.d.pressureProbe = func(context.Context) pressureSnapshot {
			polls++
			if polls == 2 {
				cancel()
			}
			return pressureSnapshot{DBForegroundWaiting: 2}
		}

		err := ht.d.runOnce(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runOnce err = %v, want context.Canceled", err)
		}
		if ss := readStatus(ht.data)[testSource]; ss.PressureLevel != "L2" {
			t.Fatalf("expected L2 recorded before restart, got %+v", ss)
		}

		// Restart with a fresh L0 pressure controller under normal load: stale L2 must be cleared.
		ht.d.pressure = newPressureController(defaultPressurePolicy())
		ht.d.pressureProbe = func(context.Context) pressureSnapshot { return pressureSnapshot{} }
		ht.run()
		ss := readStatus(ht.data)[testSource]
		if ss.PressureLevel != "" || ss.PressureReason != "" {
			t.Fatalf("stale pressure state survived restart at L0: level=%q reason=%q", ss.PressureLevel, ss.PressureReason)
		}
	})

	t.Run("readonly_archive_guards_chats_and_list_chats", func(t *testing.T) {
		src := directChat(5)
		ht := newHistoryTest(t, src)
		ht.plan(true, nil)
		src.calls = nil

		roHost := testHost{fakeHistory: src, ht: ht}
		roControls := NewControls(readOnlyHost{Host: roHost}, "ro-inst")

		chats, _, cached, err := roControls.Chats(context.Background(), ht.data, testSource)
		if err != nil {
			t.Fatalf("Chats on read-only archive: %v", err)
		}
		if !cached || len(chats) != 1 || chats[0].ID != "a" {
			t.Fatalf("Chats on read-only archive = (chats=%+v, cached=%v), want cached plan", chats, cached)
		}
		if len(src.calls) != 0 {
			t.Fatalf("Chats on read-only archive called connector: %v", src.calls)
		}
		if _, err := roControls.ListChats(context.Background(), ht.data, testSource); !errors.Is(err, history.ErrReadOnly) {
			t.Fatalf("ListChats on read-only archive err = %v, want ErrReadOnly", err)
		}
		if len(src.calls) != 0 {
			t.Fatalf("ListChats on read-only archive called connector: %v", src.calls)
		}
	})
}

type readOnlyHost struct{ Host }

func (h readOnlyHost) Assets(ctx context.Context) (Assets, error) {
	a, err := h.Host.Assets(ctx)
	if err != nil {
		return nil, err
	}
	return readOnlyAssets{Assets: a}, nil
}

// TestPositionalCutoffAndNarrowingRapid verifies positional cutoff enforcement and
// narrowed-checkpoint pruning with rapid shrinking across generated conversation
// shapes, retention windows, context spans, anchor classes, and timestamp locations
// (PositionAnchor.At, HistoryAnchor.At, and Message.At-only).
func TestPositionalCutoffAndNarrowingRapid(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{"cutoff_no_chain", "narrow_resumed"}).Draw(rt, "mode")
		switch mode {
		case "cutoff_no_chain":
			n := rapid.IntRange(25, 55).Draw(rt, "messages")
			days := rapid.IntRange(6, 15).Draw(rt, "days")
			spanW := rapid.IntRange(2, 5).Draw(rt, "context_span")
			now := time.Now().UTC().Truncate(24 * time.Hour)
			start := now.AddDate(0, 0, -(n - 1))
			var mine []int
			for p := 1; p < n; p += max(1, spanW-1) {
				mine = append(mine, p)
			}
			msgs := historyConv("g", n, start, 24*time.Hour, mine...)
			inCutPos := n - 2
			msgs[inCutPos].Mine = true
			src := positionalSource("g", msgs, inCutPos)
			src.pageCap = 2
			ht := newHistoryTest(t, src)
			ht.selection(func(s *testSelection) {
				s.History[testSource] = testHistorySelection{BackDays: intPtr(days)}
				r := s.Messages.Rules["mine"]
				r.Context = &spanW
				s.Messages.Rules["mine"] = r
			})
			ht.plan(true, nil)
			cut := ht.e.CutoffFor(days)
			cache := &historyAnchorsCache{
				Source: testSource, Since: cut, Done: true,
				Anchors: []history.HistoryAnchor{{Chat: "g", Position: strconv.Itoa(inCutPos), At: msgs[inCutPos].At, Mine: true}},
				Years:   historyYears(ht.clock.Now(), cut, time.UTC),
			}
			for i := range cache.Years {
				cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 1, nil
			}
			saveAnchorJournalTestCache(t, ht.data, cache, 0)
			ht.run()

			st := ht.state("g")
			if st.State != history.HistoryDone {
				rt.Fatalf("state=%+v, want done", st)
			}
			for _, a := range st.Positions.Anchors {
				if !a.At.IsZero() && a.At.Before(cut) {
					rt.Fatalf("out-of-cutoff anchor %+v leaked (cut=%v)", a, cut)
				}
			}

		case "narrow_resumed":
			now := time.Now().UTC().Truncate(24 * time.Hour)
			msgs := historyConv("g", 80, now.AddDate(0, 0, -160), 48*time.Hour, 10, 74)
			msgs[70].Mentioned = true
			src := positionalSource("g", msgs, 10, 74)
			ht := newHistoryTest(t, src)
			ht.plan(true, nil)

			tsMode := rapid.SampledFrom([]string{"position_at", "cached_anchor_at", "cached_message_at"}).Draw(rt, "old_ts_mode")
			disableMine := rapid.Bool().Draw(rt, "disable_mine")
			narrowDays := rapid.IntRange(20, 35).Draw(rt, "narrow_days")

			widePlan := Need(ht.e.Selection(), testSource, planChat{ID: "g", Kind: "group", FiledAs: testSource})
			oldAnchor := history.PositionAnchor{Pos: 10, Mine: true}
			if tsMode == "position_at" {
				oldAnchor.At = msgs[10].At
			}
			st := history.HistoryState{
				Source: testSource, Connector: testSource, SourceID: "g",
				Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
				Plan: &widePlan,
				Positions: &history.PositionState{
					Anchors: []history.PositionAnchor{
						oldAnchor,
						{Pos: 70, At: msgs[70].At, Mine: false, MentionChecked: true},
						{Pos: 74, At: msgs[74].At, Mine: true},
					},
					Fallback: []int{now.Year() - 2},
					Probed:   true,
				},
			}
			if err := ht.e.PutHistoryState(archiveID(testSource, "g"), st); err != nil {
				rt.Fatal(err)
			}
			cut := ht.e.CutoffFor(narrowDays)
			cachedAnchors := []history.HistoryAnchor{
				{Chat: "g", Position: "70", At: msgs[70].At, Mention: true},
				{Chat: "g", Position: "74", At: msgs[74].At, Mine: true},
			}
			switch tsMode {
			case "cached_anchor_at":
				cachedAnchors = append(cachedAnchors, history.HistoryAnchor{Chat: "g", Position: "10", At: msgs[10].At, Mine: true})
			case "cached_message_at":
				oldMsg := msgs[10]
				cachedAnchors = append(cachedAnchors, history.HistoryAnchor{Chat: "g", Position: "10", Mine: true, Message: &oldMsg})
			}
			cache := &historyAnchorsCache{
				Source:  testSource,
				Since:   cut,
				Done:    true,
				Anchors: cachedAnchors,
				Years:   historyYears(ht.clock.Now(), cut, time.UTC),
			}
			for i := range cache.Years {
				cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 1, nil
			}
			saveAnchorJournalTestCache(t, ht.data, cache, 0)

			ht.selection(func(s *testSelection) {
				s.History[testSource] = testHistorySelection{BackDays: intPtr(narrowDays)}
				if disableMine {
					r := s.Messages.Rules["mine"]
					r.On = false
					s.Messages.Rules["mine"] = r
				} else {
					r := s.Messages.Rules["mentions"]
					r.On = false
					s.Messages.Rules["mentions"] = r
				}
			})
			ht.run()

			gotSt := ht.state("g")
			if gotSt.State != history.HistoryDone {
				rt.Fatalf("state=%+v, want done", gotSt)
			}
			for _, a := range gotSt.Positions.Anchors {
				if a.Pos == 10 {
					rt.Fatalf("tsMode=%s expired anchor pos=10 survived narrowing: %+v", tsMode, a)
				}
				if !a.At.IsZero() && a.At.Before(cut) {
					rt.Fatalf("tsMode=%s expired anchor %+v survived narrowing", tsMode, a)
				}
				if disableMine && a.Mine {
					rt.Fatalf("disabled mine anchor %+v survived", a)
				}
				if !disableMine && !a.Mine {
					rt.Fatalf("disabled mention anchor %+v survived", a)
				}
			}
			for _, q := range src.queries {
				if q.Around == "10" {
					rt.Fatalf("tsMode=%s fetched expired pos 10", tsMode)
				}
				if disableMine && q.Around == "74" {
					rt.Fatalf("fetched disabled mine anchor 74")
				}
				if !disableMine && q.Around == "70" {
					rt.Fatalf("fetched disabled mention anchor 70")
				}
				if q.Before == "" && q.Around == "" && q.After == "" {
					rt.Fatalf("unexpected fallback scan for expired year: %+v", q)
				}
			}
		}
	})
}

// TestConsentAndMediaGateRapidStateMachine exercises consent narrowing, widening,
// live media disablement, staging purge, and WriteHistory gate transitions with rapid
// property generation and shrinking.
func TestConsentAndMediaGateRapidStateMachine(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		transition := rapid.SampledFrom([]string{
			"mid_page_media_disable",
			"mid_page_chat_exclude",
			"mid_page_selection_widen",
			"write_read_changed",
			"write_not_approved_media_disable",
			"write_not_approved_plain_text",
			"write_not_approved_media_enabled",
		}).Draw(rt, "transition")

		switch transition {
		case "mid_page_media_disable", "mid_page_chat_exclude":
			n := rapid.IntRange(5, 11).Draw(rt, "messages")
			mediaCount := rapid.IntRange(2, 4).Draw(rt, "media_count")
			refs := make([]string, mediaCount)
			for i := range refs {
				refs[i] = fmt.Sprintf("m%d", i+1)
			}
			msgsA := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
			msgsA[n-1].Type, msgsA[n-1].Media = "IMAGE", refs
			msgsB := historyConv("b", 4, recentStart(4, time.Hour), time.Hour)
			src := &fakeHistory{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgsA, "b": msgsB},
			}
			ht := newHistoryTest(t, src)
			ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
			excludeChat := transition == "mid_page_chat_exclude"
			var mu sync.Mutex
			var fetched []string
			src.media = func(ref string) (history.Media, error) {
				mu.Lock()
				fetched = append(fetched, ref)
				mu.Unlock()
				if ref == "m1" {
					if excludeChat {
						ht.selection(func(s *testSelection) {
							s.SetItem(testSelectionItem{Source: testSource, ID: "a", Read: false})
						})
					} else {
						ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
					}
				}
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			}
			ht.plan(true, nil)
			ht.run()

			if len(fetched) != 1 || fetched[0] != "m1" {
				rt.Fatalf("fetched=%v, want only [m1]", fetched)
			}
			if stagingEntryCount(t, ht.data) != 0 {
				rt.Fatalf("staging leaked after %s", transition)
			}
			if stop, stopped := readStop(ht.e); stopped {
				rt.Fatalf("unexpected STOP %+v on %s", stop, transition)
			}
			if len(ht.notices) != 0 {
				rt.Fatalf("unexpected notices %v on %s", ht.notices, transition)
			}
			if got := ht.kept("b"); !slices.Equal(got, span(0, 3)) {
				rt.Fatalf("chat b kept=%v, want [0..3]", got)
			}
			if excludeChat {
				if ht.text("a") != "" {
					rt.Fatalf("excluded chat a was archived")
				}
			} else if st := ht.state("a"); st.State != history.HistoryDone {
				rt.Fatalf("chat a state=%+v, want done", st)
			}

		case "mid_page_selection_widen":
			n := rapid.IntRange(5, 10).Draw(rt, "messages")
			msgsA := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
			msgsA[n-1].Type, msgsA[n-1].Media = "IMAGE", []string{"w1", "w2", "w3"}
			msgsG := historyConv("g", 5, recentStart(5, time.Hour), time.Hour)
			src := &fakeHistory{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
				convs: map[string][]history.SourceMessage{"a": msgsA, "g": msgsG},
			}
			ht := newHistoryTest(t, src)
			ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
			var mu sync.Mutex
			var fetched []string
			src.media = func(ref string) (history.Media, error) {
				mu.Lock()
				fetched = append(fetched, ref)
				mu.Unlock()
				if ref == "w2" {
					ht.selection(func(s *testSelection) {
						r := s.Messages.Rules["group"]
						r.On = true
						s.Messages.Rules["group"] = r
					})
				}
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			}
			ht.plan(true, nil)
			ht.run()

			if !slices.Equal(fetched, []string{"w1", "w2"}) {
				rt.Fatalf("fetched=%v, want [w1 w2]", fetched)
			}
			if stagingEntryCount(t, ht.data) != 0 {
				rt.Fatalf("staged media survived widening")
			}
			if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() != nil {
				rt.Fatalf("widened plan approval was not revoked")
			}
			if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "plan_changed") {
				rt.Fatalf("notices=%v, want single plan_changed", ht.notices)
			}

		case "write_read_changed":
			n := rapid.IntRange(10, 20).Draw(rt, "messages")
			msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, n/2)
			src := &fakeHistory{
				info:  history.ArchiveSource{ID: testSource, History: true},
				chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
				convs: map[string][]history.SourceMessage{"g": msgs},
			}
			ht := newHistoryTest(t, src)
			ht.plan(true, map[string]string{"g": "full"})
			var fired atomic.Bool
			ht.e.writeError = func(context.Context) error {
				if fired.CompareAndSwap(false, true) {
					ht.selection(func(s *testSelection) { s.RemoveItem(testSource, "g") })
					return history.ErrHistoryReadChanged
				}
				return nil
			}
			ht.run()
			if stop, stopped := readStop(ht.e); stopped {
				rt.Fatalf("unexpected STOP %+v", stop)
			}
			if len(ht.notices) != 0 {
				rt.Fatalf("unexpected notices %v", ht.notices)
			}
			if st := ht.state("g"); st.State != history.HistoryDone || st.Mode != history.HistoryAnchorMode {
				rt.Fatalf("state=%+v, want done in anchor mode", st)
			}

		case "write_not_approved_media_disable", "write_not_approved_plain_text", "write_not_approved_media_enabled":
			n := rapid.IntRange(5, 10).Draw(rt, "messages")
			preStage := rapid.Bool().Draw(rt, "pre_stage")
			msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
			msgs[n-1].Type, msgs[n-1].Media = "IMAGE", []string{"m-write"}
			var mediaCalls atomic.Int32
			src := &fakeHistory{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgs},
				media: func(ref string) (history.Media, error) {
					mediaCalls.Add(1)
					return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
				},
			}
			ht := newHistoryTest(t, src)
			ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
			if transition == "write_not_approved_plain_text" {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			ht.plan(true, nil)
			if preStage && transition != "write_not_approved_plain_text" {
				if err := storeMediaStaging(ht.data, testSource, "a", "m-write", history.Media{Mime: "image/png", Data: []byte("png")}, ht.clock.Now()); err != nil {
					rt.Fatal(err)
				}
			}
			var writeCalls atomic.Int32
			ht.e.writeError = func(context.Context) error {
				c := writeCalls.Add(1)
				if transition == "write_not_approved_media_disable" && c == 1 {
					ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
					return history.ErrHistoryNotApproved
				}
				if transition != "write_not_approved_media_disable" {
					return history.ErrHistoryNotApproved
				}
				return nil
			}
			ht.run()

			if transition == "write_not_approved_media_disable" {
				if got := writeCalls.Load(); got != 2 {
					rt.Fatalf("writeCalls=%d, want 2", got)
				}
				if mediaCalls.Load() != 0 {
					rt.Fatalf("mediaCalls=%d, want 0", mediaCalls.Load())
				}
				if stagingEntryCount(t, ht.data) != 0 {
					rt.Fatalf("staging leaked after media=off WriteHistory rejection")
				}
				if st := ht.state("a"); st.State != history.HistoryDone {
					rt.Fatalf("state=%+v, want done", st)
				}
				if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
					rt.Fatalf("status=%+v, want done", ss)
				}
			} else {
				if got := writeCalls.Load(); got != 1 {
					rt.Fatalf("%s writeCalls=%d, want 1 (must refuse without loop)", transition, got)
				}
				if stagingEntryCount(t, ht.data) != 0 {
					rt.Fatalf("%s staging leaked after ErrHistoryNotApproved", transition)
				}
				if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
					rt.Fatalf("%s status=%+v, want not_approved", transition, ss)
				}
			}
		}
	})
}
