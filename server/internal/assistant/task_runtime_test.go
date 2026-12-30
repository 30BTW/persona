//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const runtimeReportWait = `{"kind":"progress","text":"Deployment was verified. Waiting on CI is unrelated.","wait_state":{"waiting_on":"dependency","wait_target":{"kind":"todo","ref":"todo_translation","summary":"Translated copy"},"reason":"The translation is still in progress","until":"2027-02-08T12:00:00+02:00"}}`

func TestReportTaskRuntimeContract(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	a := todo.Agents[0]
	for _, bad := range []string{
		`{"kind":"progress","text":"Invalid phase","phase":"deploy"}`,
		`{"kind":"blocked","text":"Invalid wait kind","wait_state":{"waiting_on":"ci","wait_target":{"ref":"Checks"},"reason":"Checks are running"}}`,
		`{"kind":"progress","text":"Conflicting phase","phase":"working","wait_state":{"waiting_on":"external","wait_target":{"ref":"Publisher"},"reason":"The publisher is processing it"}}`,
		`{"kind":"blocked","text":"Missing target","wait_state":{"waiting_on":"user","wait_target":{"ref":" "},"reason":"Waiting for permission"}}`,
		`{"kind":"blocked","text":"Invalid deadline","wait_state":{"waiting_on":"date","wait_target":{"ref":"Tomorrow"},"reason":"Publication window","until":"tomorrow"}}`,
	} {
		if got := s.agentTool(t.Context(), a.MachineID, a.SessionID, "report_to_supervisor", json.RawMessage(bad)); !got.IsError {
			t.Fatalf("invalid report was accepted: %s", bad)
		}
	}
	if _, exists := runtimeTodoJSON(t, todoNow(s, todo.ID))["phase"]; exists {
		t.Fatal("invalid reports changed the task's phase")
	}
	if got := s.agentTool(t.Context(), a.MachineID, a.SessionID, "report_to_supervisor", json.RawMessage(runtimeReportWait)); got.IsError {
		t.Fatalf("structured report: %+v", got)
	}
	after := todoNow(s, todo.ID)
	fields := runtimeTodoJSON(t, after)
	if fields["phase"] != "waiting" || after.Stage != todo.Stage || after.Delivery != nil {
		t.Fatalf("structured wait was replaced by delivery prose: phase=%v, stage=%q, delivery=%+v", fields["phase"], after.Stage, after.Delivery)
	}
	row, found, err := s.viewedTodo(t.Context(), todo.ID)
	if err != nil || !found {
		t.Fatalf("read reported wait: found=%t, err=%v", found, err)
	}
	if row.View == nil || row.View.Phase != assistantwire.TodoPhaseWaiting || row.Wait == nil ||
		row.Wait.Kind != assistantwire.TodoWaitKindTodoHandoff || row.Wait.HandoffTodoID != "todo_translation" ||
		row.Wait.WaitingOn != "Translated copy" || !row.Wait.Until.Equal(after.WaitState.Until) ||
		row.Supervision.Parked != nil {
		t.Fatalf("structured dependency did not project without a park: view=%+v wait=%+v", row.View, row.Wait)
	}
	s.advanceTaskReply(t.Context(), todo, a.MachineID, a.SessionID, "Merged, deployed and verified.\n交付：已上线并实测")
	if after := todoNow(s, todo.ID); !reflect.DeepEqual(runtimeTodoJSON(t, after)["wait_state"], fields["wait_state"]) ||
		after.Stage != todo.Stage || after.Delivery != nil {
		t.Fatalf("a later reply replaced the structured wait: %+v", after)
	}
	if got := s.agentTool(t.Context(), a.MachineID, a.SessionID, "report_to_supervisor", json.RawMessage(
		`{"kind":"progress","text":"Back at work","phase":"working"}`)); got.IsError {
		t.Fatalf("resuming report: %+v", got)
	}
	fields = runtimeTodoJSON(t, todoNow(s, todo.ID))
	if fields["phase"] != "working" || fields["wait_state"] != nil {
		t.Fatalf("resuming did not clear the wait: %v", fields)
	}
}

func TestStageTaskRuntimeLandedDoesNotWaitForDeploy(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := t.Context()
	if _, err := s.applyScope(ctx, task, scopeChange{
		Change:       "Accept once merged",
		TaskContract: briefs.TaskContract{WorkMode: assistantwire.WorkModeCoordinate, CompletionMode: assistantwire.CompletionModeLanded},
	}); err != nil {
		t.Fatal(err)
	}
	const pr = "https://github.com/example/app/pull/12"
	s.setTaskStage(ctx, task.ID, "review", pr)
	a := task.Agents[0]
	if result := s.agentTool(ctx, a.MachineID, a.SessionID, "report_to_supervisor", json.RawMessage(
		`{"kind":"progress","text":"The change is in review","phase":"reviewing"}`)); result.IsError {
		t.Fatalf("report runtime: %+v", result)
	}
	at := time.Now().UTC()
	mustDo(t, s.applyPRStatus(ctx, todoNow(s, task.ID), stages.TodoPRStatus{URL: pr, State: "merged", CheckedAt: at}))
	mustDo(t, s.applyRuntimeDeploy(ctx, todoNow(s, task.ID), pr, deployResult{State: stages.DeployOut, Hub: oldHub}, at.Add(time.Second)))
	got := todoNow(s, task.ID)
	if got.Phase != assistantwire.TaskPhaseReviewing || got.WaitState != nil || got.DoneAt != nil ||
		got.Delivery == nil || got.Delivery.State != stages.DeliveryMerged || got.Delivery.Gate != "" {
		t.Fatalf("merged landed task should await review without a deployment hold: phase=%s wait=%+v delivery=%+v done=%v",
			got.Phase, got.WaitState, got.Delivery, got.DoneAt)
	}
	_, p, err := s.todosViewed(ctx, false)
	mustDo(t, err)
	if fact := p.facts[0]; fact.WorkModeNow != assistantwire.WorkModeCoordinate || fact.RequiresDeployment {
		t.Fatalf("projection work=%q requires deployment=%t", fact.WorkModeNow, fact.RequiresDeployment)
	}
	setDeliveryGate(t, s, deliveryGateLive)
	if got := todoNow(s, task.ID); !got.ObservedDeploymentWait() {
		t.Fatalf("landed bypassed the live floor: %+v", got.Delivery)
	}
}

func TestRuntimeDeliveryEventOrder(t *testing.T) {
	const first, second = "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	for _, order := range []string{"mergeA mergeB inA outB report", "inA outB report mergeB mergeA", "inA mergeA report mergeB outB", "mergeB outB inA mergeA report"} {
		store := repositorystore.New(todoTestDB(t))
		service, _, task := newSupervisedServiceOn(t, store)
		ctx, agent := t.Context(), task.Agents[0]
		setDeliveryGate(t, service, deliveryGateLive)
		_, _, err := store.ImportTodoRepositoryLinkDetails(ctx, task.ID, []repository.LinkInput{{URL: first, Role: repository.LinkRoleDelivery}, {URL: second, Role: repository.LinkRoleDelivery}}, "explicit")
		mustDo(t, err)
		service.setTaskStage(ctx, task.ID, "review", first)
		mustDo(t, service.recordTaskRuntimeReport(ctx, todoNow(service, task.ID), agent.MachineID, agent.SessionID, upReportProgress, assistantwire.TaskPhaseReviewing, nil, second, nil, time.Now()))
		at := time.Now().UTC()
		for _, event := range strings.Fields(order) {
			current := todoNow(service, task.ID)
			switch event {
			case "report":
				mustDo(t, service.recordTaskRuntimeReport(ctx, current, agent.MachineID, agent.SessionID, upReportProgress, assistantwire.TaskPhaseReviewing, nil, first, nil, at.Add(time.Second)))
			case "mergeA", "mergeB":
				mustDo(t, service.applyPRStatus(ctx, current, stages.TodoPRStatus{URL: map[string]string{"mergeA": first, "mergeB": second}[event], State: "merged", CheckedAt: at}))
			case "inA":
				mustDo(t, service.applyRuntimeDeploy(ctx, current, first, deployResult{State: stages.DeployIn, Hub: oldHub}, at))
			case "outB":
				mustDo(t, service.applyRuntimeDeploy(ctx, current, second, deployResult{State: stages.DeployNotIn, Hub: oldHub}, at))
			}
		}
		if got := todoNow(service, task.ID); !got.ObservedDeploymentWait() || got.WaitState.Target.Ref != second || got.Delivery.Gate == "" || got.DoneAt != nil {
			t.Fatalf("%s: phase=%s wait=%+v delivery=%+v", order, got.Phase, got.WaitState, got.Delivery)
		}
	}
}

func TestReportTypedWorkModeUsesReportKind(t *testing.T) {
	s, _, task := newSupervisedService(t)
	brief, ok := s.tbriefs.CommittedOfTodo(s, task.ID)
	if !ok || !brief.WorkModeNow.Valid() {
		t.Fatal("the fixture has no typed work mode")
	}
	a := task.Agents[0]
	raw := json.RawMessage(`{"kind":"progress","text":"The site was deployed and verified. Build #1234."}`)
	if got := s.agentTool(t.Context(), a.MachineID, a.SessionID, "report_to_supervisor", raw); got.IsError {
		t.Fatalf("report: %+v", got)
	}
	if got := todoNow(s, task.ID); got.Phase != assistantwire.TaskPhaseWorking || got.Stage != "develop" || got.Delivery != nil {
		t.Fatalf("typed task did not use the progress report: phase=%s, stage=%s, delivery=%+v", got.Phase, got.Stage, got.Delivery)
	}
}

func TestDoneStructuredDeliveryIgnoresProseAndModelHints(t *testing.T) {
	reply := doneReply("Merged, deployed and verified. Build #1234. You need to approve the rollout.")
	reply.structured = true
	in := taskDoneInput{Delivery: true, Replies: []taskDoneReply{reply}, RuntimeDelivery: &stages.TodoDelivery{State: stages.DeliveryPR}}
	model := &cannedJSON{answer: `{"verdict":"done","delivery":"live"}`}
	got, err := judgeTaskDoneWith(t.Context(), model, in)
	if err != nil || got.Verdict != verdictUndelivered || got.Delivery == nil || got.Delivery.State != stages.DeliveryPR ||
		got.Signals.MergedPR || got.Signals.Build {
		t.Fatalf("conflicting prose or model hints won: %+v, %v", got, err)
	}
}

func TestStageTaskRuntimeFromPRAndDeployment(t *testing.T) {
	s, _, task := newSupervisedService(t)
	setDeliveryGate(t, s, deliveryGateLive)
	ctx := t.Context()
	const pr = "https://github.com/example/app/pull/12"
	s.setTaskStage(ctx, task.ID, "develop", pr)
	a := task.Agents[0]
	report := func(raw string) {
		t.Helper()
		if got := s.agentTool(ctx, a.MachineID, a.SessionID, "report_to_supervisor", json.RawMessage(raw)); got.IsError {
			t.Fatalf("report rejected: %+v", got)
		}
	}
	report(`{"kind":"progress","text":"A change is ready for review","phase":"reviewing","delivery_pr":"https://github.com/example/app/pull/12"}`)

	hub := &runningHub{commit: oldHub}
	forge := &statusForge{status: stages.TodoPRStatus{State: "open", Draft: true, HeadOID: "head", Checks: "pending"}}
	forge.sha = mergeSHA
	forge.contains = map[string]bool{oldHub: false, newHub: true}
	s.deploy.forge, s.deploy.hubBuild, s.deploy.listPaths = forge, hub.build, []string{}
	at := time.Now().UTC()
	want := func(phase assistantwire.TaskPhase, stage, delivery, waitRef string) {
		t.Helper()
		got := todoNow(s, task.ID)
		ref := ""
		if got.WaitState != nil {
			ref = got.WaitState.Target.Ref
		}
		if got.Phase != phase || got.Stage != stage || got.Delivery == nil || got.Delivery.State != delivery ||
			ref != waitRef || got.DoneAt != nil {
			t.Fatalf("runtime phase=%s wait=%+v stage=%s delivery=%+v done_at=%v", got.Phase, got.WaitState, got.Stage, got.Delivery, got.DoneAt)
		}
	}
	s.sweepPRStatuses(ctx, at)
	want(assistantwire.TaskPhaseWorking, "review", stages.DeliveryPR, "")
	forge.status.Draft = false
	at = at.Add(deployRecheck)
	s.sweepPRStatuses(ctx, at)
	want(assistantwire.TaskPhaseWaiting, "review", stages.DeliveryPR, pr)
	forge.status.Checks = "success"
	at = at.Add(deployRecheck)
	s.sweepPRStatuses(ctx, at)
	want(assistantwire.TaskPhaseReviewing, "review", stages.DeliveryPR, "")

	// A document dependency survives merge and deployment observations for the PR.
	report(runtimeReportWait)
	forge.status.State, forge.merged = "merged", true
	at = at.Add(deployRecheck)
	s.sweepPRStatuses(ctx, at)
	want(assistantwire.TaskPhaseWaiting, "merge", stages.DeliveryMerged, "todo_translation")
	at = at.Add(deployRecheck)
	s.sweepDeploys(at)
	want(assistantwire.TaskPhaseWaiting, "merge", stages.DeliveryMerged, "todo_translation")

	report(`{"kind":"progress","text":"Translation complete","phase":"working"}`)
	// The same merge still needs the new commit in the running build.
	hub.deploy(newHub)
	at = at.Add(deployRecheck)
	s.sweepDeploys(at)
	want(assistantwire.TaskPhaseReviewing, "deploy", stages.DeliveryLive, "")
	hub.deploy(oldHub)
	at = at.Add(deployRecheck)
	s.sweepDeploys(at)
	want(assistantwire.TaskPhaseWaiting, "deploy", stages.DeliveryMerged, pr)

	// A delayed successful comparison cannot replace the newer observation.
	mustDo(t, s.applyRuntimeDeploy(ctx, task, pr, deployResult{State: stages.DeployIn, Hub: newHub}, at.Add(-time.Minute)))
	want(assistantwire.TaskPhaseWaiting, "deploy", stages.DeliveryMerged, pr)
}

func TestCloseoutParkUsesReportedWait(t *testing.T) {
	s, f, task := newSupervisedService(t)
	a := task.Agents[0]
	now := time.Now().UTC()
	at := now.Add(time.Hour)
	wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser, Target: assistantwire.TaskWaitTarget{Ref: "Publishing permission"},
		Reason: "Confirm the publication", Until: at}
	report := func() {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"kind": "progress", "text": "Waiting for release", "wait_state": wait})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.agentTool(t.Context(), a.MachineID, a.SessionID, "report_to_supervisor", raw); got.IsError {
			t.Fatalf("report: %+v", got)
		}
	}
	c := proto.Session{MachineID: a.MachineID, SessionID: a.SessionID, Status: proto.StatusDone, UpdatedAt: now}
	f.setSessions(a.MachineID, c)
	report()
	if s.parkCloseout(t.Context(), task, c, now) {
		t.Fatal("owner-only decision was automatically parked")
	}
	got, err := s.judgeTaskDone(t.Context(), task)
	if err != nil || got.Verdict != turns.VerdictNeedsUser || got.Reason != wait.Reason {
		t.Fatalf("done judge ignored the reported owner wait: %+v, %v", got, err)
	}
	wait.WaitingOn, wait.Target.Ref, wait.Reason = assistantwire.WaitDate, "Publishing window", "The window opens in an hour"
	report()
	if !s.parkCloseout(t.Context(), task, c, now) {
		t.Fatal("structured date did not park without a prose closeout")
	}
	p := todoNow(s, task.ID).Supervision.Parking()
	if p == nil || p.WaitingOn != parkDate || p.Reason != wait.Reason || p.Evidence.Target != wait.Target.Ref {
		t.Fatalf("park did not use the reported wait: %+v", p)
	}
}

func runtimeTodoJSON(t *testing.T, todo Todo) map[string]any {
	t.Helper()
	raw, err := json.Marshal(todo)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestStaleRuntimeExternalWaitClearedOnParkMergeAndReload(t *testing.T) {
	const pr = "https://github.com/example/app/pull/42"
	s, f, task := newSupervisedService(t)
	ctx, a, now := t.Context(), task.Agents[0], time.Now().UTC().Truncate(time.Second)
	key := [2]string{a.MachineID, a.SessionID}
	mustDo(t, s.putTriageSwitches(ctx, TriageSwitches{Enabled: true, Wake: true}))
	s.setTaskStage(ctx, task.ID, "review", pr)
	mustDo(t, s.applyPRStatus(ctx, todoNow(s, task.ID), stages.TodoPRStatus{URL: pr, State: "open", HeadOID: "head1", Checks: "pending", CheckedAt: now}))
	mustDo(t, s.recordTaskRuntimeReport(ctx, todoNow(s, task.ID), a.MachineID, a.SessionID, upReportProgress, assistantwire.TaskPhaseWaiting,
		&assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: pr}, Reason: "PR checks pending"}, pr, nil, now))
	c := proto.Session{MachineID: a.MachineID, SessionID: a.SessionID, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now}
	f.setSessions(a.MachineID, c)
	// Park cancels CI watch via workGuard and exits stale blocked/external.
	w := *taskRuntimeWork(todoNow(s, task.ID), "")
	w.TurnAt, w.By = now, "rule"
	e := db.SessionWork{MachineID: a.MachineID, SessionID: a.SessionID, TurnAt: now, Work: w}
	startRuntimeCIWatch(todoNow(s, task.ID), &e, now, now.Add(10*time.Minute))
	s.putWork(ctx, e)
	_, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		v.State, v.Reviews = todobook.ReviewParked, append(v.Reviews, TaskReview{At: now, Verdict: todobook.ReviewParked, Reason: "PR checks pending"})
		return true
	})
	mustDo(t, err)
	s.workWake(ctx, s.newWorkView(ctx), key, e.WakeAt.Add(time.Second))
	if got, ok := s.workEntry(key); !ok || got.WakeAt != nil || got.Work.CI != nil || got.Work.Phase != "" || got.Work.On != "" {
		t.Fatalf("park-cancelled CI watch left stale wait: ok=%v %+v", ok, got)
	}
	// PR merge leaves TaskPhaseWaiting and clears persisted zombie runtime wait.
	zombie := db.SessionWork{MachineID: a.MachineID, SessionID: a.SessionID, TurnAt: now, Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "PR checks pending", Line: "PR checks pending", TurnAt: now}}
	s.putWork(ctx, zombie)
	mustDo(t, s.applyPRStatus(ctx, todoNow(s, task.ID), stages.TodoPRStatus{URL: pr, State: "merged", CheckedAt: now.Add(time.Minute)}))
	if got, ok := s.workEntry(key); !ok || got.Work.Phase != "" || got.Work.On != "" {
		t.Fatalf("PR merge left stale runtime wait: ok=%v %+v", ok, got)
	}
	// Read paths (loadedWorkReport, triageStatus, loadWork) converge zombies while preserving background/limit waits.
	bg := db.SessionWork{MachineID: a.MachineID, SessionID: "bg", TurnAt: now, Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Line: "1 background task running", TurnAt: now}}
	lim := db.SessionWork{MachineID: a.MachineID, SessionID: "lim", TurnAt: now, Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", ResetsAt: now.Add(time.Hour), Line: "resets later", TurnAt: now}}
	s.putWork(ctx, zombie)
	s.putWork(ctx, bg)
	s.putWork(ctx, lim)
	if rep := s.loadedWorkReport(ctx); len(rep.Sessions) != 2 {
		t.Fatalf("loadedWorkReport sessions = %+v, want only bg and lim", rep.Sessions)
	}
	c.Work = &zombie.Work
	if st := triageStatus(todoNow(s, task.ID), func(_, _ string) (proto.Session, bool) { return c, true }, now.Add(2*time.Minute)); st == "waiting" {
		t.Fatalf("triageStatus treated zombie runtime wait as waiting")
	}
	restarted := newServiceOn(t, f, &workMemStore{rows: map[[2]string]db.SessionWork{key: zombie, {a.MachineID, "bg"}: bg, {a.MachineID, "lim"}: lim}})
	putTodo(restarted, todoNow(s, task.ID))
	if !restarted.loadWork(ctx) {
		t.Fatal("restarted loadWork failed")
	}
	gotZ, _ := restarted.workEntry(key)
	gotBg, _ := restarted.workEntry([2]string{a.MachineID, "bg"})
	gotLim, _ := restarted.workEntry([2]string{a.MachineID, "lim"})
	if gotZ.Work.Phase != "" || gotZ.Work.On != "" || gotBg.Work.Phase != proto.WorkBlocked || gotLim.Work.Phase != proto.WorkBlocked {
		t.Fatalf("loadWork self-heal mismatch: zombie=%+v bg=%+v lim=%+v", gotZ, gotBg, gotLim)
	}
}
