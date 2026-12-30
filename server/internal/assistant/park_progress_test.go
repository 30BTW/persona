//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParkWaitReadingAcrossTurns(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	args := map[string]any{"verdict": "parked", "waiting_on": "external_event", "until": "3d", "reason": "Queue still full", "evidence": testParkEvidence("external_event", "test queue", "https://example.com/queue/1", "a slot opens")}
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	first := todoNow(s, todo.ID).Supervision.parking()
	if entry := s.parkedEntry(t.Context(), first); entry.Left != 1 || !entry.Fingerprinted || entry.ReminderOnly {
		t.Fatalf("first unchanged queue reading must allow one further identical reading: %+v", entry)
	}
	agentTurn(s, f, proto.StatusIdle, "", 0)
	before := todoNow(s, todo.ID).Supervision
	if _, err := reviewErr(s, todo.ID, args); err == nil || !strings.Contains(err.Error(), "reason must differ") {
		t.Fatalf("identical reason after Agent turn: %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision; len(got.Reviews) != len(before.Reviews) {
		t.Fatal("refusal wrote a review")
	}
	args["reason"] = "Queue still full."
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	current := todoNow(s, todo.ID)
	r := current.Supervision.parking()
	if r.WaitReading == nil || r.WaitReading.Count != 2 {
		t.Fatalf("turn reset the reading: %+v", r)
	}
	if entry := s.parkedEntry(t.Context(), r); entry.ReminderOnly || entry.Left != 0 || !strings.Contains(entry.Reason, "No progress: 2") {
		t.Fatalf("final supervision entry dropped warning: %+v", entry)
	}
	agentTurn(s, f, proto.StatusIdle, "", 0)
	args["reason"] = "QUEUE STILL FULL!"
	if _, err := reviewErr(s, todo.ID, args); err == nil || !strings.Contains(err.Error(), "needs_user") || !strings.Contains(err.Error(), "Readings:") || !strings.Contains(err.Error(), "proposed:") {
		t.Fatalf("third identical reading: %v", err)
	}
	current = todoNow(s, todo.ID)
	agent := current.Agents[0]
	if _, err := s.reportNow(t.Context(), current, agent.MachineID, agent.SessionID, upReportProgress, "Produced a new result", []string{"https://example.com/output/1"}, 0, 0, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatalf("new report artifact did not reset the wait: %v", err)
	}
	if r := todoNow(s, todo.ID).Supervision.parking(); r.WaitReading.Count != 1 {
		t.Fatalf("new product count: %+v", r.WaitReading)
	}

}

func TestParkWaitReadingPersistenceAndProgress(t *testing.T) {
	p := Parked{Reason: "Queue still full", Evidence: &ParkEvidence{Kind: "external_event", Target: "queue"}}
	v := &Supervision{DoneWhen: []string{"backfill"}, Criteria: []db.TodoCriterion{{Criterion: "backfill", State: "not_met"}}, Progress: &TaskProgress{Evidence: []string{"https://example.com/build/1"}}}
	first, err := v.nextParkReading(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	v.Reviews = []TaskReview{{Verdict: reviewParked, Reason: p.Reason, WaitReading: first, At: time.Now()}}
	restarted := supervisionFromRow(v.row("task_wait"))
	restarted.State = reviewRework // an intervening turn is not a reset
	restarted.Progress = nil       // reports are in memory; do not invent progress on restart
	p.Reason += "."
	second, err := restarted.nextParkReading(p, nil, false)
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
			copy := restarted.clone()
			park := p
			tc.edit(copy, &park)
			got, err := copy.nextParkReading(park, tc.checks, false)
			if err != nil || got.Count != 1 {
				t.Fatalf("changed reading did not reset: %+v %v", got, err)
			}
		})
	}
	restarted.Progress = &TaskProgress{Text: "Still queued, checked again", Evidence: []string{"https://example.com/build/1", "Still queued; checked again at a later time"}, At: time.Now().Add(time.Hour)}
	got, err := restarted.nextParkReading(p, nil, false)
	if err != nil || got.Count != 2 {
		t.Fatalf("repeated report or clock reset count: %+v %v", got, err)
	}
}

func TestParkWatchHealthyRenewal(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
	f.answerNode(proto.MethodWatchCheck, func(string, json.RawMessage) (any, error) {
		return proto.RoutineCheckResult{Summary: "running", OutputHash: strings.Repeat("a", 64)}, nil
	})
	a := parkEvidenceArgs("watch")
	a["waiting_on"], a["reason"], a["until"] = parkExternalEvent, "Batch is running", "12h"
	e := a["evidence"].(map[string]any)
	e["target"], e["wake"] = "Batch job", "The batch completes"
	e["watch"] = map[string]any{"machine": "box", "command": "gh run list", "trigger": "match", "match": "completed"}
	for n := range 5 {
		if _, err := reviewErr(s, todo.ID, a); err != nil {
			t.Fatalf("park %d: %v", n+1, err)
		}
		s.parkWatchSweep.Wait()
		row := st.row
		row.Observation = json.RawMessage(`{}`) // The durable store defaults the first observation to an empty object.
		s.checkParkWatch(t.Context(), st, row, time.Now())
		current := todoNow(s, todo.ID)
		r := current.Supervision.parking()
		if r == nil || r.WatchObservation == nil || r.WatchObservation.Failure != nil || r.WaitReading == nil || r.WaitReading.Count != 1 {
			t.Fatalf("park %d did not record a healthy wait: %+v", n+1, r)
		}
		due, ok := parkedDueSignal(current, r.Until)
		entry := s.parkedEntry(t.Context(), r)
		out := prompts.RenderWorkerSupervise([]prompts.SuperviseEntry{{Kind: due.Kind, Title: current.Title, Parked: entry}})
		if !ok || !entry.ReminderOnly || entry.Left != 1 || !strings.Contains(out, "reminder only, no hard re-park limit") ||
			strings.Contains(out, "remaining identical readings") || strings.Contains(out, "No progress") {
			t.Fatalf("healthy watch got a capped reminder: %s", out)
		}
	}
	if _, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
		v.parking().WatchStopped = true
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, a); err == nil || !strings.Contains(err.Error(), "reason must differ") {
		t.Fatalf("stopped watch kept the renewal exemption: %v", err)
	}
}

func TestParkWaitReadingSeparatesBlockerFromReviewReason(t *testing.T) {
	v := &Supervision{Progress: &TaskProgress{Detail: "- Waiting: Queue is full\n- Missing: Backfill results"}}
	p := Parked{Reason: "Waiting for a reply", WaitingOn: parkSomeoneElse}
	first := v.captureParkReading(p, nil)
	v.Reviews = []TaskReview{{Verdict: reviewParked, Reason: p.Reason, WaitReading: first}}
	p.Reason = "The slot is still unavailable; consider another queue"
	second, err := v.nextParkReading(p, nil, false)
	if err != nil || second.Count != 2 {
		t.Fatalf("review wording hid unchanged Agent blocker: %+v %v", second, err)
	}
	v.Reviews = append(v.Reviews, TaskReview{Verdict: reviewParked, Reason: p.Reason, WaitReading: second})
	v.Progress = nil // a restart cannot replace the recorded blocker with review prose
	p.Reason = "We could keep waiting"
	if _, err := v.nextParkReading(p, nil, false); err == nil || !strings.Contains(err.Error(), "3 consecutive") {
		t.Fatalf("lost report reset blocker: %v", err)
	}
}
