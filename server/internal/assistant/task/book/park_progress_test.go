package book

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestParkWaitReadingPersistenceAndProgress(t *testing.T) {
	p := Parked{Reason: "Queue still full", Evidence: &ParkEvidence{Kind: "external_event", Target: "queue"}}
	v := &Supervision{DoneWhen: []string{"backfill"}, Criteria: []db.TodoCriterion{{Criterion: "backfill", State: "not_met"}}, Progress: &TaskProgress{Evidence: []string{"https://example.com/build/1"}}}
	first, err := v.NextParkReading(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	v.Reviews = []TaskReview{{Verdict: ReviewParked, Reason: p.Reason, WaitReading: first, At: time.Now()}}
	restarted := SupervisionFromRow(v.Row("task_wait"))
	restarted.State = ReviewRework // an intervening turn is not a reset
	restarted.Progress = nil       // reports are in memory; do not invent progress on restart
	p.Reason += "."
	second, err := restarted.NextParkReading(p, nil, false)
	if err != nil || second.Count != 2 {
		t.Fatalf("restart reset reading: %+v %v", second, err)
	}
	for _, tc := range []struct {
		name   string
		edit   func(*Supervision, *Parked)
		checks []ReviewCheck
	}{
		{"target", func(v *Supervision, p *Parked) {
			p.Evidence = &ParkEvidence{Kind: "external_event", Target: "different queue"}
		}, nil},
		{"kind", func(v *Supervision, p *Parked) { p.Evidence = &ParkEvidence{Kind: "date", Target: "queue"} }, nil},
		{"blocker", func(v *Supervision, p *Parked) { p.Reason = "Dependency failed" }, nil},
		{"criterion", func(v *Supervision, p *Parked) {}, []ReviewCheck{{Criterion: "backfill", Met: true, Evidence: "completed"}}},
		{"new artifact", func(v *Supervision, p *Parked) { v.Progress = &TaskProgress{Detail: "- Artifact: file result.csv"} }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := restarted.Clone()
			park := p
			tc.edit(copy, &park)
			got, err := copy.NextParkReading(park, tc.checks, false)
			if err != nil || got.Count != 1 {
				t.Fatalf("changed reading did not reset: %+v %v", got, err)
			}
		})
	}
	restarted.Progress = &TaskProgress{Text: "Still queued, checked again", Evidence: []string{"https://example.com/build/1", "Still queued; checked again at a later time"}, At: time.Now().Add(time.Hour)}
	got, err := restarted.NextParkReading(p, nil, false)
	if err != nil || got.Count != 2 {
		t.Fatalf("repeated report or clock reset count: %+v %v", got, err)
	}
}

func TestParkWaitReadingSeparatesBlockerFromReviewReason(t *testing.T) {
	v := &Supervision{Progress: &TaskProgress{Detail: "- Waiting: Queue is full\n- Missing: Backfill results"}}
	p := Parked{Reason: "Waiting for a reply", WaitingOn: ParkSomeoneElse}
	first := v.CaptureParkReading(p, nil)
	v.Reviews = []TaskReview{{Verdict: ReviewParked, Reason: p.Reason, WaitReading: first}}
	p.Reason = "The slot is still unavailable; consider another queue"
	second, err := v.NextParkReading(p, nil, false)
	if err != nil || second.Count != 2 {
		t.Fatalf("review wording hid unchanged Agent blocker: %+v %v", second, err)
	}
	v.Reviews = append(v.Reviews, TaskReview{Verdict: ReviewParked, Reason: p.Reason, WaitReading: second})
	v.Progress = nil // a restart cannot replace the recorded blocker with review prose
	p.Reason = "We could keep waiting"
	if _, err := v.NextParkReading(p, nil, false); err == nil || !strings.Contains(err.Error(), "3 consecutive") {
		t.Fatalf("lost report reset blocker: %v", err)
	}
}
