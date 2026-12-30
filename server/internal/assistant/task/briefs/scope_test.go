package briefs

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
)

// fakeHost is a minimal Host; the tests that need no database leave the store nil.
type fakeHost struct {
	changed int
	logs    []string
	store   records.BriefStore
}

func (h *fakeHost) BriefStore() records.BriefStore { return h.store }
func (h *fakeHost) BriefLogf(format string, args ...any) {
	h.logs = append(h.logs, format)
}
func (h *fakeHost) BriefChanged() { h.changed++ }

// appendScope commits ev as a scope change with nothing to do after the commit.
func appendScope(ctx context.Context, b *Book, h Host, id string, ev BriefEvent) (TaskBrief, bool, error) {
	return b.RunScope(ctx, h,
		func() (TaskBrief, error) { v, _, _ := b.Snapshot(h, id); return v, nil },
		func(TaskBrief) (BriefEvent, bool, error) { return ev, true, nil },
		func(TaskBrief, []string) ScopeStepResult { return ScopeStepResult{} })
}

func TestRunScopeHoldsTransitionAcrossStepWithoutReentry(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{}
	b := New()
	created, err := b.Create(ctx, h, BriefRecord{ID: "brief_scope", Goal: "g"}, "todo1")
	if err != nil {
		t.Fatal(err)
	}

	stepRan := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_, _, _ = b.RunScope(ctx, h,
			func() (TaskBrief, error) { return created, nil },
			func(current TaskBrief) (BriefEvent, bool, error) {
				return BriefEvent{Kind: EventScope, Todo: "todo1", Change: "c", DoneWhen: []string{"x"}}, true, nil
			},
			func(v TaskBrief, ids []string) ScopeStepResult {
				close(stepRan)
				<-release // hold the transition lock while the step runs
				return ScopeStepResult{}
			})
		close(done)
	}()
	<-stepRan

	// A concurrent writer must wait for the ordered section, not deadlock with it.
	writerDone := make(chan struct{})
	go func() {
		_, _, _ = appendScope(ctx, b, h, created.ID, BriefEvent{Kind: EventScope, Todo: "todo1", Change: "w"})
		close(writerDone)
	}()
	select {
	case <-writerDone:
		t.Fatal("concurrent scope writer finished while the post-commit step still held the section")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunScope did not return after the step released")
	}
	select {
	case <-writerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent writer did not finish after the section released")
	}
	if _, _, ok := b.Snapshot(h, created.ID); !ok {
		t.Fatal("brief missing")
	}
}

func TestRunScopeSkipKeepsCurrentView(t *testing.T) {
	ctx := context.Background()
	h := &fakeHost{}
	b := New()
	created, _ := b.Create(ctx, h, BriefRecord{ID: "brief_skip"}, "todo1")
	v, changed, err := b.RunScope(ctx, h,
		func() (TaskBrief, error) { return created, nil },
		func(current TaskBrief) (BriefEvent, bool, error) { return BriefEvent{}, false, nil },
		func(TaskBrief, []string) ScopeStepResult {
			t.Fatal("step must not run when skipped")
			return ScopeStepResult{}
		})
	if err != nil || changed {
		t.Fatalf("skip: changed=%v err=%v", changed, err)
	}
	if v.ID != created.ID {
		t.Fatalf("skip view id = %q", v.ID)
	}
}

func TestEstimateCheckpointAt(t *testing.T) {
	base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		minutes int
		source  string
		want    time.Time
	}{
		{name: "override wakes at 1x", minutes: 30, source: EstimateOverride, want: base.Add(30 * time.Minute)},
		{name: "short learned estimate clamps to 2h floor", minutes: 5, source: EstimateLearned, want: base.Add(AutomaticOverrunMin)},
		{name: "learned 40m hits 2h floor", minutes: 40, source: EstimateLearned, want: base.Add(2 * time.Hour)},
		{name: "learned 46m wakes at 3x", minutes: 46, source: EstimateLearned, want: base.Add(138 * time.Minute)},
		{name: "system_default 60m wakes at 3x", minutes: DefaultEstimateMinutes, source: EstimateSystemDefault, want: base.Add(3 * time.Hour)},
		{name: "large learned estimate caps at 24h ClockMin", minutes: 600, source: EstimateLearned, want: base.Add(ClockMin)},
		{name: "480m learned estimate hits exact 24h ClockMin", minutes: 480, source: EstimateLearned, want: base.Add(ClockMin)},
		{name: "huge learned estimate caps without overflow", minutes: 1 << 30, source: EstimateLearned, want: base.Add(ClockMin)},
		{name: "manual brief without source has no checkpoint", minutes: 30, source: "", want: time.Time{}},
		{name: "unknown source has no checkpoint", minutes: 30, source: "unknown", want: time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := ViewRecord(BriefRecord{
				ID:             "brief_chk",
				CreatedAt:      base,
				ExpectMinutes:  tc.minutes,
				EstimateSource: tc.source,
			})
			if got := view.EstimateCheckpointAt(); !got.Equal(tc.want) {
				t.Fatalf("EstimateCheckpointAt() = %v, want %v", got, tc.want)
			}
			// Passive EstimateDueAt stays at 1x whenever a source is present.
			if tc.source != "" && !view.EstimateDueAt.Equal(base.Add(time.Duration(tc.minutes)*time.Minute)) {
				t.Fatalf("EstimateDueAt = %v, want 1x %v", view.EstimateDueAt, base.Add(time.Duration(tc.minutes)*time.Minute))
			}
		})
	}
}

func TestEstimateDueAtNowAndEligibility(t *testing.T) {
	base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	view := ViewRecord(BriefRecord{
		ID:             "brief_elig",
		CreatedAt:      base,
		ExpectMinutes:  46,
		EstimateSource: EstimateLearned,
	})
	wantKey := "brief_elig@" + base.Format(time.RFC3339Nano)
	if got := view.EstimateDueKey(); got != wantKey {
		t.Fatalf("EstimateDueKey() = %q, want %q", got, wantKey)
	}
	if _, _, due := view.EstimateDueAtNow(base.Add(137*time.Minute + 59*time.Second)); due {
		t.Fatal("46m learned task reported due before 3x (138m)")
	}
	key, elapsed, due := view.EstimateDueAtNow(base.Add(138 * time.Minute))
	if !due || key != wantKey || elapsed != 138 {
		t.Fatalf("EstimateDueAtNow(138m) = (%q, %d, %v), want (%q, 138, true)", key, elapsed, due, wantKey)
	}
	if !view.EstimateCheckpointEligible(wantKey, false) {
		t.Fatal("expected unanswered checkpoint to be eligible")
	}
	if view.EstimateCheckpointEligible("brief_elig@other", false) {
		t.Fatal("mismatched key must not be eligible")
	}
	toldAt := base.Add(138 * time.Minute)
	view.EstimateDueToldAt = &toldAt
	if view.EstimateCheckpointEligible(wantKey, false) {
		t.Fatal("told checkpoint must not be eligible when queuedCopy=false")
	}
	if !view.EstimateCheckpointEligible(wantKey, true) {
		t.Fatal("queued copy of told checkpoint must remain eligible until delivered")
	}
	manual := ViewRecord(BriefRecord{ID: "brief_manual", CreatedAt: base, ExpectMinutes: 30})
	if manual.EstimateDueKey() != "" || manual.EstimateCheckpointEligible(wantKey, true) {
		t.Fatal("manual brief without estimate source must never be eligible")
	}
}
