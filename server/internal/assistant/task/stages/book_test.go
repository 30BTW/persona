package stages_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	prOld = "https://github.com/example/app/pull/10"
	prNow = "https://github.com/example/app/pull/12"
	prNew = "https://github.com/example/app/pull/13"
)

var (
	errDown = errors.New("database unavailable")
	at      = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
)

// host is the assistant and its store, which keeps the stages in one setting.
type host struct {
	mu         sync.Mutex
	saved      json.RawMessage
	saves      int
	unreadable bool
	unwritable bool
}

func (h *host) StageStore() stages.Store { return h }
func (h *host) Logf(string, ...any)      {}
func (h *host) Write(ctx context.Context, write func(context.Context) error) error {
	return write(ctx)
}

func (h *host) Setting(_ context.Context, _ string, out any) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unreadable {
		return false, errDown
	}
	return true, json.Unmarshal(h.saved, out)
}

func (h *host) PutSetting(_ context.Context, _ string, value any) (err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.saves++
	if h.unwritable {
		return errDown
	}
	h.saved, err = json.Marshal(value)
	return err
}

func (h *host) fail(read, write bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unreadable, h.unwritable = read, write
}

// stored is a host whose store has st as task a's stage, and another task's.
func stored(t *testing.T, st stages.TodoStage) *host {
	t.Helper()
	raw, err := json.Marshal(map[string]stages.TodoStage{"a": st, "other": {Stage: "merge", PR: prOld, Kind: "code"}})
	if err != nil {
		t.Fatal(err)
	}
	return &host{saved: raw}
}

func inputs(excluded ...string) stages.RuntimeInputs {
	off := map[string]bool{}
	for _, url := range excluded {
		off[taskapp.NormalizePRURL(url)] = true
	}
	return stages.NewRuntimeInputs(func() string { return taskapp.DeliveryGateMerged }, "", false, func(pr string, earlier []string) (urls []string) {
		for _, url := range append([]string{pr}, earlier...) {
			if url != "" && !off[taskapp.NormalizePRURL(url)] {
				urls = append(urls, url)
			}
		}
		return urls
	}, off)
}

// change is one of the book's changes of task a; it reports whether it was kept.
type change struct {
	name string
	do   func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool
}

func follower(told func(stages.TodoStage)) stages.Follower {
	return stages.NewFollower(func() error { return nil }, func(_, after stages.TodoStage) { told(after) })
}

func open() bool { return true }

// saved are the changes that hold only once they are saved, each one a change of busy.
var saved = []change{
	{"Advance", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.Advance(ctx, "a", stages.NewStep("merge", prNew, ""), open, told)
	}},
	{"RecordDelivery", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.RecordDelivery(ctx, "a", stages.TodoDelivery{State: stages.DeliveryMerged, At: at}, time.Time{}, false, told)
	}},
	{"MarkHoldTold", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.MarkHoldTold(ctx, "a", at, at.Add(time.Hour), told)
	}},
	{"ForgetPR", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.ForgetPR(ctx, "a", prNow, "", func(stages.TodoStage) error { return nil }, told) == nil
	}},
	{"PrunePRs", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.PrunePRs(ctx, "a", map[string]bool{taskapp.NormalizePRURL(prNow): true}, told) == nil
	}},
	{"FollowPRs", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) (kept bool) {
		b.FollowPRs(ctx, "a", []string{prNew}, func(st stages.TodoStage) { kept = true; told(st) })
		return kept
	}},
	{"ObservePR", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		_, _, err := b.ObservePR(ctx, "a", stages.TodoPRStatus{URL: prNow, State: "merged", CheckedAt: at.Add(time.Hour)}, nil,
			func(stages.TodoPRStatus, *stages.TodoPRStatus) (map[string]any, error) { return nil, nil },
			func(st stages.TodoStage, _ stages.Observed) { told(st) })
		return err == nil
	}},
	{"ObserveClosed", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		return b.ObserveClosed(ctx, "a", stages.TodoPRStatus{URL: prNow, State: "closed", CheckedAt: at.Add(time.Hour)}, told) == nil
	}},
	{"RecordReport", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		kept, _ := b.RecordReport(ctx, "a", stages.NewReport(assistantwire.TaskPhaseDone, "", nil, nil, "", at.Add(time.Hour)), inputs(),
			func() (bool, error) { return false, nil }, follower(told))
		return kept
	}},
	{"Working", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		kept, _ := b.Working(ctx, "a", at.Add(time.Hour), time.Time{}, false, follower(told))
		return kept
	}},
	{"StartSent", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		kept, _ := b.StartSent(ctx, "a", &db.TodoRun{}, follower(told))
		return kept
	}},
	{"WaitFor", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		kept, _ := b.WaitFor(ctx, "a", assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate}, at.Add(time.Hour), follower(told))
		return kept
	}},
	{"EndWait", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) bool {
		kept, _ := b.EndWait(ctx, "a", at.Add(2*time.Hour), follower(told))
		return kept
	}},
}

// observed are the changes the memory has even when they cannot be saved: each is looked at again anyway.
var observed = []change{
	{"SetCheck", func(ctx context.Context, b *stages.Book, _ func(stages.TodoStage)) bool {
		return b.SetCheck(ctx, "a", &assistantwire.TaskCheck{At: at})
	}},
	{"WatchDeploy", func(ctx context.Context, b *stages.Book, _ func(stages.TodoStage)) bool {
		b.WatchDeploy(ctx, "legacy", stages.DeployWatch{PR: prNow, Since: at})
		st, _ := b.Of(ctx, "legacy")
		return st.Deploy != nil
	}},
	{"Restage", func(ctx context.Context, b *stages.Book, told func(stages.TodoStage)) (kept bool) {
		b.Restage(ctx, "legacy", stages.ReportChannel("m", "s", false), func() stages.KindEvidence { return stages.NewKindEvidence("", "Fix the crash", nil) }, told)
		st, _ := b.Of(ctx, "legacy")
		return len(st.NoReportChannelSessions) > 0
	}},
}

// busy is a stage every change above changes.
func busy() stages.TodoStage {
	return stages.TodoStage{Stage: "review", Kind: "code", PR: prNow, PRs: []string{prOld},
		PRStatus:        &stages.TodoPRStatus{URL: prNow, State: "open", CheckedAt: at},
		EarlierPRStatus: map[string]stages.TodoPRStatus{prOld: {URL: prOld, State: "merged", CheckedAt: at}},
		Delivery:        &stages.TodoDelivery{State: stages.DeliveryPR, Unblock: stages.UnblockUser, At: at},
		Phase:           assistantwire.TaskPhaseWaiting, WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate, Until: at.Add(2 * time.Hour)}, RuntimeAt: at}
}

func TestWorkingKeepsWaitFromTheCurrentRound(t *testing.T) {
	st := busy()
	st.Check = &assistantwire.TaskCheck{Verdict: "waiting", WorkSince: at}
	for _, delta := range []time.Duration{0, time.Minute, -time.Minute} {
		t.Run(delta.String(), func(t *testing.T) {
			b := stages.New(stored(t, st))
			kept, err := b.Working(t.Context(), "a", at.Add(time.Hour), at.Add(delta), false, follower(func(stages.TodoStage) {}))
			current, _ := b.Of(t.Context(), "a")
			if delta > 0 {
				if err != nil || !kept || current.Phase != assistantwire.TaskPhaseWorking || current.WaitState != nil || current.Check != nil {
					t.Fatalf("old wait and check were not cleared: stage=%+v kept=%v err=%v", current, kept, err)
				}
			} else if err != nil || kept || current.Phase != st.Phase || !reflect.DeepEqual(current.WaitState, st.WaitState) || !reflect.DeepEqual(current.Check, st.Check) {
				t.Fatalf("fresh wait or check changed: stage=%+v kept=%v err=%v", current, kept, err)
			}
		})
	}
}

// A change that could not be saved is not in memory either and nobody hears of it; saved, it is in both.
func TestFailedSaveLeavesTheStageAsItWas(t *testing.T) {
	for _, c := range saved {
		t.Run(c.name, func(t *testing.T) {
			h, ctx, told := stored(t, busy()), t.Context(), 0
			b := stages.New(h)
			before := b.All(ctx)
			h.fail(false, true)
			if c.do(ctx, b, func(stages.TodoStage) { told++ }) || told != 0 {
				t.Fatalf("kept although it was not saved (told %d times)", told)
			}
			if got := b.All(ctx); h.saves != 1 || !reflect.DeepEqual(got, before) {
				t.Fatalf("after %d failed saves: %+v, want %+v", h.saves, got, before)
			}
			h.fail(false, false)
			var heard stages.TodoStage
			if !c.do(ctx, b, func(st stages.TodoStage) { told++; heard = st }) || told != 1 {
				t.Fatalf("not kept once the store is back (told %d times)", told)
			}
			now, _ := b.Of(ctx, "a")
			again := stages.New(h).All(ctx)
			if reflect.DeepEqual(now, before["a"]) || !reflect.DeepEqual(now, heard) || !reflect.DeepEqual(again["other"], before["other"]) {
				t.Fatalf("kept %+v, told %+v, the other task's %+v", now, heard, again["other"])
			}
			if got, want := jsonOf(t, again["a"]), jsonOf(t, now); got != want {
				t.Fatalf("saved %s, want %s", got, want)
			}
		})
	}
	for _, c := range observed {
		t.Run(c.name, func(t *testing.T) {
			h, ctx := stored(t, busy()), t.Context()
			h.fail(false, true)
			if b := stages.New(h); !c.do(ctx, b, func(stages.TodoStage) {}) || h.saves != 1 {
				t.Fatalf("not in memory after %d failed saves", h.saves)
			}
		})
	}
}

func jsonOf(t *testing.T, st stages.TodoStage) string {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// While the stages cannot be read every change is refused and nothing is saved over them; then they are read again.
func TestUnreadStagesTakeNoChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a failed read is not repeated at once
		h, ctx := stored(t, busy()), t.Context()
		h.fail(true, false)
		b := stages.New(h)
		for _, c := range append(append([]change{}, saved...), observed...) {
			if c.do(ctx, b, func(stages.TodoStage) { t.Errorf("%s was told of", c.name) }) {
				t.Errorf("%s was kept", c.name)
			}
		}
		if _, read := b.Of(ctx, "a"); read || b.All(ctx) != nil || h.saves != 0 {
			t.Fatalf("read %v, %d saves", read, h.saves)
		}
		h.fail(false, false)
		if got := b.All(ctx); len(got) != 2 || got["a"].PR != prNow || got["other"].PR != prOld {
			t.Fatalf("read again: %+v", got)
		}
	})
}

// The next change of a stage waits until the one before it is told, so the to-dos never show them in the wrong order.
// Readers do not wait.
func TestTheNextChangeWaitsUntilThisOneIsTold(t *testing.T) {
	h, ctx := stored(t, busy()), t.Context()
	b := stages.New(h)
	telling, tell := make(chan struct{}), make(chan struct{})
	asked, done := make(chan struct{}), make(chan struct{})
	go b.RecordDelivery(ctx, "a", stages.TodoDelivery{State: stages.DeliveryMerged, At: at}, time.Time{}, false, func(stages.TodoStage) {
		close(telling)
		<-tell
	})
	<-telling
	go func() {
		defer close(done)
		b.Advance(ctx, "a", stages.NewStep("merge", "", ""), func() bool { close(asked); return true }, func(stages.TodoStage) {})
	}()
	select {
	case <-asked:
		t.Error("a change began before the one under way was told")
	case <-time.After(50 * time.Millisecond):
	}
	if st, read := b.Of(ctx, "a"); !read || st.Delivery.State != stages.DeliveryMerged || st.Stage != "review" {
		t.Errorf("a reader sees %+v (read %v)", st, read)
	}
	close(tell)
	<-done
	if st, _ := b.Of(ctx, "a"); st.Stage != "merge" || st.Delivery.State != stages.DeliveryMerged {
		t.Errorf("after both changes: %+v", st)
	}
}

// A PR taken off the deliveries is waited for no longer: the delivery's merge ends the provider's wait for it.
func TestProviderWaitSkipsHistoricalReference(t *testing.T) {
	b := stages.New(stored(t, stages.TodoStage{
		PR: prNow, PRStatus: &stages.TodoPRStatus{URL: prNow, State: "open", CheckedAt: at},
		PRs: []string{prOld}, EarlierPRStatus: map[string]stages.TodoPRStatus{prOld: {URL: prOld, State: "open", Checks: "pending"}},
		Phase: assistantwire.TaskPhaseWaiting, ObservedWait: true, WaitState: &assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: prOld}},
	}))
	in := inputs(prOld)
	st, seen, err := b.ObservePR(t.Context(), "a", stages.TodoPRStatus{URL: prNow, State: "merged", CheckedAt: at.Add(time.Hour)}, &in,
		func(stages.TodoPRStatus, *stages.TodoPRStatus) (map[string]any, error) { return nil, nil }, func(stages.TodoStage, stages.Observed) {})
	if err != nil || seen.Stale() || seen.Same() || seen.Replaced() {
		t.Fatalf("observed %+v: %v", seen, err)
	}
	if st.Phase != assistantwire.TaskPhaseReviewing || st.WaitState != nil || st.Delivery == nil || st.Delivery.State != stages.DeliveryMerged {
		t.Fatalf("a reference was treated as pending delivery: phase=%s wait=%+v delivery=%+v", st.Phase, st.WaitState, st.Delivery)
	}
}

func TestSlimCloseoutSkipTracking(t *testing.T) {
	b := stages.New(&host{})
	if b.HasSlimCloseoutSkip("", "s1") || b.HasSlimCloseoutSkip("box", "") {
		t.Fatal("empty key must never match")
	}
	b.NoteSlimCloseoutSkip("", "s1")
	b.NoteSlimCloseoutSkip("box", "")
	b.NoteSlimCloseoutSkip("box", "s1")
	if !b.HasSlimCloseoutSkip("box", "s1") {
		t.Fatal("expected noted session to be tracked")
	}
	if b.HasSlimCloseoutSkip("box", "s2") {
		t.Fatal("unrelated session must not match")
	}
	b.ClearSlimCloseoutSkip("box", "s1")
	if b.HasSlimCloseoutSkip("box", "s1") {
		t.Fatal("cleared session must not match")
	}
}

func TestReportChannelPositiveVerificationPersistedAndFailClosed(t *testing.T) {
	ctx := t.Context()
	h := stored(t, stages.TodoStage{Stage: "develop", Kind: "code"})
	b := stages.New(h)

	// Pre-upgrade/unmarked session starts unverified (fail-closed).
	st, read := b.Of(ctx, "a")
	if !read || st.HasVerifiedReportChannel("box", "s1") {
		t.Fatalf("unmarked stage must stay fail-closed: read=%v stage=%+v", read, st)
	}

	// Recording verified=true persists VerifiedReportChannelSessions even when Kind does not change.
	savesBefore := h.saves
	b.Restage(ctx, "a", stages.ReportChannel("box", "s1", true), func() stages.KindEvidence {
		return stages.NewKindEvidence("", "Fix issue", nil).Repositories(true, false)
	}, func(stages.TodoStage) {})
	if h.saves != savesBefore+1 {
		t.Fatalf("Restage did not persist VerifiedReportChannelSessions: saves=%d want %d", h.saves, savesBefore+1)
	}
	reloaded := stages.New(h)
	st, read = reloaded.Of(ctx, "a")
	if !read || !st.HasVerifiedReportChannel("box", "s1") {
		t.Fatalf("persisted verified session not restored: read=%v stage=%+v", read, st)
	}
	if st.HasVerifiedReportChannel("box", "s2") {
		t.Fatal("unrelated unmarked session must remain unverified")
	}

	// Flipping the same session to verified=false removes positive verification and records negative evidence.
	reloaded.Restage(ctx, "a", stages.ReportChannel("box", "s1", false), func() stages.KindEvidence {
		return stages.NewKindEvidence("", "Fix issue", nil).Repositories(true, false)
	}, func(stages.TodoStage) {})
	st, _ = reloaded.Of(ctx, "a")
	if st.HasVerifiedReportChannel("box", "s1") || len(st.VerifiedReportChannelSessions) != 0 || len(st.NoReportChannelSessions) != 1 {
		t.Fatalf("verified=false did not clear positive record: %+v", st)
	}

	// Contradictory persisted state stays fail-closed.
	contradictory := stages.TodoStage{
		VerifiedReportChannelSessions: []string{"box/s1"},
		NoReportChannelSessions:       []string{"box/s1"},
	}
	if contradictory.HasVerifiedReportChannel("box", "s1") {
		t.Fatal("contradictory stage must fail closed")
	}
}
