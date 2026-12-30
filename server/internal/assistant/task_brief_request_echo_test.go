//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestRequestEchoIsNotAnExtraAcceptanceCriterion(t *testing.T) {
	request := "Use the research agent; wait for my approval before closing."
	original := Todo{Supervision: &Supervision{DoneWhen: []string{"Report opens", request}, Reviews: []TaskReview{{Checks: []ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}}}
	original.Supervision.Criteria = db.AlignTodoCriteria(original.Supervision.DoneWhen, nil)
	before, _ := json.Marshal(original)
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Request: &briefs.BriefRequest{Text: request}}, Criteria: []string{"Report opens"}}
	view := formatOwnedTodo(copyTodoLocked(&original))
	view.Supervision.State = todobook.ReviewPending
	view.Supervision.Criteria[0].State = "met"
	view.Supervision.Reviews[0].Checks[0].Met = true // a read owns its copy of the review history
	got := withoutRequestEcho(original, brief)
	if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 {
		t.Fatalf("request rendered as criterion: %+v", got.Supervision)
	}
	after, _ := json.Marshal(original)
	if string(after) != string(before) || brief.Request.Text != request {
		t.Fatal("mutated original request or stored review")
	}
	brief.Criteria = append(brief.Criteria, request)
	if got := withoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("hid an explicit formal criterion")
	}
	brief.Criteria = nil
	brief.Request.Truncated = true
	if got := withoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("guessed a truncated source")
	}
}

func TestRequestEchoDoesNotMatchOnlyAPrefix(t *testing.T) {
	prefix := strings.Repeat("a", 210)
	task := Todo{Supervision: &Supervision{DoneWhen: []string{prefix + "actual criterion"}}}
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Request: &briefs.BriefRequest{Text: prefix + "different original request"}}, Criteria: []string{"Report opens"}}
	if got := withoutRequestEcho(task, brief); !reflect.DeepEqual(got.Supervision, task.Supervision) {
		t.Fatal("matched only a 200-byte prefix")
	}
}

func TestRequestEchoIsFilteredOnBriefReads(t *testing.T) {
	s, _ := newQuietService(t)
	task, err := s.createTaskTodo(t.Context(), "Read report", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision = &Supervision{}
	request := "Use the research agent and wait for approval."
	_, err = s.tbriefs.Create(t.Context(), s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Goal: "Report", Request: &briefs.BriefRequest{Text: request}, DoneWhen: []string{"Report opens"}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision.DoneWhen = []string{"Report opens", request}
	task.Supervision.Criteria = nil
	task.Supervision.Reviews = []TaskReview{{Checks: []ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}
	for name, read := range map[string]func(Todo) Todo{"detail": s.withBrief, "list": func(v Todo) Todo { return s.withBriefFrom(v, s.briefLinksWith(nil)) }} {
		got := read(task)
		if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 || got.Brief.Request.Text != request {
			t.Fatalf("%s: done_when=%v checks=%v request=%+v", name, got.Supervision.DoneWhen, got.Supervision.Reviews[0].Checks, got.Brief.Request)
		}
	}
}

func TestZeroCriteriaGoalCheckIsProjectedWithoutChangingScope(t *testing.T) {
	goal := "Research the capability levels and wait for my approval."
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/report.html"}
	task := Todo{Supervision: &Supervision{State: todobook.ReviewUserCheck, DoneWhen: []string{}, Reviews: []TaskReview{{Verdict: todobook.ReviewAccepted, Checks: []ReviewCheck{{Criterion: goal, Met: true, Evidence: "Report ready", Artifacts: []assistantwire.CriterionArtifact{artifact}}}}}}}
	before, _ := json.Marshal(task)
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal, Request: &briefs.BriefRequest{Text: goal}}, Criteria: []string{}}
	got := withoutRequestEcho(task, brief)
	if got.GoalReview == nil || got.GoalReview.Text != goal || !got.GoalReview.Checked || !got.GoalReview.Met || len(got.GoalReview.Artifacts) != 1 || len(got.Supervision.Reviews[0].Checks) != 0 || len(got.Supervision.DoneWhen) != 0 {
		t.Fatalf("goal counted or products lost: %+v", got)
	}
	again := withoutRequestEcho(got, brief)
	if !reflect.DeepEqual(again, got) {
		t.Fatal("goal projection was not idempotent")
	}
	got.GoalReview.Artifacts[0].Label = "projection only"
	after, _ := json.Marshal(task)
	if string(before) != string(after) {
		t.Fatal("projection changed persisted input")
	}
	brief.Criteria = []string{goal}
	task.Supervision.DoneWhen = []string{goal}
	formal := withoutRequestEcho(task, brief)
	if formal.GoalReview != nil || len(formal.Supervision.DoneWhen) != 1 || len(formal.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("formal criterion was reclassified")
	}
}

func TestZeroCriteriaResearchGoalOnListAndDetailReads(t *testing.T) {
	s, _ := newQuietService(t)
	task, err := s.createTaskTodo(t.Context(), "Research report", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	goal := "Research the levels and get my approval before closing."
	_, err = s.tbriefs.Create(t.Context(), s, briefs.BriefRecord{TaskContract: briefs.TaskContract{WorkMode: assistantwire.WorkModeResearch}, StartedBy: briefs.ByOwner, Goal: goal, Request: &briefs.BriefRequest{Text: goal}, DoneWhen: []string{}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision = &Supervision{State: todobook.ReviewUserCheck, DoneWhen: []string{}, Reviews: []TaskReview{{Verdict: todobook.ReviewAccepted, Checks: []ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/report.html"}}}}}}}
	for name, read := range map[string]func(Todo) Todo{"detail": s.withBrief, "list": func(v Todo) Todo { return s.withBriefFrom(v, s.briefLinksWith(nil)) }} {
		got := read(task)
		if got.GoalReview == nil || got.GoalReview.Text != goal || len(got.Supervision.Reviews[0].Checks) != 0 || len(got.Brief.Criteria) != 0 || got.Brief.WorkModeNow != assistantwire.WorkModeResearch || len(got.GoalReview.Artifacts) != 1 {
			t.Fatalf("%s misclassified zero-criteria research goal: %+v", name, got)
		}
	}
	if len(task.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("read projection changed stored check")
	}
}

func TestZeroCriteriaGoalKeepsObservedReferenceProducts(t *testing.T) {
	const goal = "Read the reference report"
	const reference = "https://github.com/example/demo/pull/99"
	at := time.Now().UTC()
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: reference, HeadOid: "checked"}
	task := Todo{PRURL: "https://github.com/example/demo/pull/12", OtherPRs: []stages.TodoPRStatus{{URL: reference, State: "merged", HeadOID: "current", CheckedAt: at}}, Supervision: &Supervision{Reviews: []TaskReview{{At: at, Checks: []ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}}}}}
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal}, Criteria: []string{}}
	got := withoutRequestEcho(task, brief)
	if got.GoalReview == nil || got.GoalReview.Artifacts[0].ObservedState != "merged" || got.GoalReview.Artifacts[0].HeadOid != "checked" {
		t.Fatalf("lost goal product observation or proof: %+v", got.GoalReview)
	}
	if !slices.Equal(todobook.ObservedPRsExcept(task, nil, 1), todobook.PolledPRs(task)) || slices.Contains(todobook.PolledPRs(task), reference) {
		t.Fatal("goal reference acquired a delivery role or scheduled poll")
	}
	if task.Supervision.Reviews[0].Checks[0].Artifacts[0].ObservedState != "" {
		t.Fatal("projected observation rewrote stored check")
	}
}

func TestZeroCriteriaGoalDoesNotPromoteOlderReviewProducts(t *testing.T) {
	goal := "Review the report"
	task := Todo{Supervision: &Supervision{Reviews: []TaskReview{{Checks: []ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/old-report.html"}}}}}, {Checks: []ReviewCheck{}}}}}
	got := withoutRequestEcho(task, briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal}, Criteria: []string{}})
	if got.GoalReview == nil || got.GoalReview.Checked || len(got.GoalReview.Artifacts) != 0 {
		t.Fatal("historical goal products displaced current-report fallback")
	}
	if len(task.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("historical goal check was changed in storage")
	}
}
