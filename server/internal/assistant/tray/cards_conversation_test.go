package tray

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A task handed to a leader conversation stays in that leader's In progress tray while it runs, not only when it
// reaches user_check or a decision ask (#28499). The conversation remains its origin's tray too.
func TestInConversationCountsCurrentSupervisorInEveryState(t *testing.T) {
	running := &todo{
		Origin: "main",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-1",
			State:      reviewAccepted,
		},
	}
	if !inConversation(running, "leader-1", false) {
		t.Fatal("a running task supervised by this conversation must be in its tray")
	}
	if !inConversation(running, "main", false) {
		t.Fatal("the origin conversation still owns its handed-out task")
	}
	if inConversation(running, "leader-2", false) {
		t.Fatal("a different conversation must not get the task")
	}

	// Handed from one leader to another: membership moves with the current supervisor while the origin keeps it.
	handed := &todo{
		Origin: "leader-1",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-2",
			State:      reviewAccepted,
		},
	}
	if !inConversation(handed, "leader-2", false) {
		t.Fatal("the current supervisor must list the handed-over task")
	}
	if !inConversation(handed, "leader-1", false) {
		t.Fatal("the origin leader still lists its own task")
	}

	// Existing behaviour: a supervised task waiting for the owner still counts under the old review gates.
	review := &todo{
		Origin: "main",
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "leader-1",
			State:      reviewUserCheck,
		},
	}
	if !inConversation(review, "leader-1", false) {
		t.Fatal("a user_check supervised task stays in the supervisor tray")
	}

	// A task with no supervisor is only in its origin's tray.
	plain := &todo{Origin: "main"}
	if !inConversation(plain, "main", false) {
		t.Fatal("the origin must list its own task")
	}
	if inConversation(plain, "leader-1", false) {
		t.Fatal("an unsupervised task must not appear in another conversation")
	}

	// The main conversation's every-task view is unchanged.
	if !inConversation(plain, "main", true) {
		t.Fatal("everyTodo keeps listing every task")
	}
}

func TestDirectionTrayAttributionMatchesEffectiveAndExplicitDirection(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	needsUser := assistantwire.TrayTodo{
		ID:                   "t-needs",
		Title:                "Approve rollout plan",
		Origin:               "main",
		EffectiveDirectionID: "dir-1",
		CreatedAt:            now.Add(-20 * time.Minute),
		UpdatedAt:            now.Add(-5 * time.Minute),
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      reviewNeedsUser,
			UpdatedAt:  now.Add(-5 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict: "Choose rollout option",
			AskedAt: now.Add(-5 * time.Minute),
			Outcome: "decide",
		},
	}
	userCheck := assistantwire.TrayTodo{
		ID:                   "t-verify",
		Title:                "Verify release build",
		Origin:               "other-chat",
		EffectiveDirectionID: "dir-1",
		CreatedAt:            now.Add(-30 * time.Minute),
		UpdatedAt:            now.Add(-3 * time.Minute),
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      reviewUserCheck,
			UpdatedAt:  now.Add(-3 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict: "Please verify",
			AskedAt: now.Add(-3 * time.Minute),
		},
	}
	explicitOnly := assistantwire.TrayTodo{
		ID:          "t-explicit",
		Title:       "Explicit direction task",
		Origin:      "main",
		DirectionID: "dir-2",
		CreatedAt:   now.Add(-15 * time.Minute),
		UpdatedAt:   now.Add(-2 * time.Minute),
	}

	if !inConversation(&needsUser, "dir-1", false) || !inConversation(&userCheck, "dir-1", false) {
		t.Fatal("tasks with effective_direction_id=dir-1 must belong to dir-1")
	}
	if inConversation(&needsUser, "dir-2", false) || inConversation(&userCheck, "dir-2", false) {
		t.Fatal("tasks with effective_direction_id=dir-1 must not belong to dir-2")
	}
	if !inConversation(&explicitOnly, "dir-2", false) || inConversation(&explicitOnly, "dir-1", false) {
		t.Fatal("task with explicit direction_id=dir-2 must belong only to dir-2 and its origin")
	}

	var visited []wireids.ConversationID
	VisitTodoConversations(&needsUser, func(id wireids.ConversationID) {
		visited = append(visited, id)
	})
	if !slices.Equal(visited, []wireids.ConversationID{"main", "dir-1"}) {
		t.Fatalf("VisitTodoConversations(needsUser) = %v, want [main dir-1]", visited)
	}

	todos := []assistantwire.TrayTodo{needsUser, userCheck, explicitOnly}
	analysis := Analyze(todos, now)
	if len(analysis.byConv["dir-1"]) != 2 {
		t.Fatalf("analysis.byConv[dir-1] len = %d, want 2", len(analysis.byConv["dir-1"]))
	}
	if len(analysis.byConv["dir-2"]) != 1 || analysis.byConv["dir-2"][0].ID != "t-explicit" {
		t.Fatalf("analysis.byConv[dir-2] = %+v, want [t-explicit]", analysis.byConv["dir-2"])
	}

	inDir1 := assistantwire.TrayInput{
		Conversation: "dir-1",
		Main:         "main",
		Now:          now,
		Todos:        todos,
	}
	b := newBook(nil, nil, now, false)
	e := b.splitAnalysis(&inDir1, time.UTC, analysis)
	if !slices.Equal(keys(e.needsYou), []string{"task:t-needs"}) {
		t.Fatalf("dir-1 needsYou = %v, want [task:t-needs]", keys(e.needsYou))
	}
	if !slices.Equal(keys(e.verify), []string{"task:t-verify"}) {
		t.Fatalf("dir-1 verify = %v, want [task:t-verify]", keys(e.verify))
	}
	sorted := SortWithAnalysis(inDir1, nil, time.UTC, analysis)
	if sorted.Verify == nil || sorted.Verify.N != 1 || len(sorted.Verify.Rows) != 1 || sorted.Verify.Rows[0].Key != "task:t-verify" {
		t.Fatalf("dir-1 sorted verify = %+v, want 1 row task:t-verify", sorted.Verify)
	}

	inDir2 := assistantwire.TrayInput{
		Conversation: "dir-2",
		Main:         "main",
		Now:          now,
		Todos:        todos,
	}
	sorted2 := SortWithAnalysis(inDir2, nil, time.UTC, analysis)
	if sorted2.Running == nil || len(sorted2.Running.Rows) != 1 || sorted2.Running.Rows[0].Key != "task:t-explicit" {
		t.Fatalf("dir-2 sorted running = %+v, want [task:t-explicit]", sorted2.Running)
	}
	if sorted2.Verify != nil && sorted2.Verify.N != 0 {
		t.Fatalf("dir-2 sorted verify = %+v, want empty", sorted2.Verify)
	}
}

func TestMainTrayExcludeDirectionTasks(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	mainChat := wireids.ConversationID("main-chat")
	dirAlpha := wireids.ConversationID("dir-alpha")
	sideChat := wireids.ConversationID("side-chat")

	dirRunningAgent := proto.Session{
		MachineID: "m1", SessionID: "s-dir-run", State: stateWorking, Status: "running",
		StateSince: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
	}
	dirManualAgent := proto.Session{
		MachineID: "m1", SessionID: "s-dir-manual", State: stateWorking, Status: "running",
		StateSince: now.Add(-3 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
	}
	mainRunningAgent := proto.Session{
		MachineID: "m1", SessionID: "s-main-run", State: stateWorking, Status: "running",
		StateSince: now.Add(-4 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
	}
	standaloneAgent := proto.Session{
		MachineID: "m1", SessionID: "s-standalone", State: stateWorking, Status: "running",
		StateSince: now.Add(-5 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
	}
	sessions := []proto.Session{dirRunningAgent, dirManualAgent, mainRunningAgent, standaloneAgent}

	todos := []assistantwire.TrayTodo{
		{
			ID: "t-main-run", Title: "Main own running task", Origin: string(mainChat),
			CreatedAt: now.Add(-20 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
			Agents: []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s-main-run"}},
		},
		{
			ID: "t-side-run", Title: "Ordinary side chat task", Origin: string(sideChat),
			CreatedAt: now.Add(-18 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
			Brief: &assistantwire.TrayBrief{Goal: "Follow up"},
		},
		{
			// Created from main and attributed to resident direction dir-alpha.
			ID: "t-dir-run", Title: "Direction running task", Origin: string(mainChat),
			DirectionID: dirAlpha, EffectiveDirectionID: dirAlpha,
			CreatedAt: now.Add(-15 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
			Supervision: &assistantwire.TraySupervision{Supervisor: string(dirAlpha)},
			Agents:      []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s-dir-run"}},
		},
		{
			// Manual-origin to-do assigned to dir-alpha with an active Agent; must stay folded so dockAgents never leaks it.
			ID: "t-dir-manual", Title: "Manual direction task", Origin: "",
			DirectionID: dirAlpha, EffectiveDirectionID: dirAlpha,
			CreatedAt: now.Add(-14 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
			Agents: []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s-dir-manual"}},
		},
		{
			ID: "t-dir-parked", Title: "Direction parked task", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-40 * time.Minute), UpdatedAt: now.Add(-10 * time.Minute),
			Supervision: &assistantwire.TraySupervision{Supervisor: string(dirAlpha), State: reviewParked, Parked: &assistantwire.TrayParked{}},
		},
		{
			ID: "t-dir-review", Title: "Direction pending review", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-50 * time.Minute), UpdatedAt: now.Add(-5 * time.Minute),
			Supervision: &assistantwire.TraySupervision{Supervisor: string(dirAlpha), State: reviewPending, UpdatedAt: now.Add(-5 * time.Minute)},
		},
		{
			ID: "t-dir-verify", Title: "Direction user check", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-60 * time.Minute), UpdatedAt: now.Add(-5 * time.Minute),
			Supervision: &assistantwire.TraySupervision{Supervisor: string(dirAlpha), State: reviewUserCheck, UpdatedAt: now.Add(-5 * time.Minute)},
		},
		{
			ID: "t-dir-finished", Title: "Direction finished today", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-2 * time.Hour), UpdatedAt: now.Add(-10 * time.Minute), DoneAt: now.Add(-10 * time.Minute),
		},
		{
			ID: "t-dir-shelved", Title: "Direction shelved task", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-72 * time.Hour), UpdatedAt: now.Add(-72 * time.Hour),
		},
		{
			// Escalated to owner: must remain in Main's needsYou even when ExcludeDirectionTasks is true.
			ID: "t-dir-escalated", Title: "Direction escalated decision", Origin: string(dirAlpha),
			EffectiveDirectionID: dirAlpha,
			CreatedAt:            now.Add(-25 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute),
			Supervision: &assistantwire.TraySupervision{Supervisor: string(dirAlpha), State: reviewNeedsUser, UpdatedAt: now.Add(-2 * time.Minute)},
			Ask:         &assistantwire.TrayAsk{Verdict: "Choose rollout path", Outcome: "decide", AskedAt: now.Add(-2 * time.Minute)},
		},
	}

	mainCards := []assistantwire.TaskCard{{ID: "task:t-dir-run", TodoID: "t-dir-run", At: now.Add(-15 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute)}}
	rowKeys := func(e *assistantwire.ConversationTrayEntry) []string {
		if e == nil {
			return nil
		}
		out := make([]string, len(e.Rows))
		for i, r := range e.Rows {
			out[i] = string(r.Key)
		}
		return out
	}

	// Default (switch OFF): main tray aggregates direction tasks across every bucket.
	offIn := assistantwire.TrayInput{
		Conversation: mainChat, Main: mainChat, Now: now,
		Todos: todos, Sessions: sessions, Cards: mainCards,
	}
	off := Sort(offIn, time.UTC)
	if !slices.Contains(rowKeys(off.Running), "task:t-dir-run") || !slices.Contains(rowKeys(off.Running), "task:t-dir-manual") {
		t.Fatalf("switch off: main running = %v, want direction running tasks included", rowKeys(off.Running))
	}
	if off.Parked.N != 1 || off.Review.N != 1 || off.Verify.N != 1 || len(off.Finished.Rows) != 1 || len(off.Running.Shelved) != 1 {
		t.Fatalf("switch off: unexpected main counts parked=%d review=%d verify=%d finished=%d shelved=%d",
			off.Parked.N, off.Review.N, off.Verify.N, len(off.Finished.Rows), len(off.Running.Shelved))
	}

	// Switch ON: main tray excludes direction tasks from non-Needs-you buckets without leaking folded agents.
	onIn := offIn
	onIn.ExcludeDirectionTasks = true
	on := Sort(onIn, time.UTC)
	gotRun := rowKeys(on.Running)
	for _, excluded := range []string{"task:t-dir-run", "task:t-dir-manual", "agent:m1/s-dir-run", "agent:m1/s-dir-manual"} {
		if slices.Contains(gotRun, excluded) {
			t.Fatalf("switch on: main running unexpectedly kept %q in %v", excluded, gotRun)
		}
	}
	for _, kept := range []string{"task:t-main-run", "task:t-side-run", "agent:m1/s-standalone"} {
		if !slices.Contains(gotRun, kept) {
			t.Fatalf("switch on: main running dropped %q; got %v", kept, gotRun)
		}
	}
	if len(on.Running.Shelved) != 0 {
		t.Fatalf("switch on: main shelved = %+v, want empty", on.Running.Shelved)
	}
	if on.Parked.N != 0 || len(on.Parked.Rows) != 0 {
		t.Fatalf("switch on: main parked = %+v, want empty", on.Parked)
	}
	if on.Review.N != 0 || len(on.Review.Rows) != 0 {
		t.Fatalf("switch on: main review = %+v, want empty", on.Review)
	}
	if on.Verify.N != 0 || len(on.Verify.Rows) != 0 {
		t.Fatalf("switch on: main verify = %+v, want empty", on.Verify)
	}
	if on.Finished.N != 0 || len(on.Finished.Rows) != 0 {
		t.Fatalf("switch on: main finished = %+v, want empty", on.Finished)
	}

	// Escalated needs_user task from the direction stays in Main's needsYou.
	b := newBook(pointers(sessions), nil, now, false)
	splitOn := b.splitAnalysis(&onIn, time.UTC, Analyze(todos, now))
	if !slices.Contains(keys(splitOn.needsYou), "task:t-dir-escalated") {
		t.Fatalf("switch on: main needsYou = %v, want escalated direction task preserved", keys(splitOn.needsYou))
	}

	// Direction conversation itself is completely unaffected when ExcludeDirectionTasks is true.
	dirInOff := assistantwire.TrayInput{Conversation: dirAlpha, Main: mainChat, Now: now, Todos: todos, Sessions: sessions}
	dirInOn := dirInOff
	dirInOn.ExcludeDirectionTasks = true
	dirOff := Sort(dirInOff, time.UTC)
	dirOn := Sort(dirInOn, time.UTC)
	if !slices.Equal(rowKeys(dirOff.Running), rowKeys(dirOn.Running)) || dirOff.Running.N != dirOn.Running.N ||
		dirOff.Parked.N != dirOn.Parked.N || dirOff.Review.N != dirOn.Review.N ||
		dirOff.Verify.N != dirOn.Verify.N || len(dirOff.Finished.Rows) != len(dirOn.Finished.Rows) {
		t.Fatalf("direction tray changed under ExcludeDirectionTasks: off=%+v on=%+v", dirOff, dirOn)
	}
	if !slices.Contains(rowKeys(dirOn.Running), "task:t-dir-run") || dirOn.Parked.N != 1 || dirOn.Review.N != 1 || dirOn.Verify.N != 1 || len(dirOn.Finished.Rows) != 1 {
		t.Fatalf("direction tray lost its own items: %+v", dirOn)
	}
}

func TestStartFailureIgnoresStalePlanErrorOnClosedOrCancelledTodo(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	doneAt := now.Add(-2 * time.Hour)
	plans := map[string]assistantwire.TrayPlan{
		"plan-1": {
			ID:           "plan-1",
			Conversation: "main",
			State:        "started",
			CreatedAt:    now.Add(-3 * time.Hour),
			Tasks: []assistantwire.TrayPlanTask{
				{TodoID: "t-done", Error: "Codex paused on Hooks need review"},
				{TodoID: "t-cancelled", Error: "Codex paused on Hooks need review"},
			},
		},
	}
	doneTodo := &todo{
		ID:        "t-done",
		Title:     "Deploy release",
		Origin:    "main",
		PlanID:    "plan-1",
		DoneAt:    doneAt,
		DoneBy:    "review",
		CreatedAt: now.Add(-3 * time.Hour),
		UpdatedAt: doneAt,
	}
	cancelledTodo := &todo{
		ID:          "t-cancelled",
		Title:       "Cancelled deploy",
		Origin:      "main",
		PlanID:      "plan-1",
		DoneAt:      doneAt,
		CancelledAt: doneAt,
		DoneBy:      "cancelled",
		CreatedAt:   now.Add(-3 * time.Hour),
		UpdatedAt:   doneAt,
	}
	if startFailure(doneTodo, plans) {
		t.Fatal("startFailure returned true for a completed todo with a stale plan task error")
	}
	if startFailure(cancelledTodo, plans) {
		t.Fatal("startFailure returned true for a cancelled todo with a stale plan task error")
	}
	in := assistantwire.TrayInput{
		Conversation: "main",
		Main:         "main",
		Now:          now,
		Todos:        []assistantwire.TrayTodo{*doneTodo, *cancelledTodo},
		Plans:        plans,
	}
	b := newBook(nil, nil, now, false)
	split := b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, now))
	if len(split.needsYou) != 0 {
		t.Fatalf("closed/cancelled todos with stale plan errors leaked into NeedsYou: %v", keys(split.needsYou))
	}
}
