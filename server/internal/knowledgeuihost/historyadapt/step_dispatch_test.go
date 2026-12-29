package historyadapt

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func TestStepSourceZone(t *testing.T) {
	f := newStepFixture(t, "group")
	f.h.zone, _ = time.LoadLocation("Asia/Shanghai")
	f.reopen(t)
	if f.sourceView(t).Zone != "Asia/Shanghai" {
		t.Error("missing user zone")
	}
	for _, loc := range []*time.Location{time.Local, nil, time.FixedZone("invalid", 1)} {
		f.h.zone = loc
		cfg := f.h.config.Sources[0]
		plan, _, _ := f.h.assets.LoadPlan(cfg.Name)
		r := &stepRound{host: f.h, assets: f.h.assets, revision: f.h.assets.HistoryRevision(), chats: map[string]*boundChat{}}
		if err := r.offer(t.Context(), history.ArchiveSource{ID: cfg.Name}, cfg, plan, f.owner, f.bind()); err != nil || len(r.sources) > 0 || f.h.logs == 0 {
			t.Errorf("invalid zone offered %v %v", loc, err)
		}
	}
}

func TestStepForegroundPressure(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.waiting = 1
	req, err := f.r.request(t.Context(), f.now)
	if err != nil || len(req.Sources) != 0 {
		t.Fatal("dispatched during pressure", err)
	}
	f.h.waiting = 0
	if len(f.sourceView(t).Chats) != 1 {
		t.Fatal("lost work")
	}
}

func setStepStatus(t *testing.T, f *stepFixture, c *boundChat, state, fill string) {
	t.Helper()
	st := c.checkpoint().Next
	st.State, st.DeferredFill, st.DeferredReason, st.Deferred = state, fill, "local_gap", 1
	st.Cursor = "older"
	if err := f.h.assets.PutHistoryState(c.id, st); err != nil {
		t.Fatal(err)
	}
}

func TestStepModePerChat(t *testing.T) {
	f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"})
	s := f.c.source
	setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
	setStepStatus(t, f, s.chats[1], history.HistoryDeferred, "ephemeral")
	f.h.fill = "ephemeral"
	f.reopen(t)
	a, b := f.c, f.c.source.chats[1]
	if !a.view.ModeChanged || a.view.State != history.HistoryRunning || b.view.ModeChanged || b.view.State != history.HistoryDeferred {
		t.Fatal("wrong mode release", a.view, b.view)
	}
	if f.send(t.Context(), stepResponse{Op: "read", Chat: b.view.Ref, Before: b.view.Before}) == nil {
		t.Fatal("read deferred chat")
	}
	if err := f.send(t.Context(), f.issue(t)); err != nil || f.c.view.ModeChanged || f.c.previous.DeferredFill != "" {
		t.Fatal("did not consume mode change", err)
	}
}

func (h *pageHost) HistorySettings(context.Context) *history.KBHistory { return h.config }
func (h *pageHost) Wake()                                              {}
func (f *stepFixture) requeue(t *testing.T) {
	f.h.config.Sources[0].Media = history.KBHistoryMediaOff
	tools, _ := New(f.h)
	t.Helper()
	control := &stepReview{}
	_, err := control.review(t.Context(), f.h, tools, "kb_history_resume", json.RawMessage(`{"source":"private-source","requeue_deferred":true}`), func(context.Context, string) (string, func(func() error) error, error) { return f.owner, f.bind(), nil })
	if err != nil {
		t.Fatal(err)
	}
}

func TestStepRequeuePerChat(t *testing.T) {
	f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"}, history.HistoryChat{ID: "healthy", Kind: "dm"})
	setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
	setStepStatus(t, f, f.c.source.chats[1], history.HistoryError, "")
	f.requeue(t)
	f.reopen(t)
	chats := f.c.source.chats
	if !chats[0].view.Requeue || !chats[1].view.Requeue || chats[2].view.Requeue || chats[1].view.State != history.HistoryRunning {
		t.Fatal("wrong requeue scope")
	}
	op := f.issue(t)
	if f.h.raw.Before != "older" {
		t.Fatal("lost cursor")
	}
	f.requeue(t)
	if f.send(t.Context(), op) == nil {
		t.Fatal("consumed newer requeue")
	}
	f.reopen(t)
	if !f.c.view.Requeue {
		t.Fatal("lost newer request")
	}
	if err := f.send(t.Context(), f.issue(t)); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if f.c.view.Requeue || !f.c.source.chats[1].view.Requeue {
		t.Fatal("wrong acknowledgement")
	}
}

// scheduleRetry uses adjacent estimates and three independent budgets.
// The delay itself belongs to the installed program.
func TestStepRetryBudget(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := newStepFixture(t, "dm")
		st := f.c.checkpoint().Next
		st.Stalls = rapid.IntRange(0, 5).Draw(rt, "stalls")
		st.Retries = rapid.IntRange(0, 255).Draw(rt, "retries")
		st.ZeroYieldRetries = rapid.IntRange(0, 7).Draw(rt, "zero")
		st.RetryLast = rapid.Int64Range(0, 15).Draw(rt, "last")
		if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
			rt.Fatal(err)
		}
		f.reopen(t)
		remaining := rapid.Int64Range(0, 16).Draw(rt, "remaining")
		f.h.answer = history.HistoryPage{Retry: true, Deferred: true, Remaining: remaining}
		if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
			rt.Fatal(err)
		}
		stalls := st.Stalls + 1
		if remaining > 0 && remaining < st.RetryLast {
			stalls = 0
		}
		op := stepResponse{Op: "wait", Page: f.r.pending.view.Ref}
		want := history.HistoryDeferred
		if stalls < 6 && st.ZeroYieldRetries < 7 && st.Retries < 255 {
			if f.send(t.Context(), op) == nil {
				rt.Fatal("discarded a retryable page")
			}
			op.UntilWait = f.now.Add(time.Minute)
			want = history.HistoryPaused
		}
		if err := f.send(t.Context(), op); err != nil {
			rt.Fatal(err)
		}
		got := f.c.previous
		if got.State != want || got.Stalls != stalls || got.Retries != st.Retries+1 || got.ZeroYieldRetries != st.ZeroYieldRetries+1 || got.RetryLast != remaining {
			rt.Fatal("retry mismatch", got)
		}
	})
}

func TestStepSearchKeepsRelease(t *testing.T) {
	for _, release := range []string{"mode", "requeue"} {
		t.Run(release, func(t *testing.T) {
			f := newStepFixture(t, "group")
			setStepStatus(t, f, f.c, history.HistoryDeferred, "local")
			if release == "mode" {
				f.h.fill = "ephemeral"
			} else {
				f.requeue(t)
			}
			f.reopen(t)
			f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "8", At: f.now, Mine: true})
			f.reopen(t)
			c := f.c.view
			if c.State != history.HistoryRunning || c.ModeChanged != (release == "mode") || c.Requeue != (release == "requeue") {
				t.Fatal("source search consumed chat release", c)
			}
			f.h.answer = history.HistoryPage{}
			if err := f.send(t.Context(), stepResponse{Op: "read", Chat: c.Ref, Before: c.Before}); err != nil {
				t.Fatal(err)
			}
			if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Finish: true}); err != nil || f.c.view.ModeChanged || f.c.view.Requeue {
				t.Fatal("release persisted after chat result", err)
			}
		})
	}
}

func TestStepErrorScope(t *testing.T) {
	for _, code := range []string{"forbidden", "permission_denied", "no_permission", "not_member", "conversation_not_member", "query", "gone", "not_found", "conversation_not_found"} {
		t.Run(code, func(t *testing.T) {
			f := newStepFixture(t, "dm", history.HistoryChat{ID: "other", Kind: "dm"})
			f.h.readErr = connectorFailure(code, true)
			if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
				t.Fatal(err)
			}
			if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref}); err != nil {
				t.Fatal(err)
			}
			if !f.c.previous.Finished() || f.c.source.view.State == history.HistoryPaused {
				t.Fatal("a chat error stopped the source")
			}
		})
	}
}

func TestStepRetryFirstEstimate(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.answer = history.HistoryPage{Deferred: true, Retry: true, Remaining: 4}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref, UntilWait: f.now.Add(time.Minute)}); err != nil || f.c.previous.Stalls != 1 {
		t.Fatal("treated the first estimate as progress", err)
	}
}

// Issue two distinct approvals with identical public settings. Each
// source owns a different archive, even for the same connector chat ID.
func pairedSources(t *testing.T) *stepFixture {
	t.Helper()
	f := newStepFixture(t, "group")
	f.h.config.Sources[0].RunLast = nil
	cfg := f.h.config.Sources[0]
	cfg.Name = "second-source"
	f.h.config.Sources = append(f.h.config.Sources, cfg)
	plan, _, err := f.h.assets.LoadPlan(cfg.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Regenerate([]history.HistoryChat{{ID: "raw-thread", Kind: "group", Name: "private-name", Estimate: 37}}, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Approve(f.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.h.assets.Handoff(t.Context(), cfg.Name, f.owner, false, plan.ApprovedAt()); err != nil || !ok {
		t.Fatal("handoff", err)
	}
	f.reopen(t)
	archive := history.ArchiveSource{ID: cfg.Name, History: true, HistoryAnchors: true, HistoryLocalAnchors: true, HistoryPageLimit: 10}
	if err := f.r.offer(t.Context(), archive, cfg, plan, f.owner, f.bind()); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *stepFixture) pause(t *testing.T, index int, until time.Time) {
	t.Helper()
	c := f.r.sources[index].chats[0]
	pace := &history.Pace{Stop: until.IsZero()}
	if !pace.Stop {
		pace.RetryAfterMS = until.Sub(f.now).Milliseconds()
	}
	f.h.answer = history.HistoryPage{Pace: pace}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref, UntilWait: until}); err != nil {
		t.Fatal(err)
	}
}

func TestStepPausedSourceOrder(t *testing.T) {
	f := pairedSources(t)
	until := f.now.Add(time.Minute)
	f.pause(t, 0, until)
	req, err := f.r.request(t.Context(), f.now)
	if err != nil || len(req.Sources) != 2 {
		t.Fatalf("want both sources in place, got %d, err=%v", len(req.Sources), err)
	}
	a, b := req.Sources[0], req.Sources[1]
	if !reflect.DeepEqual(a.Settings, b.Settings) || a.State != history.HistoryPaused || b.State == history.HistoryPaused {
		t.Fatal("the pause must affect only the first of two identical sources")
	}
	for i, s := range req.Sources {
		original := f.r.sources[i]
		if s.Ref != original.view.Ref || len(s.Chats) != 1 || !reflect.DeepEqual(s.Chats[0], original.chats[0].view) {
			t.Fatal("source moved or lost its chat", i)
		}
	}
	f.h.answer = history.HistoryPage{}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: b.Chats[0].Ref}); err != nil {
		t.Fatal("active source blocked", err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Finish: true}); err != nil {
		t.Fatal(err)
	}
	req, err = f.r.request(t.Context(), until)
	if err != nil || len(req.Sources) != 2 || req.Sources[0].State == history.HistoryPaused || req.Sources[0].Ref != a.Ref {
		t.Fatal("expired pause still active or source moved", err)
	}
}

func TestStepDoneSourceWake(t *testing.T) {
	f := pairedSources(t)
	until := f.now.Add(3 * time.Minute)
	f.pause(t, 0, until)
	f.h.answer = history.HistoryPage{}
	c := f.r.sources[1].chats[0]
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Finish: true}); err != nil || c.previous.State != history.HistoryDone {
		t.Fatal("other source did not finish", err)
	}
	wake, err := f.r.accept(t.Context(), json.RawMessage(`{"version":1,"round":"new-round","op":"done"}`), f.now)
	if err != nil || !f.r.closed || !wake.Equal(until) {
		t.Fatalf("done returned %v, want %v, err=%v", wake, until, err)
	}
}

func TestStepAllSourcesPaused(t *testing.T) {
	for _, tc := range []struct {
		name                string
		first, second, want time.Duration
	}{
		{"earliest last", 5 * time.Minute, time.Minute, time.Minute},
		{"earliest first", time.Minute, 5 * time.Minute, time.Minute},
		{"manual and timed", 0, time.Minute, time.Minute},
		{"manual only", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := pairedSources(t)
			deadline := func(d time.Duration) time.Time {
				if d == 0 {
					return time.Time{}
				}
				return f.now.Add(d)
			}
			f.pause(t, 0, deadline(tc.first))
			f.pause(t, 1, deadline(tc.second))
			// This round has no installed program. Any CallJSON would fail.
			wake, err := f.r.exchange(t.Context(), f.now)
			if err != nil || !f.r.closed || !wake.Equal(deadline(tc.want)) {
				t.Fatalf("all paused returned %v, want %v, err=%v", wake, deadline(tc.want), err)
			}
		})
	}
}

func TestStepPausedSourceOperations(t *testing.T) {
	f := pairedSources(t)
	f.searchPage(t, f.anchors())
	until := f.now.Add(time.Minute)
	f.pause(t, 0, until)
	next := f.anchors()
	next.Since = next.Since.Add(time.Hour)
	f.h.beforeReturn = func() { t.Fatal("paused source was read") }
	for _, op := range []stepResponse{next, {Op: "read", Chat: f.c.view.Ref}, {Op: "finish", Chat: f.c.view.Ref}} {
		if err := f.send(t.Context(), op); err != errStep || f.r.pending != nil {
			t.Fatalf("paused %s returned %v", op.Op, err)
		}
	}
	f.now = until
	if err := f.finish(t); err != nil {
		t.Fatal("complete chat still blocked at deadline", err)
	}
}

// Both done and a wait without a page must honor the earliest deadline.
// No real timer or installed process is involved.
func TestStepSourceWakeTimes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1000, 0).UTC()
		var sources []*boundSource
		var future []int
		for _, n := range rapid.SliceOfN(rapid.IntRange(-3, 10), 0, 12).Draw(rt, "deadlines") {
			s := &boundSource{view: stepSource{State: history.HistoryPaused}}
			if n != 0 {
				s.until = now.Add(time.Duration(n) * time.Minute)
			}
			if n > 0 {
				future = append(future, n)
			}
			sources = append(sources, s)
		}
		for _, op := range []string{"done", "wait"} {
			r := stepRound{id: "r", sources: sources}
			reply := stepResponse{Version: stepVersion, Round: r.id, Op: op}
			deadlines := future
			if op == "wait" {
				n := rapid.IntRange(1, 60).Draw(rt, "wait")
				reply.UntilWait = now.Add(time.Duration(n) * time.Minute)
				deadlines = append(deadlines, n)
			}
			var want time.Time
			if len(deadlines) > 0 {
				want = now.Add(time.Duration(slices.Min(deadlines)) * time.Minute)
			}
			raw, err := json.Marshal(reply)
			if err != nil {
				rt.Fatal(err)
			}
			wake, err := r.accept(t.Context(), raw, now)
			if err != nil || !r.closed || !wake.Equal(want) {
				rt.Fatal(op, "incorrect wake", wake, want, err)
			}
		}
	})
}
