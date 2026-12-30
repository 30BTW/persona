package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func callCloseoutCheck(t *testing.T, svc *assistant.Service, machine string, req assistantwire.CloseoutCheckRequest) assistantwire.CloseoutCheckResponse {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	res, handled, err := svc.NodeRequest(t.Context(), machine, assistantwire.MethodCloseoutCheck, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest(%s): handled=%v err=%v", assistantwire.MethodCloseoutCheck, handled, err)
	}
	out, ok := res.(assistantwire.CloseoutCheckResponse)
	if !ok {
		t.Fatalf("unexpected closeoutCheck response type %T", res)
	}
	return out
}

func callCloseoutBrief(t *testing.T, svc *assistant.Service, machine string, req assistantwire.CloseoutBriefRequest) assistantwire.CloseoutBriefResponse {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	res, handled, err := svc.NodeRequest(t.Context(), machine, assistantwire.MethodCloseoutBrief, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest(%s): handled=%v err=%v", assistantwire.MethodCloseoutBrief, handled, err)
	}
	out, ok := res.(assistantwire.CloseoutBriefResponse)
	if !ok {
		t.Fatalf("unexpected closeoutBrief response type %T", res)
	}
	return out
}

func waitWorkEntry(t *testing.T, st *closeoutWorkStore, machine, sid string, match func(db.SessionWork) bool) db.SessionWork {
	t.Helper()
	var got db.SessionWork
	waitSettleUntil(t, "work entry", 10*time.Second, func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		row, ok := st.rows[[2]string{machine, sid}]
		if ok && match(row) {
			got = row
			return true
		}
		return false
	})
	return got
}

func newSingleTrackCloseoutEnv(t *testing.T) (*assistant.Service, *closeoutSnapshotHub, *closeoutWorkStore, string) {
	t.Helper()
	ctx := t.Context()
	base := newSettleIntegrationHub(t, `{"phase":"blocked","on":"user","line":"triage model must not run"}`)
	base.hello.Locale = "en"
	base.hello.Agents.Triage.SettleSeconds = 1
	st := newCloseoutWorkStore()
	hub := &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "owner"}); err != nil {
		t.Fatal(err)
	}
	const todoID = "todo_single_track"
	const prURL = "https://github.com/example/app/pull/42"
	now := time.Now().UTC().Add(-time.Minute)
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Single-track closeout task", Origin: "owner", ItemType: db.ItemTypeTask,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, stages.Key, map[string]stages.TodoStage{
		todoID: {PR: prURL},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "s1", "Worker", "/code/app", "claude", "", "manual", "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: todoID, Supervisor: "owner", SupervisorSource: "manual", State: "",
		Reviews: json.RawMessage(`[]`), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("box", proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now().UTC(),
	})
	devs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	if code, body := resumeHTTPJSON(t, svc, "PUT", "/api/v1/agents/triage", map[string]any{
		"enabled": true, "closeout": true, "decide": true,
	}); code != 200 {
		t.Fatalf("put triage switches: %d %s", code, body)
	}
	return svc, hub, st, todoID
}

// TestSupervisorReportUnifiesCloseoutAndAllowsStopHook verifies that accepted
// terminal/blocking report_to_supervisor reports synchronously populate WorkState/Closeout,
// permit Stop hooks when PendingApprovalFiles is empty, reject bypass when pending approval
// files remain or a new turn begins, and settle without invoking the triage LLM.
func TestSupervisorReportUnifiesCloseoutAndAllowsStopHook(t *testing.T) {
	svc, hub, st, _ := newSingleTrackCloseoutEnv(t)
	ctx := t.Context()

	// Before any terminal/blocking report, Stop hook still asks for a closeout.
	if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason == "" {
		t.Fatal("expected Stop hook to request closeout before supervisor report")
	}

	// Ordinary progress does not satisfy closeoutCheck or populate closeout work state.
	if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
		"kind": "progress", "text": "Investigating logs",
	}); err != nil {
		t.Fatalf("progress report failed: %v", err)
	}
	if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason == "" {
		t.Fatal("ordinary progress report must not bypass closeoutCheck")
	}

	// Accepted done report with delivery PR populates Closeout + WorkState synchronously.
	const prURL = "https://github.com/example/app/pull/42"
	if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
		"kind":        "done",
		"text":        "Implemented single-track closeout",
		"evidence":    []string{"go test ./internal/closeout/... passed"},
		"delivery_pr": prURL,
	}); err != nil {
		t.Fatalf("done report failed: %v", err)
	}
	row := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
		return e.Work.Phase == proto.WorkDone && e.Work.Closeout != nil
	})
	if row.Work.Line != "Implemented single-track closeout" || row.Work.By != closeout.WorkByReport {
		t.Fatalf("unexpected synced work row: %+v", row.Work)
	}
	if row.Work.Closeout.Status != proto.CloseoutDone || row.Work.Closeout.Delivery != "pr" ||
		len(row.Work.Artifacts) == 0 || row.Work.Artifacts[0].Kind != proto.WorkArtifactPR || row.Work.Artifacts[0].Ref != prURL {
		t.Fatalf("unexpected closeout/artifacts: closeout=%+v artifacts=%+v", row.Work.Closeout, row.Work.Artifacts)
	}

	// Stop hook passes when PendingApprovalFiles is empty.
	if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason != "" {
		t.Fatalf("expected Stop hook to pass after done report, got reason: %q", res.Reason)
	}
	// Stop hook still blocks when PendingApprovalFiles is non-empty.
	if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{
		SessionID: "s1", PendingApprovalFiles: []string{"docs/proposal.md"},
	}); !strings.Contains(res.Reason, "docs/proposal.md") {
		t.Fatalf("expected PendingApprovalFiles to keep blocking Stop hook, got: %q", res.Reason)
	}

	// When the turn stops without a prose closeout block, triage settles deterministically without LLM calls.
	stopAt := time.Now().UTC().Add(5 * time.Second)
	hub.setSessions("box", proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
		Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: stopAt,
		LastText: "All done and reported.",
	})
	hub.setItems("s1", proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "All done and reported.", TS: stopAt})
	svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "s1"})
	settled := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
		return e.Work.By == "rule" && e.TurnAt.Equal(stopAt)
	})
	if settled.Work.Phase != proto.WorkDone || settled.Work.Line != "Implemented single-track closeout" ||
		settled.Work.Closeout == nil || len(settled.Work.Artifacts) == 0 || settled.Work.Artifacts[0].Ref != prURL {
		t.Fatalf("settled work lost report closeout/artifacts: %+v", settled.Work)
	}

	// Starting a new turn invalidates the previous turn's report for closeoutCheck.
	svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "s1"})
	if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason == "" {
		t.Fatal("new turn without a fresh supervisor report must not reuse prior turn's report")
	}
}

func TestSupervisorReportBlockedQuestionAndWaitingSync(t *testing.T) {
	t.Run("blocked", func(t *testing.T) {
		svc, _, st, _ := newSingleTrackCloseoutEnv(t)
		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind": "blocked", "text": "Waiting for staging DB access",
		}); err != nil {
			t.Fatalf("blocked report failed: %v", err)
		}
		row := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.Closeout != nil
		})
		if row.Work.On != proto.WaitExternal || row.Work.Line != "Waiting for staging DB access" || row.Work.Closeout.Status != proto.CloseoutBlocked {
			t.Fatalf("unexpected blocked work: %+v", row.Work)
		}
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason != "" {
			t.Fatalf("blocked report should allow Stop hook, got: %q", res.Reason)
		}
	})

	t.Run("question", func(t *testing.T) {
		svc, hub, st, _ := newSingleTrackCloseoutEnv(t)
		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind": "question", "text": "Keep legacy compatibility mode?",
		}); err != nil {
			t.Fatalf("question report failed: %v", err)
		}
		row := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.On == proto.WaitUser && e.Work.Closeout != nil
		})
		if row.Work.Closeout.Unblock != "user" || row.Work.Line != "Keep legacy compatibility mode?" {
			t.Fatalf("unexpected question work: %+v", row.Work)
		}
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason != "" {
			t.Fatalf("question report should allow Stop hook, got: %q", res.Reason)
		}
		if ids := hub.workCardIDs(); len(ids) != 0 {
			t.Fatalf("supervised question report must not open generic work card: %v", ids)
		}
	})

	t.Run("phase waiting", func(t *testing.T) {
		svc, _, st, _ := newSingleTrackCloseoutEnv(t)
		const prURL = "https://github.com/example/app/pull/99"
		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind":  "progress",
			"phase": "waiting",
			"text":  "Changes pushed",
			"wait_state": map[string]any{
				"waiting_on":  "external",
				"wait_target": map[string]any{"kind": "pr", "ref": prURL},
				"reason":      "Waiting for CI checks",
			},
		}); err != nil {
			t.Fatalf("waiting report failed: %v", err)
		}
		row := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.Closeout != nil
		})
		if row.Work.Line != "Waiting for CI checks" || len(row.Work.Artifacts) == 0 || row.Work.Artifacts[0].Ref != prURL {
			t.Fatalf("unexpected waiting work: %+v", row.Work)
		}
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason != "" {
			t.Fatalf("phase waiting report should allow Stop hook, got: %q", res.Reason)
		}
	})
}

// TestSlimSupervisedCloseoutBriefSkipping verifies that tasks_placement and closeoutStart
// omit closeout_brief/closeout_rules for slim supervised tasks with a verified report channel
// and no live delivery gate, while preserving byte-for-byte injection for non-slim,
// unverified report channel, live delivery gate, and unsupervised terminal sessions.
func TestSlimSupervisedCloseoutBriefSkipping(t *testing.T) {
	dispatchPrompt := func(t *testing.T, slim, verified, liveDelivery bool) (prompt, startHookCtx, unsupervisedHookCtx string) {
		t.Helper()
		s, h := newReadonlyFollowupService(t)
		hub := &noReportChannelHub{
			readonlyFollowupHub: h,
			launchers:           []proto.Launcher{{Name: "claude", Agent: "claude"}},
		}
		if verified {
			hub.nodeExec = "/opt/persona/personad"
		}
		var mu sync.Mutex
		var startedSID string
		origDeviceCall := hub.DeviceCall
		_ = origDeviceCall
		s.Close()

		store := newDispositionTestStore()
		if err := store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
			t.Fatal(err)
		}
		devs := &noReportChannelDevices{
			legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub},
			hub:                   hub,
		}
		svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
		t.Cleanup(svc.Close)

		// Enable triage + closeout switches, and configure slim & delivery gate.
		if code, body := resumeHTTPJSON(t, svc, http.MethodPut, "/api/v1/agents/triage", map[string]any{
			"enabled": true, "closeout": true,
		}); code != http.StatusOK {
			t.Fatalf("put triage switches: %d %s", code, body)
		}
		deliveryGate := "off"
		if liveDelivery {
			deliveryGate = "live"
		}
		requireCleanupHTTP(t, svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{
			"prompt_worker_slim": slim,
			"delivery_gate":      deliveryGate,
		})

		// Unverified channel uses a custom non-MCP launcher with no verified node executable.
		taskPayload := map[string]any{
			"title": "Inspect", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
			"workspace": "none", "permission": "bypassPermissions", "why": "The code is on this computer",
			"user_requested": true, "prompt": "Investigate the module.",
			"done_when": []string{"Report the findings."},
		}
		if !verified {
			hub.launchers = []proto.Launcher{{Name: "codex", Agent: "codex"}}
			taskPayload["launcher"] = "codex"
		}
		out, err := runToolJSON(t, svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{taskPayload}})
		if err != nil {
			t.Fatalf("task_plan: %s (%v)", out, err)
		}
		waitWorkspaceCond(t, "dispatched agent", func() bool { return h.cleanupStarts() == 1 })
		h.wsMu.Lock()
		startReq := h.backendStarts[0]
		h.wsMu.Unlock()
		p, _ := startReq["prompt"].(string)
		if instr, _ := startReq["task_instructions"].(string); instr != "" {
			p += "\n\n" + instr
		}
		h.resumeFakeHub.mu.Lock()
		if list := h.resumeFakeHub.sessions["box"]; len(list) > 0 {
			mu.Lock()
			startedSID = list[0].SessionID
			mu.Unlock()
		}
		h.resumeFakeHub.mu.Unlock()
		if startedSID == "" {
			t.Fatal("expected started session id")
		}
		// Wait briefly for linkPlanAgent + restage to link the session to the todo.
		waitSettleUntil(t, "session linked to todo", 5*time.Second, func() bool {
			code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
			return code == http.StatusOK && strings.Contains(string(body), startedSID)
		})
		startHookCtx = callCloseoutBrief(t, svc, "box", assistantwire.CloseoutBriefRequest{SessionID: startedSID, Cwd: "/code/app"}).Context
		unsupervisedHookCtx = callCloseoutBrief(t, svc, "box", assistantwire.CloseoutBriefRequest{SessionID: "manual-term-1", Cwd: "/code/app"}).Context
		return p, startHookCtx, unsupervisedHookCtx
	}

	hasCloseout := func(text string) bool {
		return strings.Contains(text, "<closeout status=") || strings.Contains(text, "Closeout record") || strings.Contains(text, "收尾记录")
	}

	// 1. slim && verified && !delivery => skips both placement closeoutBrief and SessionStart closeoutStart.
	slimPrompt, slimHook, manualHook := dispatchPrompt(t, true, true, false)
	if hasCloseout(slimPrompt) {
		t.Fatalf("slim supervised worker with verified channel must omit closeout_brief:\n%s", slimPrompt)
	}
	if !strings.Contains(slimPrompt, "report_to_supervisor") {
		t.Fatalf("slim supervised worker must retain report_to_supervisor guidance:\n%s", slimPrompt)
	}
	if slimHook != "" {
		t.Fatalf("closeoutStart must skip slim supervised worker with verified channel, got:\n%s", slimHook)
	}
	if !hasCloseout(manualHook) {
		t.Fatalf("unsupervised manual terminal must keep closeoutStart context, got:\n%s", manualHook)
	}

	// 2. prompt_worker_slim=false => keeps closeoutBrief and closeoutStart.
	fullPrompt, fullHook, _ := dispatchPrompt(t, false, true, false)
	if !hasCloseout(fullPrompt) || !hasCloseout(fullHook) {
		t.Fatalf("non-slim worker must keep closeout brief (prompt=%v hook=%v)", hasCloseout(fullPrompt), hasCloseout(fullHook))
	}

	// 3. !verifiedReportChannel => keeps closeoutBrief and closeoutStart.
	unverifiedPrompt, unverifiedHook, _ := dispatchPrompt(t, true, false, false)
	if !hasCloseout(unverifiedPrompt) || !hasCloseout(unverifiedHook) {
		t.Fatalf("unverified report channel worker must keep closeout brief (prompt=%v hook=%v)", hasCloseout(unverifiedPrompt), hasCloseout(unverifiedHook))
	}

	// 4. delivery == true (live delivery gate) => keeps closeoutBrief and closeoutStart.
	deliveryPrompt, deliveryHook, _ := dispatchPrompt(t, true, true, true)
	if !hasCloseout(deliveryPrompt) || !hasCloseout(deliveryHook) {
		t.Fatalf("delivery-gated worker must keep closeout brief (prompt=%v hook=%v)", hasCloseout(deliveryPrompt), hasCloseout(deliveryHook))
	}
}

// TestSlimSupervisedCloseoutStartFailClosedForUnmarkedSessions verifies that
// pre-upgrade, manually linked, unmarked, or contradictorily marked supervised
// sessions keep SessionStart closeout context in slim mode unless positive
// VerifiedReportChannelSessions evidence is persisted.
func TestSlimSupervisedCloseoutStartFailClosedForUnmarkedSessions(t *testing.T) {
	hasCloseout := func(text string) bool {
		return strings.Contains(text, "<closeout status=") || strings.Contains(text, "Closeout record") || strings.Contains(text, "收尾记录")
	}

	runCase := func(t *testing.T, stage stages.TodoStage) string {
		t.Helper()
		ctx := t.Context()
		base := newSettleIntegrationHub(t, `{"phase":"done","line":"unused"}`)
		base.hello.Locale = "en"
		st := newCloseoutWorkStore()
		hub := &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh}
		if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "owner"}); err != nil {
			t.Fatal(err)
		}
		const todoID = "todo_fail_closed_brief"
		now := time.Now().UTC().Add(-time.Minute)
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Fail-closed closeoutStart task", Origin: "owner", ItemType: db.ItemTypeTask,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, stages.Key, map[string]stages.TodoStage{todoID: stage}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "s1", "Worker", "/code/app", "claude", "", "manual", "", now); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: todoID, Supervisor: "owner", SupervisorSource: "manual", State: "",
			Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now().UTC(),
		})
		devs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(svc.Close)
		if code, body := resumeHTTPJSON(t, svc, http.MethodPut, "/api/v1/agents/triage", map[string]any{
			"enabled": true, "closeout": true,
		}); code != http.StatusOK {
			t.Fatalf("put triage switches: %d %s", code, body)
		}
		requireCleanupHTTP(t, svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{
			"prompt_worker_slim": true,
			"delivery_gate":      "off",
		})
		return callCloseoutBrief(t, svc, "box", assistantwire.CloseoutBriefRequest{SessionID: "s1", Cwd: "/code/app"}).Context
	}

	if got := runCase(t, stages.TodoStage{}); !hasCloseout(got) {
		t.Fatalf("pre-upgrade / manually linked session without positive verification must keep closeoutStart, got %q", got)
	}
	if got := runCase(t, stages.TodoStage{VerifiedReportChannelSessions: []string{"box/other"}}); !hasCloseout(got) {
		t.Fatalf("session absent from VerifiedReportChannelSessions must keep closeoutStart, got %q", got)
	}
	if got := runCase(t, stages.TodoStage{
		VerifiedReportChannelSessions: []string{"box/s1"},
		NoReportChannelSessions:       []string{"box/s1"},
	}); !hasCloseout(got) {
		t.Fatalf("contradictory stage marks must stay fail-closed, got %q", got)
	}
	if got := runCase(t, stages.TodoStage{VerifiedReportChannelSessions: []string{"box/s1"}}); got != "" {
		t.Fatalf("positively verified slim supervised session should skip closeoutStart, got %q", got)
	}
}

// TestDeferredNonBlockingQuestionAndSupersededReportsDoNotHijackTriage verifies that:
//  1. A non-blocking deferred question queued by reportLater without an explicit wait
//     is not projected as a terminal WaitUser closeout and does not hijack triageTurnModel
//     when the worker finishes other work and stops.
//  2. An explicit phase="waiting" + wait_state on a deferred question still projects its wait.
//  3. An ordinary progress report after an earlier blocking question clears the stale report.
//  4. Non-report tool execution after an earlier urgent question supersedes the blocking
//     report in triageTurnModel so the final reply is judged instead.
func TestDeferredNonBlockingQuestionAndSupersededReportsDoNotHijackTriage(t *testing.T) {
	newReportingCloseoutEnv := func(t *testing.T, triageReply string) (*assistant.Service, *closeoutSnapshotHub, *closeoutWorkStore) {
		t.Helper()
		ctx := t.Context()
		base := newSettleIntegrationHub(t, triageReply)
		base.hello.Locale = "en"
		base.hello.Agents.Triage.SettleSeconds = 1
		st := newCloseoutWorkStore()
		hub := &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh}
		now := time.Now().UTC().Add(-time.Minute)
		if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "owner"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "assistant.task_reporters", map[string]any{
			"report_conv": map[string]any{"machine_id": "server", "at": now.Format(time.RFC3339Nano)},
		}); err != nil {
			t.Fatal(err)
		}
		const todoID = "todo_deferred_q"
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Deferred question task", Origin: "report_conv", ItemType: db.ItemTypeTask,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "s1", "Worker", "/code/app", "claude", "", "manual", "", now); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: todoID, Supervisor: "report_conv", SupervisorSource: "manual", State: "",
			Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		hub.setSessions("server", proto.Session{
			SessionID: "report_conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle,
		})
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now().UTC(),
		})
		devs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(svc.Close)
		if code, body := resumeHTTPJSON(t, svc, "PUT", "/api/v1/agents/triage", map[string]any{
			"enabled": true, "closeout": true, "decide": true,
		}); code != http.StatusOK {
			t.Fatalf("put triage switches: %d %s", code, body)
		}
		return svc, hub, st
	}

	t.Run("non-blocking reportLater does not project WaitUser or hijack final triage", func(t *testing.T) {
		svc, hub, st := newReportingCloseoutEnv(t, `{"phase":"done","line":"Finished the rest of the task"}`)
		ctx := t.Context()

		out, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind":   "question",
			"urgent": false,
			"text":   "Should we rename the old helper later?",
		})
		if err != nil {
			t.Fatalf("deferred question failed: %v", err)
		}
		if !strings.Contains(out, "Go on with other work") {
			t.Fatalf("expected reportLater queued reply, got %q", out)
		}
		// Must not store a terminal WaitUser projection or bypass Stop hook closeoutCheck.
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason == "" {
			t.Fatal("non-blocking deferred question must not satisfy closeoutCheck")
		}
		st.mu.Lock()
		_, hasWork := st.rows[[2]string{"box", "s1"}]
		st.mu.Unlock()
		if hasWork {
			t.Fatal("non-blocking reportLater must not write terminal WaitUser SessionWork")
		}

		// Worker continues other work and stops with a plain reply; triageTurnModel must judge the real final reply.
		stopAt := time.Now().UTC().Add(5 * time.Second)
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: stopAt,
			LastText: "Finished the rest of the task cleanly.",
		})
		hub.setItems("s1", proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Finished the rest of the task cleanly.", TS: stopAt})
		svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "s1"})
		settled := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.TurnAt.Equal(stopAt) && e.Work.Phase != ""
		})
		if settled.Work.Phase != proto.WorkDone || settled.Work.On == proto.WaitUser || settled.Work.Line != "Finished the rest of the task" {
			t.Fatalf("deferred question hijacked final triage: %+v", settled.Work)
		}
	})

	t.Run("deferred question with explicit phase waiting still projects its wait", func(t *testing.T) {
		svc, _, st := newReportingCloseoutEnv(t, `{"phase":"done","line":"triage model must not run"}`)
		const prURL = "https://github.com/example/app/pull/108"
		out, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind":   "question",
			"urgent": false,
			"phase":  "waiting",
			"text":   "Need confirmation before release",
			"wait_state": map[string]any{
				"waiting_on":  "external",
				"wait_target": map[string]any{"kind": "pr", "ref": prURL},
				"reason":      "Waiting for PR checks before owner decision",
			},
		})
		if err != nil {
			t.Fatalf("deferred waiting question failed: %v", err)
		}
		if !strings.Contains(out, "Go on with other work") {
			t.Fatalf("expected reportLater queued reply, got %q", out)
		}
		row := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.Closeout != nil
		})
		if row.Work.Line != "Waiting for PR checks before owner decision" || row.Work.By != closeout.WorkByReport {
			t.Fatalf("explicit waiting deferred question work mismatch: %+v", row.Work)
		}
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason != "" {
			t.Fatalf("explicit waiting deferred question should allow Stop hook, got %q", res.Reason)
		}
	})

	t.Run("progress report clears earlier urgent question report", func(t *testing.T) {
		svc, _, st, _ := newSingleTrackCloseoutEnv(t)
		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind": "question", "text": "Need input on optional setting?",
		}); err != nil {
			t.Fatalf("question failed: %v", err)
		}
		waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.By == closeout.WorkByReport
		})
		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind": "progress", "text": "Continuing with independent refactor",
		}); err != nil {
			t.Fatalf("progress failed: %v", err)
		}
		waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == "" && e.Work.By == ""
		})
		if res := callCloseoutCheck(t, svc, "box", assistantwire.CloseoutCheckRequest{SessionID: "s1"}); res.Reason == "" {
			t.Fatal("progress report should invalidate prior question for closeoutCheck")
		}
	})

	t.Run("later tool execution supersedes urgent blocking question in triageTurnModel", func(t *testing.T) {
		svc, hub, st := newReportingCloseoutEnv(t, `{"phase":"done","line":"Completed independent work"}`)
		ctx := t.Context()

		if _, err := runAgentToolOn(t, svc, "box", "s1", "report_to_supervisor", map[string]any{
			"kind": "question", "urgent": true, "text": "Prefer option A or B?",
		}); err != nil {
			t.Fatalf("urgent question failed: %v", err)
		}
		waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.Work.Phase == proto.WorkBlocked && e.Work.By == closeout.WorkByReport
		})

		stopAt := time.Now().UTC().Add(5 * time.Second)
		hub.setSessions("box", proto.Session{
			SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
			Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: stopAt,
			LastText: "Completed independent work after asking.",
		})
		hub.setItems("s1",
			proto.Item{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__report_to_supervisor", ToolInput: json.RawMessage(`{"kind":"question","text":"Prefer option A or B?"}`), TS: stopAt.Add(-3 * time.Second)},
			proto.Item{ID: "t2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Edit", ToolInput: json.RawMessage(`{"file_path":"/code/app/main.go"}`), TS: stopAt.Add(-2 * time.Second)},
			proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Completed independent work after asking.", TS: stopAt},
		)
		svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "s1"})
		settled := waitWorkEntry(t, st, "box", "s1", func(e db.SessionWork) bool {
			return e.TurnAt.Equal(stopAt) && e.Work.Phase != ""
		})
		if settled.Work.Phase != proto.WorkDone || settled.Work.Line != "Completed independent work" {
			t.Fatalf("later tool execution did not supersede urgent question in triage: %+v", settled.Work)
		}
	})
}
