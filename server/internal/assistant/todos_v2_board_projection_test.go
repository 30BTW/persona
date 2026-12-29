//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

func buildTodoBoardProjection(items []listedTodo, directions map[string]string) *assistantwire.TodoBoardProjection {
	items = slices.Clone(items)
	(withKnowledge(&Service{})).populateTodoEffectiveDirections(items, directions)
	facts := make([]projection.Facts, len(items))
	views := make([]assistantwire.TodoSummary, len(items))
	for i, item := range items {
		facts[i] = projection.Facts{ID: item.ID, PartOf: item.PartOf, Quiet: item.Quiet}
		if item.View != nil {
			views[i] = *item.View
		}
	}
	return buildTodoBoardProjectionWithOptions(items, directions, true, projection.Counts(facts, views))
}

func requireBoardStatusGroup(t *testing.T, board *assistantwire.TodoBoardProjection, key assistantwire.TodoBoardSectionKey) assistantwire.TodoBoardStatusGroup {
	t.Helper()
	for _, group := range board.StatusGroups {
		if group.Key == key {
			return group
		}
	}
	t.Fatalf("board is missing %s", key)
	return assistantwire.TodoBoardStatusGroup{}
}

func TestTodosV2BoardProjectionSeparatesStatusFromAttention(t *testing.T) {
	at := time.Now()
	items := []listedTodo{
		{Todo: Todo{ID: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: Todo{ID: "step", PartOf: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: Todo{ID: "todo_od_independent", PartOf: "parent"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: Todo{ID: "quiet", Quiet: true}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}},
		{Todo: Todo{ID: "deferred"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, CanWait: true}},
		{Todo: Todo{ID: "plain", PartOf: "cancelled"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo}},
		{Todo: Todo{ID: "someday"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday, Section: assistantwire.TodoListSectionSomeday}},
		{Todo: Todo{ID: "cancelled", DoneAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone, Reason: assistantwire.TodoReasonCanceled}},
		{Todo: Todo{ID: "fresh-cancellation", DoneAt: &at, CancelledAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionJustFinished, Reason: assistantwire.TodoReasonClosedUnseen}},
		{Todo: Todo{ID: "done", DoneAt: &at}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone}},
		{Todo: Todo{ID: "review", Supervision: &Supervision{State: reviewPending}}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking}},
		{Todo: Todo{ID: "working"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking}},
		{Todo: Todo{ID: "waiting"}, View: &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting}},
	}
	board := buildTodoBoardProjection(items, nil)
	wantCounts := assistantwire.TodoBoardCounts{NeedsYou: 2, CanWait: 1, InProgress: 1, PendingReview: 1, Waiting: 1, Todo: 1, Someday: 1, Done: 1, Cancelled: 2, OpenTotal: 8}
	if got := board.Counts; got != wantCounts {
		t.Errorf("board.counts = %+v, want %+v", got, wantCounts)
	}
	sections := map[wireids.TodoID]assistantwire.TodoBoardSectionKey{}
	for _, group := range board.StatusGroups {
		for _, entry := range group.Entries {
			sections[entry.TodoID] = group.Key
		}
	}
	for id, want := range map[wireids.TodoID]assistantwire.TodoBoardSectionKey{
		"step": "needs_you", "deferred": "can_wait", "plain": "todo",
		"cancelled": "cancelled", "fresh-cancellation": "cancelled", "done": "done", "someday": "someday",
		"review": "pending_review", "working": "in_progress", "waiting": "waiting",
	} {
		if got := sections[id]; got != want {
			t.Errorf("section of %s = %q, want %q", id, got, want)
		}
	}
}

func TestTodosV2BoardProjectionHTTPWithSavedOptOut(t *testing.T) {
	s, _, _ := briefService(t, "Board projection HTTP test")
	setTodosV2Enabled(t, s, false)
	// todo_create takes only a direction_id that names a current direction (#25905).
	setSettings(t, s, func(v *Settings) { v.Leaders = append(v.Leaders, "dir_alpha") })

	// An empty list includes an empty board.
	emptyOff := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
	if emptyOff.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos (empty): %d %s", emptyOff.Code, emptyOff.Body.String())
	}
	var emptyOffMap map[string]json.RawMessage
	if err := json.Unmarshal(emptyOff.Body.Bytes(), &emptyOffMap); err != nil {
		t.Fatalf("decode empty list: %v", err)
	}
	if _, has := emptyOffMap["board"]; !has {
		t.Fatalf("empty list did not include the board: %s", emptyOff.Body)
	}

	// Create a goal with a folded child and a surfaced needs_you child.
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Goal Alpha", "direction_id": "dir_alpha"}); bad {
		t.Fatal(out)
	}
	goal, ok := todoByTitle(s, "Goal Alpha")
	if !ok {
		t.Fatal("missing Goal Alpha")
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Child Quiet", "part_of": goal.ID}); bad {
		t.Fatal(out)
	}
	childQuiet, ok := todoByTitle(s, "Child Quiet")
	if !ok {
		t.Fatal("missing Child Quiet")
	}
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Child Blocked", "part_of": goal.ID}); bad {
		t.Fatal(out)
	}
	childBlocked, ok := todoByTitle(s, "Child Blocked")
	if !ok {
		t.Fatal("missing Child Blocked")
	}

	// Mark childBlocked with a failed start so it surfaces to Needs you.
	s.todos.mu.Lock()
	s.todos.todos[childBlocked.ID].StartError = "agent failed to launch"
	s.todos.mu.Unlock()

	onResp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
	if onResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos on: %d %s", onResp.Code, onResp.Body.String())
	}
	var onPayload struct {
		Board  *assistantwire.TodoBoardProjection `json:"board"`
		Counts assistantwire.TodoCounts           `json:"counts"`
	}
	if err := json.Unmarshal(onResp.Body.Bytes(), &onPayload); err != nil {
		t.Fatalf("decode on payload: %v", err)
	}
	if onPayload.Board == nil {
		t.Fatal("expected non-nil board in GET /api/v1/todos")
	}
	b := onPayload.Board
	// Both the goal and its blocking child surface in Needs you. The list and board totals count their goal once.
	if b.Counts.OpenTotal != 1 || b.Counts.NeedsYou != 1 ||
		b.Counts.OpenTotal != onPayload.Counts.Open || b.Counts.NeedsYou != onPayload.Counts.NeedsYou {
		t.Fatalf("board.counts = %+v, list counts = %+v, want open=1 needs_you=1", b.Counts, onPayload.Counts)
	}
	nyGroup := b.StatusGroups[0]
	if nyGroup.Key != boardSectionNeedsYou || nyGroup.TotalCount != 2 || nyGroup.VisibleCount != 2 {
		t.Fatalf("needs_you group = %+v, want total=2 visible=2", nyGroup)
	}
	var goalEntry *assistantwire.TodoBoardEntry
	var sawSurfacedChild bool
	for i := range nyGroup.Entries {
		if nyGroup.Entries[i].TodoID == wireids.TodoID(goal.ID) {
			goalEntry = &nyGroup.Entries[i]
		}
		if nyGroup.Entries[i].TodoID == wireids.TodoID(childBlocked.ID) {
			sawSurfacedChild = true
		}
	}
	if !sawSurfacedChild || goalEntry == nil {
		t.Fatalf("needs_you entries = %+v, want both %s and %s", nyGroup.Entries, goal.ID, childBlocked.ID)
	}
	if !reflect.DeepEqual(goalEntry.FoldedChildIds, []wireids.TodoID{wireids.TodoID(childQuiet.ID)}) ||
		!reflect.DeepEqual(goalEntry.SurfacedChildIds, []wireids.TodoID{wireids.TodoID(childBlocked.ID)}) ||
		goalEntry.FoldedCount != 1 {
		t.Fatalf("goal entry = %+v", goalEntry)
	}
	todoGroup := requireBoardStatusGroup(t, b, boardSectionTodo)
	if todoGroup.TotalCount != 1 || todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want total=1 visible=0", todoGroup)
	}
	if len(b.DirectionGroups) != 1 || b.DirectionGroups[0].DirectionID != "dir_alpha" || b.DirectionGroups[0].Counts.Total != 3 {
		t.Fatalf("direction_groups = %+v, want [dir_alpha(total=3)]", b.DirectionGroups)
	}
	if len(b.SidebarTree) != 2 {
		t.Fatalf("sidebar_tree = %+v, want 2 visible open nodes", b.SidebarTree)
	}
}

func TestTodosV2RepoGatePromotesBoundOpenPRToWaitingNotDraftOrRef(t *testing.T) {
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	list := []listedTodo{
		{
			Todo: Todo{ID: "open_pr_repo", Title: "Bound open PR", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: repoGateBlockedConflict, TargetCount: 1, BlockingRepo: "org/app",
				BlockingPr: "https://github.com/org/app/pull/12",
				Reason:     "merge_conflicts",
			},
		},
		{
			Todo: Todo{ID: "draft_pr_repo", Title: "Bound draft PR", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: repoGateAwaitingReview, TargetCount: 1, BlockingRepo: "org/app",
				BlockingPr: "https://github.com/org/app/pull/13",
				Reason:     "draft_pr",
			},
		},
		{
			Todo: Todo{ID: "ref_only_repo", Title: "Reference repo", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: repoGateReferenceOnly, ReferenceCount: 1, Reason: "reference_only",
			},
		},
		{
			Todo:     Todo{ID: "bound_placeholder", Title: "Future phase", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{State: repoGateMissingPR, TargetCount: 1, Reason: "missing_pr"},
		},
	}
	facts := make([]projection.Facts, len(list))
	for i, row := range list {
		facts[i] = projectionFacts(row, nil, nil)
	}
	views, waits := projection.ViewsAndWaits(facts, base)

	if views[0].Section != assistantwire.TodoListSectionWaiting || views[0].Reason != assistantwire.TodoReasonPrOpen {
		t.Fatalf("open_pr_repo view = %+v, want waiting/pr_open", views[0])
	}
	if waits[0] == nil || waits[0].Kind != assistantwire.TodoWaitKindPrMerge ||
		!reflect.DeepEqual(waits[0].PrBlockers, []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerConflicts}) {
		t.Fatalf("open_pr_repo wait = %+v, want pr_merge with conflicts", waits[0])
	}
	if views[1].Section != assistantwire.TodoListSectionTodo || waits[1] != nil {
		t.Fatalf("draft_pr_repo unexpectedly promoted: view=%+v wait=%+v", views[1], waits[1])
	}
	if views[2].Section != assistantwire.TodoListSectionTodo || waits[2] != nil {
		t.Fatalf("ref_only_repo unexpectedly promoted: view=%+v wait=%+v", views[2], waits[2])
	}
	if views[3].Section != assistantwire.TodoListSectionTodo || waits[3] != nil {
		t.Fatalf("bound placeholder unexpectedly promoted: view=%+v wait=%+v", views[3], waits[3])
	}

	// Fallback classifyBoardSection (View == nil) orders open-PR repo_gate items ahead of unstarted items.
	secOpen, subOpen := classifyBoardSection(list[0])
	secDraft, subDraft := classifyBoardSection(list[1])
	if secOpen != boardSectionWaiting || subOpen != 0 {
		t.Fatalf("classifyBoardSection(open_pr_repo) = (%q, %d), want (%q, 0)", secOpen, subOpen, boardSectionWaiting)
	}
	if secDraft != boardSectionTodo || subDraft != 0 {
		t.Fatalf("classifyBoardSection(draft_pr_repo) = (%q, %d), want (%q, 0)", secDraft, subDraft, boardSectionTodo)
	}
}

// An accepted delivery the owner has not opened is finished work (#20161): the board files it under Done, so the
// Needs you group holds exactly what its count says, and a decision that does wait on the owner stays there.
func TestTodosV2BoardFilesUnseenDeliveriesUnderDone(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	recent, old, askedAt := now.Add(-time.Hour), now.Add(-48*time.Hour), now.Add(-time.Minute)
	canWait := false
	display := func(id string, row db.TodoStateRow) *assistantwire.TodoDisplayState {
		t.Helper()
		d, err := statestore.ReadDisplay(row, id, now)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	accepted := &projection.Supervision{Supervisor: "conv_main", State: reviewAccepted}
	facts := []projection.Facts{
		{ID: "todo_recent", CreatedAt: recent, UpdatedAt: recent, DoneAt: &recent, DoneBy: db.DoneByReview,
			Supervision: accepted, Canonical: display("todo_recent", db.TodoStateRow{Legacy: db.TodoStateLegacy{DoneAt: &recent, DoneBy: db.DoneByReview}})},
		{ID: "todo_old", CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview,
			Supervision: accepted, Canonical: display("todo_old", db.TodoStateRow{Legacy: db.TodoStateLegacy{DoneAt: &old, DoneBy: db.DoneByReview}})},
		{ID: "todo_decision", CreatedAt: old, UpdatedAt: askedAt,
			Supervision: &projection.Supervision{State: reviewNeedsUser},
			Ask:         &projection.Ask{AskedAt: askedAt, Outcome: acceptance.OutcomeDecide, Question: "Which date works?", Verdict: "Confirm the workshop date"},
			Canonical: display("todo_decision", db.TodoStateRow{State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner",
				AskID: projection.DecisionAskID(askedAt), CanWait: &canWait}})},
	}
	for _, f := range facts[:2] {
		if f.Canonical.Lifecycle != "delivered" {
			t.Fatalf("%s: lifecycle = %q, want delivered (accepted, never seen)", f.ID, f.Canonical.Lifecycle)
		}
	}
	items := make([]listedTodo, len(facts))
	views := make([]assistantwire.TodoSummary, len(facts))
	projection.VisitRows(facts, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
		views[i] = v
		items[i] = listedTodo{Todo: Todo{ID: facts[i].ID, CreatedAt: facts[i].CreatedAt}, View: &views[i], stateSection: section}
	})
	if views[0].Section != assistantwire.TodoListSectionJustFinished || views[1].Section != assistantwire.TodoListSectionDone {
		t.Fatalf("deliveries = %+v / %+v, want just_finished in the first day, then done", views[0], views[1])
	}
	board := buildTodoBoardProjectionWithOptions(items, nil, true, projection.Counts(facts, views))
	needsYou, done := requireBoardStatusGroup(t, board, boardSectionNeedsYou), requireBoardStatusGroup(t, board, boardSectionDone)
	if needsYou.TotalCount != 1 || len(needsYou.Entries) != 1 || needsYou.Entries[0].TodoID != "todo_decision" || board.Counts.NeedsYou != 1 {
		t.Fatalf("needs_you group = %+v with count %d, want only todo_decision in both", needsYou, board.Counts.NeedsYou)
	}
	if done.TotalCount != 2 || board.Counts.Done != 2 {
		t.Fatalf("done group = %+v with count %d, want both deliveries", done, board.Counts.Done)
	}
}

func TestTodoProjectionGateAndBlockersGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	const url = "https://github.com/example/app/pull/42"
	gate := &assistantwire.RepoGate{State: repoGateBlockedCI, TargetCount: 1, BlockingRepo: "example/app", BlockingPr: url}
	blocker := assistantwire.TodoActiveBlocker{TargetRef: "todo_base", TargetTitle: "Prerequisite", TargetStatus: assistantwire.TodoBlockerTargetStatusOpen}
	rows := []listedTodo{
		{Todo: Todo{ID: "todo_b", CreatedAt: now}, RepoGate: gate, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
		{Todo: Todo{ID: "todo_a", CreatedAt: now}, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
		{Todo: Todo{ID: "todo_closed", CreatedAt: now, DoneAt: &now}, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
	}
	facts := make([]projection.Facts, len(rows))
	for index, row := range rows {
		facts[index] = projectionFacts(row, nil, time.UTC)
		applyTodoProjectionSettings(&facts[index], Settings{TodosV2: new(false)})
	}
	views, waits := projection.ViewsAndWaits(facts, now)
	wantGate := &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindPrMerge, WaitingOn: "PR #42", URL: url,
		PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerChecksFailing}}
	if views[0].Reason != assistantwire.TodoReasonPrOpen || !reflect.DeepEqual(waits[0], wantGate) {
		t.Fatalf("gate did not lead the idle row: %+v, %+v", views[0], waits[0])
	}
	wantShared := []assistantwire.TodoSharedBlocker{{Key: "todo:todo_base", Kind: assistantwire.TodoSharedBlockerKindTodo,
		Label: "Prerequisite", TargetTodoID: "todo_base", TargetStatus: assistantwire.TodoBlockerTargetStatusOpen,
		TodoIds: []wireids.TodoID{"todo_a", "todo_b"}, Count: 2}}
	if got := projection.SharedBlockers(facts, views); !reflect.DeepEqual(got, wantShared) {
		t.Fatalf("shared blockers = %+v, want %+v", got, wantShared)
	}
}

func TestTodoProjectionExternalActivityGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	created := now.Add(-time.Hour)
	row := listedTodo{Todo: Todo{ID: "todo_work", CreatedAt: created, UpdatedAt: created, Quiet: true,
		ExternalRun: &assistantwire.TodoExternalRun{Source: "workflow", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusWaiting, UpdatedAt: now}}}
	facts := projectionFacts(row, nil, time.UTC)
	applyTodoProjectionSettings(&facts, Settings{TodosV2: new(false)})
	for _, canonical := range []*assistantwire.TodoDisplayState{nil, {Section: "todo", Lifecycle: "open", ExecutionState: "idle"}} {
		facts.Canonical = canonical
		view := projection.View(facts, now)
		if view.Section != assistantwire.TodoListSectionNeedsYou || view.Reason != assistantwire.TodoReasonAgentAsks || !view.Since.Equal(now) || len(view.Asks) != 0 {
			t.Fatalf("external question with state %+v: %+v", canonical, view)
		}
		if got := projection.Counts([]projection.Facts{facts}, []assistantwire.TodoSummary{view}); got.Open != 1 || got.NeedsYou != 0 {
			t.Fatalf("quiet external question: %+v", got)
		}
		if got := todoTriageFromProjectionView(row, view, nil); !got.Last.Equal(now) || got.Rule != ruleAgentAsks {
			t.Fatalf("projected activity: %+v", got)
		}
	}
	if last := triageLastActivity(row, nil, time.Time{}, false); !last.Equal(created) {
		t.Fatalf("local activity included external run: %v", last)
	}
}

func TestTodoProjectionReviewVerdictGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	accepted := now.Add(-time.Hour)
	ledger := &Supervision{State: reviewAccepted, Reviews: []TaskReview{{At: accepted, Verdict: reviewAccepted}}}
	row := Todo{ID: "todo_reopened", CreatedAt: accepted, UpdatedAt: now, ReopenedAt: &now, Supervision: ledger}
	if got := snapshotDoneRule(row, nil, nil, nil, now, time.UTC); got != ruleAccepted {
		t.Fatalf("reopened acceptance: %s", got)
	}
	ledger.Reviews = append(ledger.Reviews, TaskReview{At: now, Verdict: reviewRework})
	if got := snapshotDoneRule(row, nil, nil, nil, now, time.UTC); got != ruleRest {
		t.Fatalf("newer rework verdict: %s", got)
	}
}
