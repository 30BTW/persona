//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func cardPlan(t *testing.T, s *Service, at time.Time, state string, tasks ...PlanTask) *TaskPlan {
	t.Helper()
	p := &TaskPlan{ID: "plan_card", Conversation: "card_chat", CreatedAt: at, UpdatedAt: at, State: state, Tasks: tasks}
	if err := s.savePlan(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTaskCardsKeepPlanningSlotThroughProgressAndAcceptance(t *testing.T) {
	s, hub := newTaskService(t)
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	plan := cardPlan(t, s, at, planOpen, PlanTask{Title: "Improve search"})
	items := []assistantwire.FeedItem{{ID: "first", Kind: feedPlan, Ref: plan.ID, At: at}}
	cards, err := s.taskCards(t.Context(), items, map[string]*TaskPlan{plan.ID: plan})
	if err != nil || len(cards) != 1 || cards[0].State != "not_started" || cards[0].Index == nil || *cards[0].Index != 0 {
		t.Fatalf("planned: %+v, %v", cards, err)
	}
	id := cards[0].ID
	plan.Tasks[0].TodoID, plan.State, plan.UpdatedAt = "todo_card", planStarted, at.Add(time.Minute)
	if err := s.savePlan(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	todo := Todo{ID: "todo_card", Origin: plan.Conversation, PlanID: plan.ID, CreatedAt: at.Add(time.Minute), UpdatedAt: at.Add(time.Minute), Agents: []TodoAgent{{MachineID: "box", SessionID: "session_card"}}, Supervision: &Supervision{Progress: &TaskProgress{Kind: "progress", Step: 2, Steps: 4, At: at.Add(2 * time.Minute)}}}
	putTodo(s, todo)
	hub.mu.Lock()
	hub.sessions["box"] = []proto.Session{{SessionID: "session_card", State: proto.StateWorking, UpdatedAt: at.Add(time.Minute)}}
	hub.mu.Unlock()
	items = append(items, assistantwire.FeedItem{ID: "started", Kind: feedTask, Ref: todo.ID, At: at.Add(time.Minute)}, assistantwire.FeedItem{ID: "progress", Kind: feedReport, Ref: todo.ID, At: at.Add(2 * time.Minute)})
	if cards, err = s.taskCards(t.Context(), items, map[string]*TaskPlan{plan.ID: plan}); err != nil || len(cards) != 1 || cards[0].ID != id || cards[0].State != "working" || !cards[0].At.Equal(at) || cards[0].ReportID != "progress" {
		t.Fatalf("working: %+v, %v", cards, err)
	}
	done := at.Add(3 * time.Minute)
	todo.DoneAt, todo.DoneBy, todo.Supervision.State, todo.Audience, todo.OwnerRequested = &done, db.DoneByReview, todobook.ReviewAccepted, db.AudienceHuman, true
	putTodo(s, todo)
	items = append(items, assistantwire.FeedItem{ID: "accepted", Kind: feedReceipt, Ref: todo.ID, At: done})
	plan.Tasks[0].Error, plan.Tasks[0].ErrorCode = "stale launch error", "launcher_missing"
	plans := map[string]*TaskPlan{plan.ID: plan}
	if cards, err = s.taskCards(t.Context(), items, plans); err != nil || len(cards) != 1 || cards[0].ID != id || cards[0].State != "accepted" || cards[0].ReceiptID != "accepted" || !cards[0].At.Equal(at) || cards[0].Audience != assistantwire.TaskAudienceHuman || !cards[0].OwnerRequested || plans[plan.ID].Tasks[0].Error != "" || plans[plan.ID].Tasks[0].ErrorCode != "" {
		t.Fatalf("accepted: cards=%+v plan=%+v err=%v", cards, plans[plan.ID], err)
	}
	// A review-only since page has no plan event, but keeps the original slot and anchor.
	if cards, err = s.taskCards(t.Context(), []assistantwire.FeedItem{{ID: "review", Kind: feedReview, Ref: todo.ID, At: done}}, nil); err != nil || len(cards) != 1 || cards[0].ID != id || cards[0].PlanID != plan.ID || !cards[0].At.Equal(at) || cards[0].Audience != assistantwire.TaskAudienceHuman || !cards[0].OwnerRequested {
		t.Fatalf("since: %+v, %v", cards, err)
	}
}

func TestTaskCardsDeduplicateEventsAndRetainLatestEvidence(t *testing.T) {
	s, _ := newTaskService(t)
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	plan := cardPlan(t, s, at, planStarted, PlanTask{Title: "Search", TodoID: "one"}, PlanTask{Title: "Index", TodoID: "two"})
	putTodo(s, Todo{ID: "one", PlanID: plan.ID, CreatedAt: at})
	putTodo(s, Todo{ID: "two", PlanID: plan.ID, CreatedAt: at})
	items := []assistantwire.FeedItem{{ID: "p2", Kind: feedPlan, Ref: plan.ID, At: at.Add(time.Hour)}, {ID: "p1", Kind: feedPlan, Ref: plan.ID, At: at}, {ID: "r_new", Kind: feedReceipt, Ref: "one", At: at.Add(3 * time.Minute)},
		{ID: "r_old", Kind: feedReceipt, Ref: "one", At: at.Add(time.Minute)}, {ID: "report", Kind: feedReport, Ref: "one", At: at.Add(2 * time.Minute)}, {ID: "message", Kind: feedMessage, Ref: "one", At: at.Add(time.Hour)}}
	if cards, err := s.taskCards(t.Context(), items, map[string]*TaskPlan{plan.ID: plan}); err != nil || len(cards) != 2 || cards[0].ID == cards[1].ID || cards[0].ReceiptID != "r_new" || cards[0].ReportID != "report" || !cards[0].At.Equal(at) || !cards[1].At.Equal(at) {
		t.Fatalf("deduplicated: %+v, %v", cards, err)
	}
}

func TestTaskCardsDoNotCallCancellationAcceptanceOrDeleteOnEmptyPage(t *testing.T) {
	s, _ := newTaskService(t)
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, state string
		todo        Todo
	}{
		{"cancelled", "cancelled", Todo{DoneAt: &at, DoneBy: db.DoneByCancelled, Supervision: &Supervision{State: todobook.ReviewAccepted}}},
		{"auto done", "done", Todo{DoneAt: &at, DoneBy: db.DoneByAuto, Audience: db.AudienceHuman, OwnerRequested: true}},
		{"reopened", "not_started", Todo{Supervision: &Supervision{State: todobook.ReviewAccepted}}},
		{"start failed", "failed", Todo{DoneAt: &at, StartError: "Launcher unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.todo.ID, tc.todo.CreatedAt = "standalone", at
			putTodo(s, tc.todo)
			if cards, err := s.taskCards(t.Context(), []assistantwire.FeedItem{{Kind: feedReceipt, Ref: "standalone", ID: "receipt", At: at}}, nil); err != nil || len(cards) != 1 || cards[0].ID != "todo:standalone" || cards[0].State != tc.state || cards[0].Audience != assistantwire.ParseTaskAudience(tc.todo.Audience) || cards[0].OwnerRequested != tc.todo.OwnerRequested {
				t.Fatalf("%+v, %v", cards, err)
			}
		})
	}
	if cards, err := s.taskCards(t.Context(), nil, nil); err != nil || cards == nil || len(cards) != 0 {
		t.Fatalf("empty upsert page: %+v, %v", cards, err)
	}
}

func feedCardsHTTP(t *testing.T, s *Service, conv string) ([]assistantwire.FeedItem, []TaskCard) {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/conversations/"+conv+"/feed", nil))
	var out struct {
		Items []assistantwire.FeedItem `json:"items"`
		Cards []TaskCard               `json:"task_cards"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	return out.Items, out.Cards
}

func TestFeedHTTPAddsTaskCardsWithoutReplacingAuditItems(t *testing.T) {
	s, _ := newTaskService(t)
	plan := cardPlan(t, s, time.Now().UTC().Truncate(time.Microsecond), planOpen, PlanTask{Title: "Improve search"})
	keepFeed(t, s, plan.Conversation, feedPlan, plan.ID, nil, plan.CreatedAt)
	if items, cards := feedCardsHTTP(t, s, plan.Conversation); len(items) != 1 || len(cards) != 1 || items[0].Kind != feedPlan {
		t.Fatalf("items=%+v cards=%+v", items, cards)
	}
}

func TestTaskCardsReuseOnlyCurrentPlan(t *testing.T) {
	s, _ := newTaskService(t)
	at := time.Now().UTC()
	old, current := &TaskPlan{ID: "old", State: planStarted, CreatedAt: at, Tasks: []PlanTask{{TodoID: "reused"}}}, &TaskPlan{ID: "current", State: planStarted, CreatedAt: at, Tasks: []PlanTask{{TodoID: "reused"}}}
	putTodo(s, Todo{ID: "reused", PlanID: current.ID, CreatedAt: at})
	if cards, err := s.taskCards(t.Context(), []assistantwire.FeedItem{{Kind: feedPlan, Ref: old.ID}, {Kind: feedPlan, Ref: current.ID}}, map[string]*TaskPlan{old.ID: old, current.ID: current}); err != nil || len(cards) != 1 || cards[0].PlanID != current.ID {
		t.Fatalf("reused task appeared twice: %+v, %v", cards, err)
	}
}

func TestTaskCardsReadEachMachineOnceAndKeepFailuresUnknown(t *testing.T) {
	s, hub := newTaskService(t)
	at := time.Now().UTC()
	putTodo(s, Todo{ID: "one", CreatedAt: at, Agents: []TodoAgent{{MachineID: "box", SessionID: "one"}}})
	putTodo(s, Todo{ID: "two", CreatedAt: at, Agents: []TodoAgent{{MachineID: "box", SessionID: "two"}}})
	hub.mu.Lock()
	hub.sessions["box"], hub.calls = []proto.Session{{SessionID: "one", State: proto.StateWorking}, {SessionID: "two", State: proto.StateNeedsYou}}, nil
	hub.mu.Unlock()
	items := []assistantwire.FeedItem{{Kind: feedTask, Ref: "one"}, {Kind: feedTask, Ref: "two"}}
	if cards, err := s.taskCards(t.Context(), items, nil); err != nil || len(cards) != 2 {
		t.Fatalf("projection: %+v, %v", cards, err)
	}
	hub.mu.Lock()
	reads := len(slices.DeleteFunc(slices.Clone(hub.calls), func(c DeviceCall) bool { return c.Method != DeviceSessionsList }))
	hub.sessionsFail["box"], hub.events = 1, nil
	hub.mu.Unlock()
	if cards, err := s.taskCards(t.Context(), items, nil); reads != 1 || err == nil || cards != nil {
		t.Fatalf("reads=%d unreachable=%+v err=%v", reads, cards, err)
	}
	timedOut, parentErr := false, error(nil)
	hub.beforeNodeCall(DeviceSessionsList, func(ctx context.Context, _ DeviceCall) error {
		<-ctx.Done()
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return ctx.Err()
	})
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.broadcastFeedItem(parent, "card_chat", assistantwire.FeedItem{ID: "live_timeout", Kind: feedTask, Ref: "one", At: at})
		parentErr = parent.Err()
	})
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	s.broadcastFeedItem(context.Background(), "card_chat", assistantwire.FeedItem{ID: "live_cold", Kind: feedTask, Ref: "one", At: at})
	hub.mu.Lock()
	emitted := len(slices.DeleteFunc(slices.Clone(hub.events), func(e string) bool { return e != string(assistantwire.FeedItemChanged) }))
	hub.mu.Unlock()
	if !timedOut || parentErr != nil || s.todosLoaded() || emitted != 2 {
		t.Fatalf("broadcastFeedItem guards: timedOut=%v parentErr=%v loaded=%v emitted=%d", timedOut, parentErr, s.todosLoaded(), emitted)
	}
}

func TestFeedTaskCardReadFailurePreservesOriginalEvents(t *testing.T) {
	s, hub := newTaskService(t)
	putTodo(s, Todo{ID: "one", CreatedAt: time.Now().UTC(), Agents: []TodoAgent{{MachineID: "box", SessionID: "one"}}})
	keepFeed(t, s, "card_chat", feedTask, "one", nil, time.Now().UTC())
	hub.mu.Lock()
	hub.sessionsFail["box"] = 1
	hub.mu.Unlock()
	if items, cards := feedCardsHTTP(t, s, "card_chat"); len(items) != 1 || cards != nil {
		t.Fatalf("a projection failure must retain the audit feed: items=%+v cards=%+v", items, cards)
	}
}
