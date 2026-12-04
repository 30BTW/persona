//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCriterionArtifactsCaptureHeadAndRejectForgedFacts(t *testing.T) {
	task := Todo{PRStatus: &TodoPRStatus{URL: "https://github.com/example/demo/pull/12", HeadOID: "observed-head"}}
	input := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: task.PRStatus.URL, Stale: true, CurrentBuild: "forged"}}
	got, err := cleanCriterionArtifacts(task, input)
	if err != nil || got[0].HeadOid != "observed-head" || got[0].Stale || got[0].CurrentBuild != "" {
		t.Fatalf("registered: %+v, %v", got, err)
	}
	if input[0].HeadOid != "" || !input[0].Stale {
		t.Fatal("mutated caller evidence")
	}
	input[0].HeadOid = "checked-head"
	got, err = cleanCriterionArtifacts(task, input)
	if err != nil || got[0].HeadOid != "checked-head" {
		t.Fatalf("overwrote checked head: %+v, %v", got, err)
	}
	for _, bad := range []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "javascript:alert(1)"},
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "https://user:secret@example.com"},
		{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "unrelated", Path: "/tmp/export.html"},
		{Kind: assistantwire.CriterionArtifactKindDeploy},
		{Kind: assistantwire.CriterionArtifactKind("future")},
	} {
		if _, err := cleanCriterionArtifacts(task, []assistantwire.CriterionArtifact{bad}); err == nil {
			t.Fatalf("accepted unsafe evidence: %+v", bad)
		}
	}
}

func TestCriterionArtifactsAgentReviewAndClone(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	ctx := context.Background()
	at := time.Now().UTC()
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-1"}
	reports, err := cleanCriterionReports([]criterionReport{{Number: 1, State: "met", Artifacts: []assistantwire.CriterionArtifact{artifact}}}, task.Supervision.DoneWhen)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.recordCriterionReports(ctx, task, "box", "s1", reports, at); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID).Supervision
	if len(got.Criteria[0].Artifacts) != 1 || got.Criteria[0].Artifacts[0].Build != "build-1" || got.Criteria[0].By != "agent:box/s1" {
		t.Fatalf("agent evidence lost: %+v", got.Criteria)
	}
	got.Criteria[0].Artifacts[0].Build = "mutated clone"
	if todoNow(s, task.ID).Supervision.Criteria[0].Artifacts[0].Build != "build-1" {
		t.Fatal("artifact aliases live ledger")
	}
	got.applyChecks([]ReviewCheck{{Criterion: task.Supervision.DoneWhen[0], Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}, at, "supervisor:conv1")
	if got.Criteria[0].Artifacts[0].Build != "build-1" || got.Criteria[0].By != "supervisor:conv1" {
		t.Fatal("review evidence lost")
	}
	if err := completeReviewCriteriaError([]string{"Preview"}, []ReviewCheck{{Criterion: "Preview", Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}); err != nil {
		t.Fatal(err)
	}
}

func TestCriterionArtifactsPersistAcrossRestart(t *testing.T) {
	database := todoTestDB(t)
	s, f, task := newSupervisedServiceOn(t, database)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-persisted"}
	if err := s.recordCriterionReports(context.Background(), task, "box", "s1", []criterionReport{{Number: 1, State: "met", Artifacts: []assistantwire.CriterionArtifact{artifact}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	restarted := newServiceOn(t, f, database)
	if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(restarted, task.ID).Supervision.Criteria[0]
	if len(got.Artifacts) != 1 || got.Artifacts[0].Build != "build-persisted" || got.By != "agent:box/s1" {
		t.Fatalf("restart lost evidence: %+v", got)
	}
}

func TestCriterionArtifactsThroughReportingTools(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	raw, err := json.Marshal(map[string]any{"kind": "progress", "text": "Preview checked", "criteria": []map[string]any{{"number": 1, "state": "met", "artifacts": []map[string]any{{"kind": "deploy", "build": "build-tool"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.reportToSupervisor(context.Background(), "box", "s1", raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID).Supervision.Criteria[0]
	if len(got.Artifacts) != 1 || got.Artifacts[0].Build != "build-tool" {
		t.Fatalf("report tool lost artifacts: %+v", got)
	}
	waitsForReview(t, s, f, task.ID, "Preview is ready")
	args := rolloutDecision()
	args["checks"] = []ReviewCheck{{Criterion: task.Supervision.DoneWhen[0], Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-reviewed"}}}}
	if _, err = reviewErr(s, task.ID, args); err != nil {
		t.Fatal(err)
	}
	sup := todoNow(s, task.ID).Supervision
	if sup.Criteria[0].Artifacts[0].Build != "build-reviewed" || sup.Reviews[len(sup.Reviews)-1].Checks[0].Artifacts[0].Build != "build-reviewed" {
		t.Fatal("review tool lost artifacts")
	}
}

func TestCriterionArtifactsNodePaths(t *testing.T) {
	task := Todo{Agents: []TodoAgent{{MachineID: "node"}}}
	for _, kind := range []assistantwire.CriterionArtifactKind{assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage} {
		for _, path := range []string{`C:\reports\result.html`, `d:/reports/result.png`, `\\server\share\result.png`, `/tmp/result.html`} {
			a := assistantwire.CriterionArtifact{Kind: kind, MachineID: "node", Path: path}
			got, err := cleanCriterionArtifacts(task, []assistantwire.CriterionArtifact{a})
			if err != nil || len(got) != 1 || got[0].Path != path {
				t.Errorf("%s %q: %+v %v", kind, path, got, err)
			}
			a.MachineID = "unrelated"
			if _, err := cleanCriterionArtifacts(task, []assistantwire.CriterionArtifact{a}); err == nil {
				t.Errorf("accepted unrelated computer: %q", path)
			}
		}
		for _, path := range []string{`C:result.html`, `reports/result.png`, `\\server`, ""} {
			if _, err := cleanCriterionArtifacts(task, []assistantwire.CriterionArtifact{{Kind: kind, MachineID: "node", Path: path}}); err == nil {
				t.Errorf("accepted relative/incomplete path %q", path)
			}
		}
	}
}
