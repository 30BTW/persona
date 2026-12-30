package syncrun

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// timedRun is a run whose reading takes a while. It fails where the test says.
type timedRun struct {
	Reader
	Store
	clk                                     *syncreadtest.Clock
	took                                    time.Duration
	res                                     syncread.Result
	cursorsErr, readErr, commitErr, scanErr error
}

func (r timedRun) Cursors(context.Context) (map[string]string, error) { return nil, r.cursorsErr }

func (r timedRun) Run(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
	r.clk.Advance(r.took)
	return r.res, r.readErr
}

func (r timedRun) Commit(context.Context, map[string]string, []wire.IndexRecord, []Row) error {
	return r.commitErr
}

func (r timedRun) OutboxAfter(context.Context, Kind, int64, int) ([]Row, error) {
	return nil, r.scanErr
}

func (r timedRun) do(t *testing.T, mode string) (Outcome, error) {
	return Do(t.Context(), Env{Reader: r, Store: r, Now: r.clk.Now, Logf: t.Logf,
		Stubs:     func(context.Context, int) ([]LinkStub, error) { return nil, nil },
		Committed: func([]syncread.Message) {},
	}, Job{Binding: syncread.Binding{Mode: mode}, NamesDue: true})
}

// next is st after a run that began now.
func (r timedRun) next(t *testing.T, st State, mode string) State {
	t.Helper()
	out, err := r.do(t, mode)
	if err != nil {
		t.Fatal(err)
	}
	Finish(&st, Account{Key: "primary~a1", Tier: wire.TierFull, Hour: 6}, mode, r.clk.Now(), out)
	return st
}

var (
	readOn = map[string]string{syncread.ChatResourceStem + "oc_a": "1"} // cursors of a run that got on
	broken = &syncread.Error{Kind: syncread.ErrKindTransient, Op: "read", Msg: "503"}
)

func failedChat(kind syncread.ErrorKind) syncread.Result {
	return syncread.Result{Cursors: readOn, Errors: []syncread.ResourceError{{Resource: syncread.ChatResourceStem + "oc_b", Kind: kind}}}
}

// The scheduler looks every five minutes, and a run starts a moment after the look that found it due.
func TestChatRunsStartEveryFifteenMinutes(t *testing.T) {
	for name, res := range map[string]syncread.Result{
		"read everything":           {Cursors: readOn},
		"out of budget, but got on": {Cursors: readOn, Partial: true},
		"one chat failed":           failedChat(syncread.ErrKindTransient),
	} {
		t.Run(name, func(t *testing.T) {
			clk := syncreadtest.NewClock()
			look := clk.Now()
			st := State{LastRunAt: look.Add(-time.Hour), NextIMRunAt: look}
			clk.Advance(300 * time.Millisecond)
			st = timedRun{clk: clk, took: 4 * time.Minute, res: res}.next(t, st, syncread.ModeIM)
			for _, after := range []time.Duration{5 * time.Minute, 10 * time.Minute, 14 * time.Minute} {
				if IMDue(st, look.Add(after)) {
					t.Errorf("due %v after the look that started the last run", after)
				}
			}
			if !IMDue(st, look.Add(15*time.Minute)) {
				t.Errorf("not due 15 minutes after the look that started the last run: next at +%v", st.NextIMRunAt.Sub(look))
			}
		})
	}
}

// A run longer than the interval is followed by one at the next look, never by a time that has passed.
func TestChatRunLongerThanTheIntervalIsDueAgainAtOnce(t *testing.T) {
	for name, partial := range map[string]bool{"read everything": false, "out of budget, but got on": true} {
		t.Run(name, func(t *testing.T) {
			clk := syncreadtest.NewClock()
			st := State{LastRunAt: clk.Now().Add(-time.Hour)}
			st = timedRun{clk: clk, took: 17 * time.Minute, res: syncread.Result{Cursors: readOn, Partial: partial}}.next(t, st, syncread.ModeIM)
			if end := clk.Now(); !st.NextIMRunAt.Equal(end) || !IMDue(st, end) {
				t.Errorf("next chat run %v after the end of the last one, want at once", st.NextIMRunAt.Sub(end))
			}
		})
	}
}

// Whoever does not say when the run began gets the whole wait.
func TestChatRunOfUnknownLengthWaitsFromItsEnd(t *testing.T) {
	var st State
	end := syncreadtest.NewClock().Now()
	Finish(&st, Account{}, syncread.ModeIM, end, Outcome{})
	if wait := st.NextIMRunAt.Sub(end); wait != IMEvery {
		t.Errorf("next chat run %v after the end, want %v", wait, IMEvery)
	}
}

// Every other wait is counted from the end of the run.
func TestWaitsAfterFailuresLimitsAndFullRunsCountFromTheEnd(t *testing.T) {
	const took = 4 * time.Minute
	begin := syncreadtest.NewClock().Now()
	end := begin.Add(took)
	daily := begin.Add(9 * time.Hour) // the next full run, before this one
	slot := NextSlot(end, 6, "primary~a1")
	for name, c := range map[string]struct {
		mode     string
		run      timedRun
		failures int
		chat     time.Duration // from the end of the run to the next chat run
		full     time.Time
	}{
		"chat run that failed":                    {syncread.ModeIM, timedRun{readErr: broken}, 0, failSoon, daily},
		"chat run that failed again and again":    {syncread.ModeIM, timedRun{readErr: broken}, 2, time.Hour, daily},
		"chat run that could not hand over":       {syncread.ModeIM, timedRun{commitErr: broken}, 0, failSoon, daily},
		"rate-limited chat run":                   {syncread.ModeIM, timedRun{res: failedChat(syncread.ErrKindRateLimited)}, 0, PartialNext, daily},
		"chat run without a scope":                {syncread.ModeIM, timedRun{res: failedChat(syncread.ErrKindScope)}, 0, PartialNext, daily},
		"chat run out of budget that got nowhere": {syncread.ModeIM, timedRun{res: syncread.Result{Partial: true}}, 0, PartialNext, daily},
		"full run":                       {syncread.ModeFull, timedRun{res: syncread.Result{Cursors: readOn}}, 0, IMEvery, slot},
		"full run out of budget":         {syncread.ModeFull, timedRun{res: syncread.Result{Cursors: readOn, Partial: true}}, 0, IMEvery, end.Add(PartialNext)},
		"rate-limited full run":          {syncread.ModeFull, timedRun{res: failedChat(syncread.ErrKindRateLimited)}, 0, PartialNext, end.Add(PartialNext)},
		"full run that failed":           {syncread.ModeFull, timedRun{readErr: broken}, 0, failSoon, end.Add(failSoon)},
		"full run that failed too often": {syncread.ModeFull, timedRun{readErr: broken}, 9, 24 * time.Hour, end.Add(24 * time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			c.run.clk, c.run.took = syncreadtest.NewClock(), took
			st := c.run.next(t, State{LastRunAt: begin.Add(-time.Hour), NextRunAt: daily, Failures: c.failures}, c.mode)
			if wait := st.NextIMRunAt.Sub(end); wait != c.chat {
				t.Errorf("next chat run %v after the end, want %v", wait, c.chat)
			}
			if !st.NextRunAt.Equal(c.full) {
				t.Errorf("next full run at %v, want %v", st.NextRunAt, c.full)
			}
		})
	}
}

// Without the start in every outcome, a run that ended that way would be followed too late.
func TestEveryOutcomeSaysWhenTheRunBegan(t *testing.T) {
	noScope := &syncread.Error{Kind: syncread.ErrKindScope, Op: "names", Msg: "contact"}
	for name, c := range map[string]struct {
		run     timedRun
		refused bool
	}{
		"cursors not read":          {run: timedRun{cursorsErr: broken}},
		"reading failed":            {run: timedRun{readErr: broken}},
		"not handed over":           {run: timedRun{commitErr: broken}},
		"hand-over refused":         {run: timedRun{commitErr: ErrRefused}, refused: true},
		"done":                      {},
		"name repair refused":       {run: timedRun{scanErr: ErrRefused}, refused: true},
		"name repair not allowed":   {run: timedRun{scanErr: noScope}},
		"name repair stopped short": {run: timedRun{scanErr: broken}},
	} {
		t.Run(name, func(t *testing.T) {
			c.run.clk, c.run.took = syncreadtest.NewClock(), 4*time.Minute
			begin := c.run.clk.Now()
			out, err := c.run.do(t, syncread.ModeIM)
			if errors.Is(err, ErrRefused) != c.refused || !c.refused && err != nil {
				t.Fatalf("Do: %v", err)
			}
			if !out.Started.Equal(begin) {
				t.Errorf("Started = %v, want %v", out.Started, begin)
			}
		})
	}
}

func upTo(t *rapid.T, most time.Duration, label string) time.Duration {
	return time.Duration(rapid.Int64Range(0, int64(most)).Draw(t, label))
}

// Whatever runs an account has had, a chat run that got on is followed by one IMEvery after it began, or at once if it
// took longer. How long any other run took changes nothing. A chat run may start a minute early, not more.
func TestChatRunScheduleProperty(t *testing.T) {
	type kind struct {
		name  string
		out   Outcome
		gotOn bool
	}
	kinds := []kind{
		{"read everything", Outcome{Result: syncread.Result{Cursors: readOn}}, true},
		{"out of budget, but got on", Outcome{Result: syncread.Result{Cursors: readOn, Partial: true}, Progress: true}, true},
		{"one chat failed", Outcome{Result: failedChat(syncread.ErrKindTransient)}, true},
		{"out of budget, got nowhere", Outcome{Result: syncread.Result{Partial: true}}, false},
		{"rate limited", Outcome{Result: failedChat(syncread.ErrKindRateLimited), Progress: true}, false},
		{"without a scope", Outcome{Result: failedChat(syncread.ErrKindScope), Progress: true}, false},
		{"failed", Outcome{Err: broken}, false},
		{"not handed over", Outcome{CommitErr: broken}, false},
	}
	rapid.Check(t, func(t *rapid.T) {
		now := syncreadtest.Now
		st := State{LastRunAt: now.Add(-time.Hour), NextRunAt: now.Add(9 * time.Hour)}
		for range rapid.IntRange(1, 20).Draw(t, "runs") {
			began := now.Add(upTo(t, time.Hour, "pause"))
			now = began.Add(upTo(t, 2*IMEvery, "length"))
			mode := rapid.SampledFrom([]string{syncread.ModeIM, syncread.ModeFull}).Draw(t, "mode")
			k := rapid.SampledFrom(kinds).Draw(t, "kind")

			want := st
			k.out.Started = now // as if it had taken no time
			Finish(&want, Account{Key: "primary~a1", Tier: wire.TierFull, Hour: 6}, mode, now, k.out)
			if k.gotOn && mode == syncread.ModeIM {
				if want.NextIMRunAt = began.Add(IMEvery); want.NextIMRunAt.Before(now) {
					want.NextIMRunAt = now
				}
			}
			k.out.Started = began
			Finish(&st, Account{Key: "primary~a1", Tier: wire.TierFull, Hour: 6}, mode, now, k.out)
			if !reflect.DeepEqual(st, want) {
				t.Fatalf("after a %q run of %v that was %s:\n%+v\nwant\n%+v", mode, now.Sub(began), k.name, st, want)
			}

			early := upTo(t, 2*time.Minute, "early")
			if due := IMDue(st, st.NextIMRunAt.Add(-early)); due != (early <= time.Minute) {
				t.Fatalf("due %v before the time: %v", early, due)
			}
		}
	})
}

// However long the runs of a day take, up to the interval, and however late in its minute each one begins, chat runs
// begin with every third look of the scheduler.
func TestChatRunsKeepPaceWithTheLooksProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		look := syncreadtest.Now
		st := State{LastRunAt: look.Add(-time.Hour), NextIMRunAt: look}
		for range 24 * time.Hour / IMEvery {
			began := look.Add(upTo(t, time.Minute, "late"))
			length := upTo(t, IMEvery-time.Minute, "length")
			Finish(&st, Account{Tier: wire.TierFull}, syncread.ModeIM, began.Add(length), Outcome{Started: began, Result: syncread.Result{Cursors: readOn}})
			for _, after := range []time.Duration{5 * time.Minute, 10 * time.Minute, 15 * time.Minute} {
				if due := IMDue(st, look.Add(after)); due != (after == IMEvery) {
					t.Fatalf("%v after the last run's look (it began %v later and took %v), due: %v", after, began.Sub(look), length, due)
				}
			}
			look = look.Add(IMEvery)
		}
	})
}
