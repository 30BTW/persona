package historyadapt

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

func jobPair(t *testing.T, c *pairChat, searches bool) (*pair, *controls, *pairProgram) {
	t.Helper()
	pp := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{c}, searches: searches})
	ctl, _ := New(pp.h)
	return pp, ctl.(*controls), runProgram(t)
}

func changeStatus(t *testing.T, dir string, fn func(*lineStatus)) {
	t.Helper()
	st := readStatus(dir)["source0"]
	fn(&st)
	if err := writeJSONFile(filepath.Join(historyDir(dir), "status.json"), map[string]lineStatus{"source0": st}); err != nil {
		t.Fatal(err)
	}
}
func TestHistoryAnchorsSummaryCacheSkipsRepeatedParses(t *testing.T) {
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), true)
	pp.accelerate(t)
	if st := pp.state(t, "a"); !st.Finished() {
		t.Fatalf("listed chat not finished: %+v", st)
	}

	now := pp.now
	u := pp.h.assets.Selection().Need("source0", history.HistoryChat{Kind: "unlisted"})
	since := pp.h.assets.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: "source0",
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  true,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: "source0", Position: "1", At: now, Mine: true},
			{Chat: "a", Source: "source0", Position: "2", At: now, Mention: true},
		},
	}
	if err := saveHistoryAnchors(pp.dir, "source0", c, now); err != nil {
		t.Fatal(err)
	}

	sel := pp.h.assets.Selection()
	cfg := pp.h.config.Sources[0]
	info := pp.h.archive()

	before := defaultAnchorSummaryCache.parseCount()
	for i := range 6 {
		why, _ := historyBlock(cfg, pp.h.assets, sel, &lineStatus{}, &info)
		if why != "done" {
			t.Fatalf("iter %d historyBlock = %q, want done", i, why)
		}
		jobs := ctl.JobSnapshots(t.Context(), slot)
		if len(jobs) != 1 || string(jobs[0].State) != "completed" {
			t.Fatalf("iter %d JobSnapshots = %+v, want completed", i, jobs)
		}
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("unchanged anchor file parsed %d times across repeated historyBlock/JobSnapshots calls, want 1", parses)
	}
}

func TestHistoryAnchorsSummaryCacheUpdatesOnAppendReplaceAndDelete(t *testing.T) {
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), true)
	pp.accelerate(t)

	now := pp.now
	u := pp.h.assets.Selection().Need("source0", history.HistoryChat{Kind: "unlisted"})
	since := pp.h.assets.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: "source0",
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  false,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: "source0", Position: "1", At: now, Mine: true},
		},
	}
	if err := saveHistoryAnchors(pp.dir, "source0", c, now); err != nil {
		t.Fatal(err)
	}

	sel := pp.h.assets.Selection()
	cfg := pp.h.config.Sources[0]
	info := pp.h.archive()
	_, ok, err := pp.h.assets.LoadPlan("source0")
	if err != nil || !ok {
		t.Fatalf("LoadPlan: ok=%v err=%v", ok, err)
	}

	before := defaultAnchorSummaryCache.parseCount()
	// Cold read parses once and sees Done=false.
	if why, _ := historyBlock(cfg, pp.h.assets, sel, &lineStatus{}, &info); why != "" {
		t.Fatalf("incomplete anchors historyBlock = %q, want empty", why)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) == "completed" {
		t.Fatalf("incomplete anchors JobSnapshots = %+v, want non-completed", jobs)
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("initial parses = %d, want 1", parses)
	}

	// 1. In-process append delta updates cached summary in place (zero extra full-file parse)
	// and immediately reflects Done=true and newly discovered unlisted chat.
	c.Done = true
	c.Years[0].Done = true
	c.addAnchor(history.HistoryAnchor{Chat: "unlisted-1", Source: "source0", Position: "9", At: now, Mine: true})
	if err := saveHistoryAnchors(pp.dir, "source0", c, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	sum, err := loadHistoryAnchorsSummary(pp.dir, "source0")
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Done || !slices.Equal(sum.chatOrder, []string{"a", "unlisted-1"}) {
		t.Fatalf("after append: done=%v unlisted=%+v", sum.Done, sum.chatOrder)
	}
	if why, _ := historyBlock(cfg, pp.h.assets, sel, &lineStatus{}, &info); why != "" {
		t.Fatalf("unlisted chat present: historyBlock = %q, want empty", why)
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("append delta triggered unexpected full re-parse: parses = %d, want 1", parses)
	}

	// 2. External replacement (atomic rename to a new inode) invalidates cache and reflects updated state.
	path := historyAnchorsPath(pp.dir, "source0")
	replaced := &historyAnchorsCache{
		Format: historyAnchorFormat,
		Source: "source0",
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  true,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: "source0", Position: "1", At: now, Mine: true},
		},
	}
	tmpPath := filepath.Join(filepath.Dir(path), "anchors-replace.tmp")
	if err := writeJSONFile(tmpPath, replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatal(err)
	}
	if why, _ := historyBlock(cfg, pp.h.assets, sel, &lineStatus{}, &info); why != "done" {
		t.Fatalf("after atomic replace: historyBlock = %q, want done", why)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("after atomic replace: JobSnapshots = %+v, want completed", jobs)
	}
	afterReplaceParses := defaultAnchorSummaryCache.parseCount() - before
	if afterReplaceParses != 2 {
		t.Fatalf("parses after external replace = %d, want 2", afterReplaceParses)
	}

	// 3. Corrupt overwrite invalidates cache and surfaces parse error instead of stale healthy data.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHistoryAnchorsSummary(pp.dir, "source0"); err == nil {
		t.Fatal("expected parse error after corrupt overwrite")
	}

	// 4. Deletion evicts cached entry immediately and returns empty unfinished summary.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing, err := loadHistoryAnchorsSummary(pp.dir, "source0")
	if err != nil {
		t.Fatalf("after delete loadHistoryAnchorsSummary: %v", err)
	}
	if missing.Done || len(missing.chatOrder) != 0 {
		t.Fatalf("after delete expected empty summary, got done=%v unlisted=%+v", missing.Done, missing.chatOrder)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("after delete JobSnapshots = %+v, want completed (missing anchor file)", jobs)
	}
}

func TestHistoryAnchorsSummaryCacheConcurrentReadWriteRace(t *testing.T) {
	t.Parallel()
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), true)
	pp.accelerate(t)

	now := pp.now
	u := pp.h.assets.Selection().Need("source0", history.HistoryChat{Kind: "unlisted"})
	since := pp.h.assets.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: "source0",
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: "source0", Position: "1", At: now, Mine: true},
		},
	}
	if err := saveHistoryAnchors(pp.dir, "source0", c, now); err != nil {
		t.Fatal(err)
	}

	sel := pp.h.assets.Selection()
	cfg := pp.h.config.Sources[0]
	info := pp.h.archive()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Concurrent readers across JobSnapshots, historyBlock, and direct summary loads.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = ctl.JobSnapshots(t.Context(), slot)
				_, _ = historyBlock(cfg, pp.h.assets, sel, &lineStatus{}, &info)
				_, _ = loadHistoryAnchorsSummary(pp.dir, "source0")
			}
		}()
	}

	// Sequential writer performing appends, compactions, and a final done state.
	for i := range 20 {
		c.addAnchor(history.HistoryAnchor{
			Chat:     fmt.Sprintf("chat-%d", i%5),
			Source:   "source0",
			Position: fmt.Sprintf("%d", i+10),
			At:       now.Add(time.Duration(i) * time.Second),
			Mine:     true,
		})
		if i%7 == 0 {
			c.needsCompact = true
		}
		if err := saveHistoryAnchors(pp.dir, "source0", c, now.Add(time.Duration(i+1)*time.Second)); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("saveHistoryAnchors iter %d: %v", i, err)
		}
	}
	c.Done = true
	c.Years[0].Done = true
	if err := saveHistoryAnchors(pp.dir, "source0", c, now.Add(time.Minute)); err != nil {
		close(stop)
		wg.Wait()
		t.Fatal(err)
	}

	close(stop)
	wg.Wait()

	final, err := loadHistoryAnchorsSummary(pp.dir, "source0")
	if err != nil {
		t.Fatal(err)
	}
	if !final.Done {
		t.Fatalf("final summary Done = false, want true")
	}
}

func TestSupervisedJobsPlanChangedBeforeRun(t *testing.T) {
	pp, ctl, slot := jobPair(t, &pairChat{id: "g", kind: "group"}, false)
	changeStatus(t, pp.dir, func(st *lineStatus) { st.State = "resting"; st.Until = time.Now().Add(time.Hour) })
	pp.sel.Messages.Rules["group"] = kb.MessageRule{On: true}
	check := func(reason string) {
		jobs := ctl.JobSnapshots(t.Context(), slot)
		if len(jobs) != 1 || jobs[0].State != "waiting_confirmation" || jobs[0].ReasonCode != reason {
			t.Fatalf("%s: %+v", reason, jobs)
		}
	}
	check("widened")
	ctl.dispatch(t.Context(), slot, nil)
	check("not_approved")
	// Older drivers leave the previous rest window in place on revocation.
	changeStatus(t, pp.dir, func(st *lineStatus) { st.State = "resting"; st.Until = time.Now().Add(time.Hour) })
	check("not_approved")
}

func TestSupervisedJobsListedChatsFinishBeforeAnchors(t *testing.T) {
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), false)
	pp.accelerate(t)
	if st := pp.state(t, "a"); !st.Finished() {
		t.Fatal("listed chat not finished", st)
	}
	check := func(want string) string {
		t.Helper()
		jobs := ctl.JobSnapshots(t.Context(), slot)
		if len(jobs) != 1 || string(jobs[0].State) != want {
			t.Fatalf("want %s, got %+v", want, jobs)
		}
		return jobs[0].Cursor
	}
	check("completed")
	changeStatus(t, pp.dir, func(st *lineStatus) { st.State = "running"; st.Calls = 31 })
	first := check("running")
	changeStatus(t, pp.dir, func(st *lineStatus) { st.Calls++ })
	if next := check("running"); next == first || !strings.HasPrefix(next, "calls=32,read=") {
		t.Fatalf("anchor progress %s -> %s", first, next)
	}
	changeStatus(t, pp.dir, func(st *lineStatus) { st.State = "idle" })
	save := func(done bool, chat string) {
		t.Helper()
		c := &historyAnchorsCache{Source: "source0", Done: done, Anchors: []history.HistoryAnchor{{Chat: chat, Position: "42"}}}
		if err := saveHistoryAnchors(pp.dir, "source0", c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	save(false, "a")
	check("unknown")
	save(true, "unlisted")
	check("unknown")
	save(true, "a")
	check("completed")
}

func TestSupervisedJobsStaleAnchorsDoNotBlockWholeOnlySelection(t *testing.T) {
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), true)
	pp.sel.Messages.Rules[kb.RuleMine] = kb.MessageRule{}
	pp.sel.Messages.Rules[kb.RuleMentions] = kb.MessageRule{}
	pp.horizon(t, 365)
	pp.accelerate(t)
	if st := pp.state(t, "a"); !st.Finished() {
		t.Fatal("listed chat not finished", st)
	}
	for _, tc := range []struct {
		name string
		done bool
		chat string
	}{
		{"incomplete stale anchors", false, "a"},
		{"stale unlisted anchor", true, "unlisted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &historyAnchorsCache{Source: "source0", Done: tc.done, Anchors: []history.HistoryAnchor{{Chat: tc.chat, Position: "42"}}}
			if err := saveHistoryAnchors(pp.dir, "source0", c, time.Now()); err != nil {
				t.Fatal(err)
			}
			// Re-running the driver confirms completion() itself considers the source done.
			pp.accelerate(t)
			jobs := ctl.JobSnapshots(t.Context(), slot)
			if len(jobs) != 1 || string(jobs[0].State) != "completed" {
				t.Fatalf("want completed for whole-only selection with %s, got %+v", tc.name, jobs)
			}
		})
	}
}

func TestSupervisedJobsWidenedAnchorHorizonNotCompleted(t *testing.T) {
	pp, ctl, slot := jobPair(t, pairWhole("a", 2), false)
	pp.horizon(t, 30)
	pp.accelerate(t)

	now := time.Now().UTC()
	cut30 := pp.h.assets.CutoffFor(30)
	c := &historyAnchorsCache{
		Source:  "source0",
		Done:    true,
		Since:   cut30,
		Years:   []historyAnchorYear{{Since: cut30, Until: now, Year: now.Year(), Done: true}},
		Anchors: []history.HistoryAnchor{{Chat: "a", Position: "1", At: now.Add(-time.Hour), Mine: true}},
	}
	if err := saveHistoryAnchors(pp.dir, "source0", c, now); err != nil {
		t.Fatal(err)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("30-day covered cache: got %+v, want completed", jobs)
	}

	pp.horizon(t, 365)
	// Mark listed chat done under the widened plan so only the anchor horizon remains unfinished.
	need := pp.h.assets.Selection().Need("source0", history.HistoryChat{ID: "a", Kind: "dm", Source: "source0"})
	if err := seedHistory(t, pp.h.assets.DataDir(), archiveID("source0", "a"), history.HistoryState{
		Connector: "source0", SourceID: "a", Source: "source0", Mode: history.HistoryFull,
		State: history.HistoryDone, Plan: &need,
	}); err != nil {
		t.Fatal(err)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) == "completed" {
		t.Fatalf("widened 365-day horizon reported premature completed: %+v", jobs)
	}

	// Extending the anchor cache to cover 365 days restores completed.
	cut365 := pp.h.assets.CutoffFor(365)
	c.Since = cut365
	c.Years[0].Since = cut365
	c.Done = true
	if err := saveHistoryAnchors(pp.dir, "source0", c, now); err != nil {
		t.Fatal(err)
	}
	if jobs := ctl.JobSnapshots(t.Context(), slot); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("365-day covered cache: got %+v, want completed", jobs)
	}
}
