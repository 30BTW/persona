package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type overrunBriefStore struct {
	*setupTestStore
	briefRows []db.TaskBriefRow
	briefLink []db.TaskBriefTodoRow
}

var _ records.BriefStore = (*overrunBriefStore)(nil)

func newOverrunBriefStore() *overrunBriefStore {
	return &overrunBriefStore{setupTestStore: newSetupTestStore()}
}

func (s *overrunBriefStore) ListTaskBriefs(context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]db.TaskBriefRow, len(s.briefRows))
	for i, r := range s.briefRows {
		r.Brief = slices.Clone(r.Brief)
		r.State = slices.Clone(r.State)
		rows[i] = r
	}
	return rows, slices.Clone(s.briefLink), nil
}

func (s *overrunBriefStore) CreateTaskBrief(_ context.Context, r db.TaskBriefRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cur := range s.briefRows {
		if cur.ID == r.ID {
			return false, nil
		}
	}
	r.Brief = slices.Clone(r.Brief)
	r.State = slices.Clone(r.State)
	s.briefRows = append(s.briefRows, r)
	return true, nil
}

func (s *overrunBriefStore) PutTaskBriefState(_ context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.briefRows {
		if s.briefRows[i].ID == id {
			s.briefRows[i].State = slices.Clone(state)
			s.briefRows[i].UpdatedAt = at
			return true, nil
		}
	}
	return false, nil
}

func (s *overrunBriefStore) LinkTaskBriefTodo(_ context.Context, l db.TaskBriefTodoRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cur := range s.briefLink {
		if cur.TodoID == l.TodoID {
			return false, nil
		}
	}
	s.briefLink = append(s.briefLink, l)
	return true, nil
}

func (s *overrunBriefStore) UnlinkTaskBriefTodo(_ context.Context, todoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.briefLink = slices.DeleteFunc(s.briefLink, func(l db.TaskBriefTodoRow) bool { return l.TodoID == todoID })
	return nil
}

func (s *overrunBriefStore) briefState(id string) briefs.BriefState {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.briefRows {
		if r.ID == id {
			var st briefs.BriefState
			_ = json.Unmarshal(r.State, &st)
			return st
		}
	}
	return briefs.BriefState{}
}

func seedActiveEstimatedTask(t *testing.T, st *overrunBriefStore, hub *backlogHub, todoID string, started, now time.Time, expect int, source, state, mode string) {
	t.Helper()
	st.seedSetting("assistant", map[string]any{
		"machine_id":            "server",
		"main":                  "main",
		"auto_supervision_mode": mode,
	})
	st.todos = append(st.todos, db.TodoRow{
		ID:        todoID,
		Title:     "Active task " + todoID,
		ItemType:  db.ItemTypeTask,
		Origin:    "main",
		CreatedAt: started,
		UpdatedAt: started,
	})
	sessionID := "worker_" + todoID
	st.agents = append(st.agents, db.TodoAgentRow{
		TodoID:    todoID,
		MachineID: "server",
		SessionID: sessionID,
		LinkedAt:  started,
	})
	sup := db.TodoSupervisionRow{
		TodoID:        todoID,
		Supervisor:    "main",
		State:         state,
		DoneWhen:      []string{"Tests pass"},
		ExpectMinutes: expect,
		UpdatedAt:     started,
	}
	if state == "user_check" {
		raw, _ := json.Marshal([]map[string]any{{"at": started, "verdict": "accepted", "user_check": true}})
		sup.Reviews = raw
	}
	st.supervision = append(st.supervision, sup)
	rec, err := json.Marshal(briefs.BriefRecord{
		ID:             "brief_" + todoID,
		CreatedAt:      started,
		StartedBy:      briefs.ByOwner,
		Conversation:   "main",
		Goal:           "Complete active work",
		DoneWhen:       []string{"Tests pass"},
		ExpectMinutes:  expect,
		EstimateSource: source,
	})
	if err != nil {
		t.Fatal(err)
	}
	stateRaw, err := json.Marshal(briefs.BriefState{
		Log: []briefs.BriefEvent{{
			At:             started,
			Kind:           briefs.EventDispatch,
			Todo:           todoID,
			Source:         "task_plan",
			PlanID:         "plan_" + todoID,
			RoundID:        "plan_" + todoID + "/" + todoID,
			ExpectMinutes:  expect,
			EstimateSource: source,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.briefRows = append(st.briefRows, db.TaskBriefRow{
		ID:        "brief_" + todoID,
		Brief:     rec,
		State:     stateRaw,
		CreatedAt: started,
		UpdatedAt: started,
	})
	st.briefLink = append(st.briefLink, db.TaskBriefTodoRow{
		TodoID:   todoID,
		BriefID:  "brief_" + todoID,
		LinkedAt: started,
	})
	// Active worker whose session is continuously moving (UpdatedAt == now) so stalled/no_progress never fire.
	hub.sessions = append(hub.sessions,
		proto.Session{SessionID: "main", MachineID: "server", Assistant: true, Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
		proto.Session{SessionID: sessionID, MachineID: "server", StartedByPersona: true, Agent: "claude", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
	)
}

func runSupervisePass(t *testing.T, hub *backlogHub, st assistant.Store, fn func(*assistant.Service)) {
	t.Helper()
	restore := assistant.SetSuperviseTimings(time.Millisecond, time.Millisecond, time.Millisecond)
	defer restore()
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()
	synctest.Wait()
	<-time.After(5 * time.Millisecond)
	synctest.Wait()
	if fn != nil {
		fn(svc)
		<-time.After(5 * time.Millisecond)
		synctest.Wait()
	}
	cancel()
	synctest.Wait()
	<-done
	svc.Close()
}

func countEstimateDueSends(hub *backlogHub, todoID string) int {
	n := 0
	for _, s := range hub.snapshotSends() {
		if strings.Contains(s.Text, todoID) && strings.Contains(s.Text, "signal=estimate_due") {
			n++
		}
	}
	return n
}

func TestAutomaticEstimateOverrunCheckpointEndToEnd(t *testing.T) {
	t.Run("learned short task stays quiet before 2h floor and wakes once at 2h", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC()
			// Active 5m learned task running 90m (18x estimate, still under 2h floor): must stay silent (#21126).
			stQuiet := newOverrunBriefStore()
			hubQuiet := &backlogHub{}
			seedActiveEstimatedTask(t, stQuiet, hubQuiet, "todo_short_quiet", now.Add(-90*time.Minute), now, 5, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubQuiet, stQuiet, nil)
			if got := countEstimateDueSends(hubQuiet, "todo_short_quiet"); got != 0 {
				t.Fatalf("short learned task woke before 2h floor: sends=%d", got)
			}

			// Active 5m learned task at 2h01m: wakes once, persists EventEstimateDue, and does not repeat across restart.
			stDue := newOverrunBriefStore()
			hubDue := &backlogHub{}
			seedActiveEstimatedTask(t, stDue, hubDue, "todo_short_due", now.Add(-121*time.Minute), now, 5, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubDue, stDue, nil)
			if got := countEstimateDueSends(hubDue, "todo_short_due"); got != 1 {
				t.Fatalf("short learned task at 2h floor sends=%d, want 1", got)
			}
			var toldCount int
			for _, ev := range stDue.briefState("brief_todo_short_due").Log {
				if ev.Kind == briefs.EventEstimateDue {
					toldCount++
				}
			}
			if toldCount != 1 {
				t.Fatalf("persisted estimate_due events=%d, want 1", toldCount)
			}
			// Restart against the same durable store must not re-send.
			runSupervisePass(t, hubDue, stDue, nil)
			if got := countEstimateDueSends(hubDue, "todo_short_due"); got != 1 {
				t.Fatalf("restarted manager duplicated estimate_due: sends=%d", got)
			}
		})
	})

	t.Run("learned 46m task wakes at 3x (138m) well before 24h overdue floor", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC()
			// At 125m (>2h floor, <138m 3x): still silent.
			stBefore := newOverrunBriefStore()
			hubBefore := &backlogHub{}
			seedActiveEstimatedTask(t, stBefore, hubBefore, "todo_46m_before", now.Add(-125*time.Minute), now, 46, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubBefore, stBefore, nil)
			if got := countEstimateDueSends(hubBefore, "todo_46m_before"); got != 0 {
				t.Fatalf("46m learned task woke before 3x (138m): sends=%d", got)
			}

			// At 139m (>=138m 3x, far below 24h): wakes once with estimate_due (not overdue).
			stAt := newOverrunBriefStore()
			hubAt := &backlogHub{}
			seedActiveEstimatedTask(t, stAt, hubAt, "todo_46m_at", now.Add(-139*time.Minute), now, 46, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubAt, stAt, nil)
			if got := countEstimateDueSends(hubAt, "todo_46m_at"); got != 1 {
				t.Fatalf("46m learned task at 3x sends=%d, want 1", got)
			}
			for _, ev := range stAt.briefState("brief_todo_46m_at").Log {
				if ev.Kind == briefs.EventOverdue {
					t.Fatalf("overdue mark written prematurely at 139m: %+v", ev)
				}
			}
		})
	})

	t.Run("system_default 60m stays silent at 1x, wakes at 3x, and task_scope extends into explicit override", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC()
			// At 70m (>1x 60m, <3x 180m): silent.
			st1x := newOverrunBriefStore()
			hub1x := &backlogHub{}
			seedActiveEstimatedTask(t, st1x, hub1x, "todo_def_1x", now.Add(-70*time.Minute), now, 60, briefs.EstimateSystemDefault, "", "all")
			runSupervisePass(t, hub1x, st1x, nil)
			if got := countEstimateDueSends(hub1x, "todo_def_1x"); got != 0 {
				t.Fatalf("system_default woke at 70m: sends=%d", got)
			}

			// At 181m (>=3x 180m): wakes once.
			st3x := newOverrunBriefStore()
			hub3x := &backlogHub{}
			seedActiveEstimatedTask(t, st3x, hub3x, "todo_def_3x", now.Add(-181*time.Minute), now, 60, briefs.EstimateSystemDefault, "", "all")
			runSupervisePass(t, hub3x, st3x, func(svc *assistant.Service) {
				if got := countEstimateDueSends(hub3x, "todo_def_3x"); got != 1 {
					t.Fatalf("system_default at 3x sends=%d, want 1", got)
				}
				// Criteria-only task_scope does not re-arm estimate_due.
				argsCriteria, _ := json.Marshal(map[string]any{
					"todo_id":   "todo_def_3x",
					"change":    "clarify test requirement",
					"why":       "supervisor refined criteria",
					"done_when": []string{"Tests pass", "Race clean"},
				})
				res := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_scope", Arguments: argsCriteria, MachineID: "server", SessionID: "main"})
				if res.IsError {
					t.Fatalf("criteria-only task_scope failed: %+v", res)
				}
			})
			// Restart after criteria-only scope: still told, no second wake.
			runSupervisePass(t, hub3x, st3x, func(svc *assistant.Service) {
				if got := countEstimateDueSends(hub3x, "todo_def_3x"); got != 1 {
					t.Fatalf("criteria-only task_scope re-armed estimate_due: sends=%d", got)
				}
				// Extending expect_minutes via task_scope resets the estimate clock to explicit override.
				argsExtend, _ := json.Marshal(map[string]any{
					"todo_id":        "todo_def_3x",
					"change":         "allow 45 more minutes",
					"why":            "multi-file refactor in progress",
					"expect_minutes": 45,
				})
				res := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_scope", Arguments: argsExtend, MachineID: "server", SessionID: "main"})
				if res.IsError {
					t.Fatalf("estimate extension task_scope failed: %+v", res)
				}
			})
			// Immediately after extending by 45m, no second wake yet.
			if got := countEstimateDueSends(hub3x, "todo_def_3x"); got != 1 {
				t.Fatalf("extended estimate fired immediately: sends=%d", got)
			}
			// Advance 46m past the explicit override: fires once more at 1x.
			<-time.After(46 * time.Minute)
			nowAfter := time.Now().UTC()
			hub3x.mu.Lock()
			for i := range hub3x.sessions {
				hub3x.sessions[i].UpdatedAt = nowAfter
			}
			hub3x.mu.Unlock()
			runSupervisePass(t, hub3x, st3x, nil)
			if got := countEstimateDueSends(hub3x, "todo_def_3x"); got != 2 {
				t.Fatalf("explicit override after task_scope did not wake at 1x: sends=%d, want 2", got)
			}
		})
	})

	t.Run("explicit override still wakes at 1x", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC()
			st := newOverrunBriefStore()
			hub := &backlogHub{}
			seedActiveEstimatedTask(t, st, hub, "todo_override", now.Add(-31*time.Minute), now, 30, briefs.EstimateOverride, "", "all")
			runSupervisePass(t, hub, st, nil)
			if got := countEstimateDueSends(hub, "todo_override"); got != 1 {
				t.Fatalf("explicit override at 1x sends=%d, want 1", got)
			}
		})
	})

	t.Run("large automatic estimate caps at 24h ClockMin", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC()
			// 600m learned estimate: 3x would be 30h, capped to 24h (ClockMin).
			stBefore := newOverrunBriefStore()
			hubBefore := &backlogHub{}
			seedActiveEstimatedTask(t, stBefore, hubBefore, "todo_cap_before", now.Add(-23*time.Hour-55*time.Minute), now, 600, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubBefore, stBefore, nil)
			if got := countEstimateDueSends(hubBefore, "todo_cap_before"); got != 0 {
				t.Fatalf("600m learned task woke before 24h cap: sends=%d", got)
			}

			stAt := newOverrunBriefStore()
			hubAt := &backlogHub{}
			seedActiveEstimatedTask(t, stAt, hubAt, "todo_cap_at", now.Add(-24*time.Hour-time.Minute), now, 600, briefs.EstimateLearned, "", "all")
			runSupervisePass(t, hubAt, stAt, nil)
			if got := countEstimateDueSends(hubAt, "todo_cap_at"); got != 1 {
				t.Fatalf("600m learned task at 24h cap sends=%d, want 1", got)
			}
		})
	})

	t.Run("pending_review, user_check, and outcomes/off modes suppress automatic overrun checkpoint", func(t *testing.T) {
		for _, tc := range []struct {
			name, state, mode string
		}{
			{"pending_review", "pending_review", "all"},
			{"user_check", "user_check", "all"},
			{"outcomes mode", "", "outcomes"},
			{"off mode", "", "off"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					now := time.Now().UTC()
					st := newOverrunBriefStore()
					hub := &backlogHub{}
					seedActiveEstimatedTask(t, st, hub, "todo_suppressed", now.Add(-150*time.Minute), now, 46, briefs.EstimateLearned, tc.state, tc.mode)
					runSupervisePass(t, hub, st, nil)
					if got := countEstimateDueSends(hub, "todo_suppressed"); got != 0 {
						t.Fatalf("%s did not suppress automatic overrun checkpoint: sends=%d", tc.name, got)
					}
				})
			})
		}
	})
}
