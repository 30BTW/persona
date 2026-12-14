package kbhistory

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// A deferred page keeps the cursor, leaves the conversation unfinished and removes it from the active queue until
// the read mode changes or a person requeues it.
func TestHistoryDeferredKeepsCursorAndWaits(t *testing.T) {
	start := recentStart(60, time.Hour)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kbwire.SourceMessage{"a": historyConv("a", 60, start, time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 2 {
			// A different cursor in the answer must not replace the preserved one: nothing past the gap is committed.
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap", Older: "must-not-stick"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()

	st := ht.state("a")
	if st.State != kbwire.HistoryDeferred || st.Finished() {
		t.Fatalf("state %+v", st)
	}
	if st.Cursor != "45" || st.Deferred != 1 || st.DeferredReason != "local_gap" || st.DeferredFill != "local" {
		t.Fatalf("deferred state %+v", st)
	}
	if st.Read != 15 || st.Written != 15 {
		t.Fatalf("the page before the gap was not counted: %+v", st)
	}
	if got := src.count("page"); got != 2 {
		t.Fatalf("pages %d, want 2: %v", got, src.calls)
	}
	status := ReadStatus(ht.data)[testSource]
	chatRef := historyHash(ht.d.key, testSource, "a")
	chat, ok := status.Chats[chatRef]
	if !ok || chat.Read != st.Read || chat.Written != st.Written || chat.Deferred != 1 || chat.State != kbwire.HistoryDeferred {
		t.Fatalf("status chat %q: %+v (all %+v)", chatRef, chat, status.Chats)
	}
	if status.Read != st.Read || status.Written != st.Written || status.Deferred != 1 || status.DeferredChats != 1 || status.HistoryFill != "local" {
		t.Fatalf("status totals %+v", status)
	}

	// Another scheduler round only refreshes the source list; it must not read the deferred chat again.
	ht.run()
	if got := src.count("page"); got != 2 {
		t.Fatalf("deferred chat was retried: %d pages: %v", got, src.calls)
	}
	if got := ReadStatus(ht.data)[testSource].State; got != "deferred" {
		t.Fatalf("source state %q, want deferred", got)
	}
}

// A different reported read mode releases every deferred conversation at its preserved cursor.
func TestHistoryDeferredRequeuedOnFillChange(t *testing.T) {
	ht, src := deferredHistory(t)
	before := ht.state("a").Cursor

	src.mu.Lock()
	src.info.HistoryFill = "ephemeral"
	src.mu.Unlock()
	ht.run()

	st := ht.state("a")
	if st.State != kbwire.HistoryDone || st.Cursor != "" {
		t.Fatalf("state after the mode change %+v", st)
	}
	if st.Deferred != 1 || st.DeferredReason != "" || st.DeferredFill != "" {
		t.Fatalf("the deferral count must stay while the waiting marker clears: %+v", st)
	}
	src.mu.Lock()
	firstAfter := src.queries[2].Before
	src.mu.Unlock()
	if firstAfter != before {
		t.Fatalf("resume query before %q, want preserved cursor %q", firstAfter, before)
	}
	status := ReadStatus(ht.data)[testSource]
	if status.DeferredChats != 0 || status.Deferred != 1 || status.HistoryFill != "ephemeral" {
		t.Fatalf("status after requeue %+v", status)
	}
}

// kb_history_resume with requeue_deferred does the same without a mode change, through the tool argument.
func TestHistoryDeferredRequeueArgument(t *testing.T) {
	ht, _ := deferredHistory(t)
	before := ht.state("a").Cursor
	tools := historyToolsForDeferredTest(ht)
	out, err := tools.Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, i18n.T(i18n.En, "assistant-kb_history.resume_requeued", i18n.Args{"count": 1})) {
		t.Fatalf("resume answer %q", out)
	}
	if st := ht.state("a"); st.State != kbwire.HistoryRunning || st.Cursor != before {
		t.Fatalf("requeued state %+v", st)
	}
	ht.run()
	if st := ht.state("a"); st.State != kbwire.HistoryDone {
		t.Fatalf("did not finish from the preserved cursor: %+v", st)
	}
}

// STOP still wins when a page also says deferred: source and disk stop gates are not weakened by deferral.
func TestHistoryStopWinsOverDeferred(t *testing.T) {
	src := &fakeHistory{
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kbwire.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 1 {
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap",
				Pace: &connectorwire.Pace{Stop: true, Reason: "disk guard"}}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if _, stopped := ReadStop(ht.e); !stopped {
		t.Fatal("the source's stop did not write STOP")
	}
	if st := ht.state("a"); st.State != kbwire.HistoryPaused {
		t.Fatalf("state %+v, want paused by the stop", st)
	}
}

// media: false skips attachment fetches for that source without changing the connector's media capability.
func TestHistoryMediaDisabledPerSource(t *testing.T) {
	msgs := historyConv("a", 20, recentStart(20, time.Hour), time.Hour)
	msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-5"}
	src := &fakeHistory{info: assistantwire.ArchiveSource{ID: testSource, History: true, Media: true},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}}, convs: map[string][]kbwire.SourceMessage{"a": msgs}}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Media = assistantwire.KBHistoryMediaOff
	ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
	ht.plan(true, nil)
	ht.run()
	if got := src.count("media"); got != 0 {
		t.Fatalf("media calls %d: %v", got, src.calls)
	}
	if st := ht.state("a"); st.State != kbwire.HistoryDone {
		t.Fatalf("import did not finish: %+v", st)
	}
}

func TestHistoryLocalPaceProfile(t *testing.T) {
	p := localPaceFor(assistantwire.KBHistorySource{})
	if p.Profile != historyProfileLocal || p.Interval != (assistantwire.KBRange{0.08, 0.22}) || p.Skew != 1.5 ||
		p.Batch != (assistantwire.KBRange{500, 1000}) || p.Rest != (assistantwire.KBRange{0.05, 0.15}) ||
		p.LongRestEvery[1] != 0 || p.QuietPerDay[1] != 0 || p.PageLimit != historyLocalPageLimit ||
		p.IntervalCap != 2*time.Second || p.SlowFloor != 5*time.Second || p.VerySlow != 15*time.Second ||
		p.SlowRest != (assistantwire.KBRange{10, 30}) || p.VerySlowRest != 30*time.Second || p.VerySlowWatch != 0 {
		t.Fatalf("local pace %+v", p)
	}
	// An explicit remote profile ("careful" / "standard") protects remote calls without throttling local history reads,
	// while explicit page_limit and slow_factor still apply safely to the local track.
	remoteInt := assistantwire.KBRange{5, 10}
	remoteQuiet := assistantwire.KBRange{1, 2}
	src := assistantwire.KBHistorySource{
		Profile:            "careful",
		IntervalSeconds:    &remoteInt,
		QuietPeriodsPerDay: &remoteQuiet,
		PageLimit:          40,
		SlowFactor:         2,
	}
	lp := localPaceFor(src)
	if lp.Profile != historyProfileLocal || lp.Interval != (assistantwire.KBRange{0.16, 0.44}) ||
		lp.Rest != (assistantwire.KBRange{0.1, 0.3}) || lp.QuietPerDay[1] != 0 || lp.PageLimit != 40 ||
		lp.IntervalCap != 2*time.Second || lp.SlowFloor != 5*time.Second || lp.VerySlow != 15*time.Second ||
		lp.SlowRest != (assistantwire.KBRange{10, 30}) || lp.VerySlowRest != 30*time.Second || lp.VerySlowWatch != 0 {
		t.Fatalf("local pace under careful remote config %+v", lp)
	}
	rp := PaceFor(src)
	if rp.Profile != "careful" || rp.Interval != (assistantwire.KBRange{10, 20}) || rp.QuietPerDay != remoteQuiet || rp.PageLimit != 40 ||
		rp.IntervalCap != time.Minute || rp.SlowFloor != 2*time.Second || rp.VerySlow != 5*time.Second ||
		rp.SlowRest != (assistantwire.KBRange{600, 1200}) || rp.VerySlowRest != 30*time.Minute || rp.VerySlowWatch != 30*time.Minute {
		t.Fatalf("remote pace %+v", rp)
	}
	// PageLimit on localPaceFor never exceeds connectorwire.HistoryMost.
	if got := localPaceFor(assistantwire.KBHistorySource{PageLimit: 500}).PageLimit; got != connectorwire.HistoryMost {
		t.Fatalf("local page_limit cap = %d, want %d", got, connectorwire.HistoryMost)
	}
}

// deferredHistory is one chat whose second page defers in local mode.
func deferredHistory(t *testing.T) (*historyTest, *fakeHistory) {
	t.Helper()
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kbwire.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 2 {
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if st := ht.state("a"); st.State != kbwire.HistoryDeferred {
		t.Fatalf("setup state %+v", st)
	}
	return ht, src
}

func historyToolsForDeferredTest(ht *historyTest) *Tools {
	return NewTools(Host{
		Lang:     func(context.Context) i18n.Lang { return i18n.En },
		Assets:   func(context.Context) (Assets, error) { return ht.e, nil },
		Settings: func(context.Context) *assistantwire.KBHistory { return ht.cfg },
		Location: func(context.Context) *time.Location { return time.UTC },
		Deps:     func(string) Deps { return Deps{Data: ht.data} },
		Running:  ht.d.running,
		Instance: "tool",
		Wake:     func() {},
	})
}

// With the driver lock held, resume asks the driver to requeue later instead of writing state files itself.
func TestHistoryResumeRequeueWaitsForLock(t *testing.T) {
	ht, _ := deferredHistory(t)
	lock, _, err := lockHistory(ht.data, "other", ht.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	out, err := historyToolsForDeferredTest(ht).Call(context.Background(), "kb_history_resume",
		[]byte(`{"source":"chat","requeue_deferred":true}`))
	if err != nil {
		lock.release()
		t.Fatal(err)
	}
	if !strings.Contains(out, i18n.T(i18n.En, "assistant-kb_history.resume_requeue_pending")) {
		t.Fatalf("answer %q", out)
	}
	if st := ht.state("a"); st.State != kbwire.HistoryDeferred {
		t.Fatalf("the tool wrote state while locked: %+v", st)
	}
	if st := ReadStatus(ht.data)[testSource]; !st.RequeueDeferred {
		t.Fatalf("pending marker not set: %+v", st)
	}
	lock.release()

	ht.run()
	if st := ht.state("a"); st.State != kbwire.HistoryDone {
		t.Fatalf("driver did not consume the pending requeue: %+v", st)
	}
	if st := ReadStatus(ht.data)[testSource]; st.RequeueDeferred {
		t.Fatal("driver kept the consumed pending marker")
	}
}

// An ordinary resume must not consume a requeue request another page change already set.
func TestHistoryOrdinaryResumeKeepsPendingRequeue(t *testing.T) {
	ht, _ := deferredHistory(t)
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) { st.RequeueDeferred = true })
	if _, err := historyToolsForDeferredTest(ht).Call(context.Background(), "kb_history_resume",
		[]byte(`{"source":"chat"}`)); err != nil {
		t.Fatal(err)
	}
	if st := ReadStatus(ht.data)[testSource]; !st.RequeueDeferred {
		t.Fatal("ordinary resume cleared an unconsumed requeue marker")
	}
}

// A chat still carrying the old DeferredFill releases the source even if source-level status was already replaced.
func TestHistoryDeferredReleaseChecksChatFill(t *testing.T) {
	ht, _ := deferredHistory(t)
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
		st.HistoryFill, st.RequeueDeferred = "ephemeral", false
	})
	p, ok, err := ht.e.LoadPlan(testSource)
	if err != nil || !ok {
		t.Fatalf("plan %v %v", ok, err)
	}
	sel := ht.e.Selection()
	d := &historyDriver{data: ht.data}
	if !d.deferredReleaseDue(testSource, p, ht.e, sel, &assistantwire.ArchiveSource{HistoryFill: "ephemeral"}) {
		t.Fatal("the chat's own deferred fill was ignored")
	}
}

// When a page switches from local to ephemeral mid-run, the next page immediately routes to remotePacer (careful)
// instead of staying on localPacer, and consumes the mode change in the same run.
func TestHistoryLocalSwitchesToRemoteWhenFillChanges(t *testing.T) {
	msgs := historyConv("a", 60, recentStart(60, time.Hour), time.Hour)
	var pageTimes []time.Time
	var pageLimits []int
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kbwire.SourceMessage{"a": msgs},
	}
	src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		pageTimes = append(pageTimes, src.clock.Now())
		pageLimits = append(pageLimits, q.Limit)
		if n == 1 {
			return connectorwire.HistoryPage{Messages: []kbwire.SourceMessage{msgs[59]}, More: true, Older: "45", Fill: "ephemeral"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = ""
	ht.cfg.Sources[0].PageLimit = 0 // let each track pick its own default page limit
	ht.plan(true, nil)
	start := ht.clock.Now()
	ht.run()
	if len(pageTimes) < 2 {
		t.Fatalf("expected run to continue on remotePacer after fill switch, got %d pages", len(pageTimes))
	}
	if firstGap := pageTimes[0].Sub(start); firstGap > time.Second {
		t.Fatalf("first local page waited %v, want fast local interval", firstGap)
	}
	if pageLimits[0] != historyLocalPageLimit {
		t.Fatalf("first local page limit = %d, want %d", pageLimits[0], historyLocalPageLimit)
	}
	// Page 2 must immediately use remotePacer (careful: >= 2s interval and default limit 50).
	if secondGap := pageTimes[1].Sub(pageTimes[0]); secondGap < 2*time.Second {
		t.Fatalf("second page after switch to ephemeral waited only %v, want careful >= 2s", secondGap)
	}
	if pageLimits[1] != historyPageLimit {
		t.Fatalf("second page limit after switch to ephemeral = %d, want %d", pageLimits[1], historyPageLimit)
	}
	if st := ReadStatus(ht.data)[testSource]; st.RequeueDeferred || st.HistoryFill != "ephemeral" {
		t.Fatalf("status %+v", st)
	}
}

func requestLiveRequeue(t *testing.T, ht *historyTest) {
	t.Helper()
	if _, err := historyToolsForDeferredTest(ht).Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
		t.Fatal(err)
	}
	if !ht.d.status(testSource).RequeueDeferred || ht.state("a").State != kbwire.HistoryDeferred {
		t.Fatal("resume must leave the checkpoint to the active writer")
	}
}

func TestHistoryLiveRequeue(t *testing.T) {
	for _, mode := range []string{"page", "retry_wait", "fill", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ht, src := deferredHistory(t)
			before := ht.state("a")
			src.chats = append(src.chats, connectorwire.HistoryChat{ID: "b", Kind: "dm"})
			src.convs["b"] = historyConv("b", 20, recentStart(20, time.Minute), time.Minute)
			ht.plan(true, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var deadline time.Time
			requested, resumed := false, false
			ht.d.sleep = func(ctx context.Context, d time.Duration) error {
				if mode == "retry_wait" && !requested && ht.d.status(testSource).State == "retry_wait" {
					deadline = ht.state("b").RetryAt
					requestLiveRequeue(t, ht)
					requested = true
				}
				return ht.clock.Sleep(ctx, d)
			}
			src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if n == 3 {
					if q.Chat != "b" {
						t.Fatalf("unexpected initial query %+v", q)
					}
					switch mode {
					case "retry_wait":
						return retryPage(7), nil, true
					case "fill":
						return connectorwire.HistoryPage{Messages: src.convs["b"][5:], More: true, Older: "5", Fill: "ephemeral"}, nil, true
					default:
						requestLiveRequeue(t, ht)
						requestLiveRequeue(t, ht)
						if mode == "cancel" {
							cancel()
						}
					}
				} else if q.Chat == "a" && !resumed {
					resumed = true
					if q.Before != before.Cursor || ht.d.status(testSource).RequeueDeferred || ht.state("a").Written != before.Written {
						t.Fatalf("bad resume %+v, checkpoint %+v", q, ht.state("a"))
					}
					if mode == "retry_wait" && !ht.clock.Now().Before(deadline) {
						t.Fatal("deferred chat waited for an unrelated retry")
					}
				} else if q.Chat == "b" && ht.clock.Now().Before(deadline) {
					t.Fatal("retry deadline skipped")
				}
				return connectorwire.HistoryPage{}, nil, false
			}
			err := ht.d.runOnce(ctx)
			if mode == "cancel" {
				if err != context.Canceled || !ht.d.status(testSource).RequeueDeferred || ht.state("a").Cursor != before.Cursor {
					t.Fatalf("lost request on cancellation: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if st := ht.d.status(testSource); !resumed || st.State != "done" || st.RequeueDeferred || st.DeferredChats != 0 || st.Read != 80 || st.Written != 80 || src.most.Load() != 1 || ht.state("a").Deferred != 1 {
				t.Fatalf("incomplete live release %+v calls %v", st, src.calls)
			}
		})
	}
}

func TestHistoryRequeueAcknowledgesOnlyObservedRequest(t *testing.T) {
	var st SourceStatus
	st.requestRequeue()
	observed := st
	st.requestRequeue()
	st.acknowledgeRequeue(observed)
	if !st.RequeueDeferred {
		t.Fatal("acknowledged a request received during the scan")
	}
	st.acknowledgeRequeue(st)
	if st.RequeueDeferred {
		t.Fatal("current request was not consumed")
	}
}

func TestHistoryLiveRequeueRetainsRequestOnCheckpointFailure(t *testing.T) {
	ht, src := deferredHistory(t)
	src.chats = append(src.chats, connectorwire.HistoryChat{ID: "b", Kind: "dm"})
	src.convs["b"] = historyConv("b", 5, recentStart(5, time.Minute), time.Minute)
	ht.plan(true, nil)
	path := StatePathFor(ht.data, archiveID(testSource, "a"))
	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		requestLiveRequeue(t, ht)
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht.run()
	if st := ht.d.status(testSource); !st.RequeueDeferred || st.State != "stopped" {
		t.Fatalf("lost failed release: %+v", st)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if err := ht.e.RemoveStop(); err != nil {
		t.Fatal(err)
	}
	src.hook = nil
	ht.run()
	if st := ht.d.status(testSource); st.RequeueDeferred || st.State != "done" || st.Written != 65 {
		t.Fatalf("failed to recover: %+v", st)
	}
}
