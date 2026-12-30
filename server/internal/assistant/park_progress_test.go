//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParkWaitReadingAcrossTurns(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	args := map[string]any{"verdict": "parked", "waiting_on": "external_event", "until": "3d", "reason": "Queue still full", "evidence": testParkEvidence("external_event", "test queue", "https://example.com/queue/1", "a slot opens")}
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	first := todoNow(s, todo.ID).Supervision.Parking()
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
	r := current.Supervision.Parking()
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
	if r := todoNow(s, todo.ID).Supervision.Parking(); r.WaitReading.Count != 1 {
		t.Fatalf("new product count: %+v", r.WaitReading)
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
	a["waiting_on"], a["reason"], a["until"] = todobook.ParkExternalEvent, "Batch is running", "12h"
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
		r := current.Supervision.Parking()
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
		v.Parking().WatchStopped = true
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, a); err == nil || !strings.Contains(err.Error(), "reason must differ") {
		t.Fatalf("stopped watch kept the renewal exemption: %v", err)
	}
}
