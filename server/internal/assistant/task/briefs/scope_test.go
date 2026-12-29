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
