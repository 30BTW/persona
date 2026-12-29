package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type feishuAsyncStore struct {
	*passActiveStore
	mu          sync.Mutex
	briefRows   map[string]db.TaskBriefRow
	briefLinks  map[string]db.TaskBriefTodoRow
	todoSpaces  []db.TodoSpaceRow
	todoThreads map[string]db.TodoThread
}

func newFeishuAsyncStore() *feishuAsyncStore {
	return &feishuAsyncStore{
		passActiveStore: &passActiveStore{larkGrantStore: newLarkGrantStore()},
		briefRows:       map[string]db.TaskBriefRow{},
		briefLinks:      map[string]db.TaskBriefTodoRow{},
		todoThreads:     map[string]db.TodoThread{},
	}
}

func (s *feishuAsyncStore) ListTaskBriefs(context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]db.TaskBriefRow, 0, len(s.briefRows))
	for _, r := range s.briefRows {
		rows = append(rows, r)
	}
	links := make([]db.TaskBriefTodoRow, 0, len(s.briefLinks))
	for _, l := range s.briefLinks {
		links = append(links, l)
	}
	return rows, links, nil
}

func (s *feishuAsyncStore) CreateTaskBrief(_ context.Context, r db.TaskBriefRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.briefRows[r.ID]; exists {
		return false, nil
	}
	s.briefRows[r.ID] = r
	return true, nil
}

func (s *feishuAsyncStore) PutTaskBriefState(_ context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.briefRows[id]
	if !ok {
		return false, nil
	}
	r.State, r.UpdatedAt = slices.Clone(state), at
	s.briefRows[id] = r
	return true, nil
}

func (s *feishuAsyncStore) LinkTaskBriefTodo(_ context.Context, l db.TaskBriefTodoRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.briefLinks[l.TodoID] = l
	return true, nil
}

func (s *feishuAsyncStore) UnlinkTaskBriefTodo(_ context.Context, todoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.briefLinks, todoID)
	return nil
}

func (s *feishuAsyncStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.todoSpaces), nil
}

func (s *feishuAsyncStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]db.TodoThread, len(s.todoThreads))
	for k, v := range s.todoThreads {
		out[k] = v
	}
	return out, nil
}

type recordedFeishuPost struct {
	ReplyTo  string
	UUID     string
	Card     string
	Fallback string
}

type feishuAsyncHub struct {
	*larkGrantHub
	mu          sync.Mutex
	quietPush   bool
	reportsOn   bool
	holdP1      bool
	itemsBySess map[string][]proto.Item
	postRecords []recordedFeishuPost
	notifies    []assistant.NotifyRequest
	postHook    func(p map[string]any) error
}

func newFeishuAsyncHub() *feishuAsyncHub {
	return &feishuAsyncHub{
		larkGrantHub: newLarkGrantHub(),
		quietPush:    true,
		reportsOn:    true,
		holdP1:       true,
		itemsBySess:  map[string][]proto.Item{},
	}
}

func (h *feishuAsyncHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	quiet := h.quietPush
	h.mu.Unlock()
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		QuietPush: quiet,
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *feishuAsyncHub) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	if call.Method == w.DeviceSessionItems {
		var args map[string]any
		_ = json.Unmarshal(call.Params, &args)
		sid, _ := args["session_id"].(string)
		h.mu.Lock()
		items, ok := h.itemsBySess[sid]
		h.mu.Unlock()
		if ok {
			return json.Marshal(map[string]any{"items": items, "history": "hist_" + sid})
		}
	}
	return h.larkGrantHub.DeviceCall(ctx, call)
}

func (h *feishuAsyncHub) AppCall(ctx context.Context, call w.AppCall) (json.RawMessage, error) {
	if call.AppID == w.AppFeishu {
		switch call.Method {
		case w.FeishuStatusGet:
			h.mu.Lock()
			reports := h.reportsOn
			h.mu.Unlock()
			return json.Marshal(w.FeishuStatus{
				Ready:     true,
				Enabled:   true,
				Owner:     "ou_owner",
				PublicURL: "https://hub.example.test",
				PairedAt:  time.Unix(100, 0),
				Features:  w.FeishuFeatures{Main: true, Reports: reports, Cards: true, Agents: true},
			})
		case w.FeishuPost:
			var p map[string]any
			_ = json.Unmarshal(call.Params, &p)
			h.mu.Lock()
			hook := h.postHook
			h.mu.Unlock()
			if hook != nil {
				if err := hook(p); err != nil {
					return nil, err
				}
			}
			replyTo, _ := p["reply_to"].(string)
			uuid, _ := p["uuid"].(string)
			card, _ := p["card"].(string)
			fallback, _ := p["fallback"].(string)
			h.mu.Lock()
			h.postRecords = append(h.postRecords, recordedFeishuPost{
				ReplyTo: replyTo, UUID: uuid, Card: card, Fallback: fallback,
			})
			mid := fmt.Sprintf("om_posted_%d", len(h.postRecords))
			h.mu.Unlock()
			return json.Marshal(map[string]any{"message_id": mid})
		}
	}
	return h.larkGrantHub.AppCall(ctx, call)
}

func (h *feishuAsyncHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notifies = append(h.notifies, req)
	held := h.holdP1 && req.Notification.Level == w.LevelP1
	return assistant.NotifyResult{OK: true, Held: held}, nil
}

func (h *feishuAsyncHub) recordedPosts() []recordedFeishuPost {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.postRecords)
}

func (h *feishuAsyncHub) recordedNotifies() []assistant.NotifyRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.notifies)
}

type feishuAsyncDevs struct {
	*devices.Devices
	hub *feishuAsyncHub
}

func (feishuAsyncDevs) Has(id string) bool         { return id == "box" || id == "server" }
func (feishuAsyncDevs) Canonical(id string) string { return id }
func (feishuAsyncDevs) Summary(id string) (devices.Summary, bool) {
	if id != "box" && id != "server" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (feishuAsyncDevs) Shown(id string) (devices.Shown, bool) {
	if id != "box" && id != "server" {
		return devices.Shown{}, false
	}
	return devices.Shown{Listed: true}, true
}
func (feishuAsyncDevs) List() []devices.Summary {
	return []devices.Summary{
		{ID: "box", Name: "box", Online: true, Reachable: true},
		{ID: "server", Name: "server", Online: true, Reachable: true},
	}
}
func (d feishuAsyncDevs) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.larkGrantHub.mu.Lock()
	defer d.hub.larkGrantHub.mu.Unlock()
	return slices.Clone(d.hub.sessions[id]), true
}
func (d feishuAsyncDevs) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, c := range list {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (d feishuAsyncDevs) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func seedFeishuAsyncTask(
	t *testing.T,
	store *feishuAsyncStore,
	todoID, title string,
	briefRec briefs.BriefRecord,
	planID string,
	linkedAt time.Time,
) {
	t.Helper()
	ctx := t.Context()
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID:        todoID,
		Title:     title,
		Origin:    "m1",
		PlanID:    planID,
		ItemType:  db.ItemTypeTask,
		CreatedAt: linkedAt.Add(-time.Minute),
		UpdatedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, todoID, "box", "agent01", title, "/code/app", "codex", "", "", "", linkedAt); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: "m1",
		State:      "pending_review",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	briefRec.ID = "brief_" + todoID
	briefRec.CreatedAt = linkedAt.Add(-time.Minute)
	briefRec.Goal = title
	rawBrief, err := json.Marshal(briefRec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskBrief(ctx, db.TaskBriefRow{
		ID: briefRec.ID, Brief: rawBrief, State: json.RawMessage(`{}`), CreatedAt: briefRec.CreatedAt, UpdatedAt: briefRec.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{
		TodoID: todoID, BriefID: briefRec.ID, LinkedAt: briefRec.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
}

func newFeishuAsyncService(t *testing.T, store *feishuAsyncStore, hub *feishuAsyncHub) *assistant.Service {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the lark module is not in this build")
	}
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":          "m1",
		"machine_id":    "server",
		"tasks_kernel":  true,
		"delivery_gate": "off",
	}); err != nil {
		t.Fatal(err)
	}
	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Devices: feishuAsyncDevs{Devices: devices.New(devices.Options{}), hub: hub},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return svc
}

func TestFeishuOriginRecordedOnTaskPlanAndExclusions(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name      string
		item      proto.Item
		wantBy    string
		wantCh    string
		wantMsgID string
	}{
		{
			name: "feishu DM records channel and message id",
			item: proto.Item{
				ID: "u1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				ClientMsgID: channel.ClientMsgID(channel.Feishu, "om_plan_dm_1"),
				Text: prompts.RenderBotMessage(prompts.BotMessage{
					Persona: true, Language: "English", Text: "Please check why jobs stalled",
				}),
			},
			wantBy: briefs.ByOwner, wantCh: channel.Feishu, wantMsgID: "om_plan_dm_1",
		},
		{
			name: "app UUID keeps channel empty",
			item: proto.Item{
				ID: "u2", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				ClientMsgID: "550e8400-e29b-41d4-a716-446655440000",
				Text:        "Please check why jobs stalled",
			},
			wantBy: briefs.ByOwner, wantCh: "", wantMsgID: "",
		},
		{
			name: "feishu group topic keeps DM channel empty",
			item: proto.Item{
				ID: "u3", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				ClientMsgID: channel.ClientMsgID(channel.Feishu, "om_plan_topic_1"),
				Text: prompts.RenderBotMessage(prompts.BotMessage{
					Persona: true, Topic: true, Language: "English", Text: "Check group alert",
				}),
			},
			wantBy: briefs.ByOwner, wantCh: "", wantMsgID: "",
		},
		{
			name: "scheduled patrol records routine with no channel",
			item: proto.Item{
				ID: "u4", Seq: 1, TS: now, Role: "user", Kind: proto.KindText,
				Text:   "Run morning patrol",
				Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning patrol"},
			},
			wantBy: briefs.ByRoutine, wantCh: "", wantMsgID: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFeishuAsyncStore()
			hub := newFeishuAsyncHub()
			hub.itemsBySess["m1"] = []proto.Item{tc.item}
			svc := newFeishuAsyncService(t, store, hub)

			args, err := json.Marshal(map[string]any{
				"title": "Check job health",
				"tasks": []map[string]any{
					{
						"role":        "worker",
						"title":       "Inspect worker logs",
						"goal":        "Identify the root cause of the job stall.",
						"prompt":      "Inspect worker logs and report root cause.",
						"machine":     "box",
						"cwd":         "/code/app",
						"readonly":    true,
						"started_why": "Scheduled check",
						"done_when":   []string{"Root cause identified"},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			res := svc.Tool(t.Context(), assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: "m1", Arguments: args,
			})
			if res.IsError {
				t.Fatalf("task_plan failed: %+v", res)
			}
			plans, err := store.TaskPlans(t.Context(), "m1")
			if err != nil || len(plans) != 1 {
				t.Fatalf("plans = %d (%v), want 1", len(plans), err)
			}
			var tasks []struct {
				Brief *briefs.TaskBrief `json:"brief"`
			}
			if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].Brief == nil {
				t.Fatalf("unmarshal plan tasks: %v (%s)", err, string(plans[0].Tasks))
			}
			b := tasks[0].Brief
			if b.StartedBy != tc.wantBy {
				t.Fatalf("StartedBy = %q, want %q", b.StartedBy, tc.wantBy)
			}
			var gotCh, gotMsg string
			if b.Request != nil {
				gotCh, gotMsg = b.Request.Channel, b.Request.ChannelMessageID
			}
			if gotCh != tc.wantCh || gotMsg != tc.wantMsgID {
				t.Fatalf("BriefRequest origin = (%q, %q), want (%q, %q)", gotCh, gotMsg, tc.wantCh, tc.wantMsgID)
			}
		})
	}
}

func TestFeishuOriginLowDistractionUserCheckAndBareAccepted(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("user_check delivers to Feishu DM while App origin stays quiet", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		seedFeishuAsyncTask(t, store, "todo_feishu_uc", "Investigate API error", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Investigate API error", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_orig_uc",
			},
		}, "", now)
		seedFeishuAsyncTask(t, store, "todo_app_uc", "App initiated check", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request:   &briefs.BriefRequest{Text: "App initiated check", At: now, Conversation: "m1"},
		}, "", now)
		svc := newFeishuAsyncService(t, store, hub)

		review := func(todoID, note string) {
			raw, _ := json.Marshal(map[string]any{
				"todo_id": todoID, "verdict": "accepted", "user_check": true, "note": note,
			})
			res := svc.Tool(t.Context(), assistant.ToolCall{
				Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
			})
			if res.IsError {
				t.Fatalf("task_review(%s) failed: %+v", todoID, res)
			}
		}

		review("todo_feishu_uc", "Root cause: expired upstream cert on node-b. Renewed and verified.")
		review("todo_app_uc", "App task summary that should remain cardless under low_distraction.")

		posts := hub.recordedPosts()
		if len(posts) != 1 {
			t.Fatalf("feishu posts = %d, want 1 (only Feishu-origin task); got %+v", len(posts), posts)
		}
		if posts[0].ReplyTo != "om_orig_uc" {
			t.Fatalf("reply_to = %q, want om_orig_uc", posts[0].ReplyTo)
		}
		if !strings.Contains(posts[0].Card, "expired upstream cert on node-b") {
			t.Fatalf("verification card missing review note detail: %s", posts[0].Card)
		}
		if posts[0].UUID == "" {
			t.Fatal("expected deterministic idempotency uuid on verification card")
		}
	})

	t.Run("bare accepted keeps phone P1 held while delivering Feishu conclusion card", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		seedFeishuAsyncTask(t, store, "todo_feishu_acc", "Fix memory leak", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Fix memory leak", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_orig_acc",
			},
		}, "", now)
		seedFeishuAsyncTask(t, store, "todo_app_acc", "App memory leak", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request:   &briefs.BriefRequest{Text: "App memory leak", At: now, Conversation: "m1"},
		}, "", now)
		svc := newFeishuAsyncService(t, store, hub)

		for _, tc := range []struct {
			id, note string
		}{
			{"todo_feishu_acc", "Leak patched\nClosed dangling timer in worker loop and verified RSS flat."},
			{"todo_app_acc", "App leak patched\nDetails stay off chat under low_distraction."},
		} {
			raw, _ := json.Marshal(map[string]any{
				"todo_id": tc.id, "verdict": "accepted", "note": tc.note,
			})
			res := svc.Tool(t.Context(), assistant.ToolCall{
				Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
			})
			if res.IsError {
				t.Fatalf("task_review(%s) failed: %+v", tc.id, res)
			}
		}

		// Both tasks still send P1 to hub (which holds them under low_distraction — phone stays quiet).
		notifies := hub.recordedNotifies()
		if len(notifies) != 2 {
			t.Fatalf("phone notifies = %d, want 2 (both P1 held)", len(notifies))
		}
		for _, n := range notifies {
			if n.Notification.Level != w.LevelP1 {
				t.Fatalf("phone push level = %q, want P1 (must never escalate to P0)", n.Notification.Level)
			}
		}

		// Only the Feishu-origin task delivers its conclusion card to Feishu, threaded under om_orig_acc.
		posts := hub.recordedPosts()
		if len(posts) != 1 {
			t.Fatalf("feishu posts = %d, want 1; got %+v", len(posts), posts)
		}
		if posts[0].ReplyTo != "om_orig_acc" {
			t.Fatalf("reply_to = %q, want om_orig_acc", posts[0].ReplyTo)
		}
		if !strings.Contains(posts[0].Card, "Closed dangling timer in worker loop") {
			t.Fatalf("conclusion card missing detail body: %s", posts[0].Card)
		}
	})
}

func TestFeishuOriginReadonlyOwnerDeliveryBackPush(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	setupReadonly := func(t *testing.T, todoID string, req *briefs.BriefRequest, mainItems []proto.Item) (*assistant.Service, *feishuAsyncHub) {
		t.Helper()
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		planID := "plan_" + todoID
		tasksJSON, err := json.Marshal([]map[string]any{{
			"title":          "Analyze queue backlog",
			"prompt":         "Read logs and summarize the root cause.",
			"readonly":       true,
			"user_requested": true,
			"todo_id":        todoID,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTaskPlan(t.Context(), db.TaskPlanRow{
			ID: planID, Conversation: "m1", State: "started",
			Tasks: tasksJSON, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		seedFeishuAsyncTask(t, store, todoID, "Analyze queue backlog", briefs.BriefRecord{
			StartedBy: briefs.ByOwner, Request: req,
		}, planID, now.Add(-time.Minute))

		// Agent finished its turn before Main's supervision reply.
		hub.itemsBySess["agent01"] = []proto.Item{
			{ID: "a_in", Seq: 1, TS: now.Add(-30 * time.Second), Role: "user", Kind: proto.KindText, Text: "Analyze queue backlog"},
			{ID: "a_out", Seq: 2, TS: now.Add(-20 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Found pool starvation on shard 3."},
			{ID: "a_end", Seq: 3, TS: now.Add(-19 * time.Second), Kind: "turn_duration"},
		}
		hub.itemsBySess["m1"] = mainItems
		svc := newFeishuAsyncService(t, store, hub)
		return svc, hub
	}

	t.Run("feishu read-only ownerDelivery via visible reply pushes answer to Feishu with zero phone push", func(t *testing.T) {
		mainItems := []proto.Item{
			{ID: "m_in", Seq: 1, TS: now.Add(-10 * time.Second), Role: "user", Kind: proto.KindText, Text: "What caused the backlog?"},
			{ID: "m_out", Seq: 2, TS: now.Add(-5 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Root cause: connection pool starvation on shard 3 after burst retries."},
			{ID: "m_end", Seq: 3, TS: now.Add(-4 * time.Second), Kind: "turn_duration"},
		}
		svc, hub := setupReadonly(t, "todo_ro_reply", &briefs.BriefRequest{
			Text: "What caused the backlog?", At: now, Conversation: "m1",
			Channel: channel.Feishu, ChannelMessageID: "om_ro_reply",
		}, mainItems)

		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_ro_reply", "verdict": "accepted", "note": "Delivered answer",
		})
		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		})
		if res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		if got := len(hub.recordedNotifies()); got != 0 {
			t.Fatalf("phone notifies = %d, want 0", got)
		}
		posts := hub.recordedPosts()
		if len(posts) != 1 {
			t.Fatalf("feishu posts = %d, want 1; got %+v", len(posts), posts)
		}
		if posts[0].ReplyTo != "om_ro_reply" || !strings.HasPrefix(posts[0].UUID, "or:") {
			t.Fatalf("unexpected post routing/key: %+v", posts[0])
		}
		if !strings.Contains(posts[0].Card, "connection pool starvation on shard 3") {
			t.Fatalf("read-only result card missing assistant reply text: %s", posts[0].Card)
		}
	})

	t.Run("feishu read-only ownerDelivery via notice pushes note to Feishu", func(t *testing.T) {
		// Open supervision round (no closed reply yet): ownerDelivery commits a feedNotice.
		mainItems := []proto.Item{
			{
				ID: "m_sup", Seq: 1, TS: now.Add(-5 * time.Second), Role: "user", Kind: proto.KindText,
				Text:   "Task update",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "m1"},
			},
		}
		svc, hub := setupReadonly(t, "todo_ro_notice", &briefs.BriefRequest{
			Text: "Check p99", At: now, Conversation: "m1",
			Channel: channel.Feishu, ChannelMessageID: "om_ro_notice",
		}, mainItems)

		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_ro_notice", "verdict": "accepted",
			"reason": "Query finished",
			"note":   "p99 latency dropped from 420ms to 190ms after cache warm-up.",
		})
		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		})
		if res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		if got := len(hub.recordedNotifies()); got != 0 {
			t.Fatalf("phone notifies = %d, want 0", got)
		}
		posts := hub.recordedPosts()
		if len(posts) != 1 || posts[0].ReplyTo != "om_ro_notice" {
			t.Fatalf("feishu posts = %+v, want 1 post replying to om_ro_notice", posts)
		}
		if !strings.Contains(posts[0].Card, "p99 latency dropped from 420ms to 190ms") {
			t.Fatalf("notice result card missing detail note: %s", posts[0].Card)
		}
	})

	t.Run("app-origin read-only ownerDelivery sends zero Feishu posts", func(t *testing.T) {
		mainItems := []proto.Item{
			{ID: "m_in", Seq: 1, TS: now.Add(-10 * time.Second), Role: "user", Kind: proto.KindText, Text: "Check p99"},
			{ID: "m_out", Seq: 2, TS: now.Add(-5 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "All good."},
			{ID: "m_end", Seq: 3, TS: now.Add(-4 * time.Second), Kind: "turn_duration"},
		}
		svc, hub := setupReadonly(t, "todo_ro_app", &briefs.BriefRequest{
			Text: "Check p99", At: now, Conversation: "m1",
		}, mainItems)
		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_ro_app", "verdict": "accepted", "note": "All good.",
		})
		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		})
		if res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		if got := len(hub.recordedPosts()); got != 0 {
			t.Fatalf("app-origin read-only task posted %d Feishu cards, want 0", got)
		}
	})
}

func TestFeishuOriginSafetyBoundaries(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("reports switch off blocks Feishu-origin cards", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		hub.reportsOn = false
		seedFeishuAsyncTask(t, store, "todo_reports_off", "Check reports off", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Check", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_off",
			},
		}, "", now)
		svc := newFeishuAsyncService(t, store, hub)
		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_reports_off", "verdict": "accepted", "user_check": true, "note": "Done",
		})
		if res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		}); res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		if got := len(hub.recordedPosts()); got != 0 {
			t.Fatalf("posts = %d with Reports=false, want 0", got)
		}
	})

	t.Run("deleted source message safely falls back to direct DM without dropping card", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		var attempted []string
		hub.postHook = func(p map[string]any) error {
			rt, _ := p["reply_to"].(string)
			attempted = append(attempted, rt)
			if rt == "om_deleted_parent" {
				return &botcard.APIError{Op: "reply", Code: 230011, Msg: "message withdrawn"}
			}
			return nil
		}
		seedFeishuAsyncTask(t, store, "todo_fallback", "Fallback check", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Fallback check", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_deleted_parent",
			},
		}, "", now)
		svc := newFeishuAsyncService(t, store, hub)
		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_fallback", "verdict": "accepted", "user_check": true, "note": "Fallback succeeded.",
		})
		if res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		}); res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		if len(attempted) != 2 || attempted[0] != "om_deleted_parent" || attempted[1] != "" {
			t.Fatalf("reply_to attempts = %v, want [om_deleted_parent, \"\"]", attempted)
		}
		posts := hub.recordedPosts()
		if len(posts) != 1 || posts[0].ReplyTo != "" {
			t.Fatalf("expected 1 direct-DM fallback post, got %+v", posts)
		}
	})

	t.Run("redacting space omits sensitive title and conclusion prose from card and fallback", func(t *testing.T) {
		store := newFeishuAsyncStore()
		store.todoSpaces = []db.TodoSpaceRow{{TodoID: "todo_health", Space: "health"}}
		hub := newFeishuAsyncHub()
		seedFeishuAsyncTask(t, store, "todo_health", "Lab blood panel review", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Review my lab panel", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_health_1",
			},
		}, "", now)
		svc := newFeishuAsyncService(t, store, hub)
		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_health", "verdict": "accepted", "user_check": true,
			"note": "Sensitive LDL cholesterol value 240 mg/dL requires follow-up.",
		})
		if res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		}); res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		posts := hub.recordedPosts()
		if len(posts) != 1 || posts[0].ReplyTo != "om_health_1" {
			t.Fatalf("expected 1 redacted post replying to om_health_1, got %+v", posts)
		}
		combined := posts[0].Card + "\n" + posts[0].Fallback
		for _, secret := range []string{"Lab blood panel", "cholesterol", "240 mg/dL"} {
			if strings.Contains(combined, secret) {
				t.Fatalf("redacted card leaked %q:\ncard=%s\nfallback=%s", secret, posts[0].Card, posts[0].Fallback)
			}
		}
		if !strings.Contains(posts[0].Card, "https://hub.example.test/todos/todo_health") {
			t.Fatalf("redacted card should still include safe task link: %s", posts[0].Card)
		}
	})

	t.Run("non-terminal, withdraw, external supervision, and group-thread tasks send zero Feishu posts", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()

		seedFeishuAsyncTask(t, store, "todo_rework", "Rework case", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Rework case", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_rw",
			},
		}, "", now)
		seedFeishuAsyncTask(t, store, "todo_park", "Park case", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Park case", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_pk",
			},
		}, "", now)
		seedFeishuAsyncTask(t, store, "todo_withdraw", "Withdraw case", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Withdraw case", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_wd",
			},
		}, "", now)
		if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
			TodoID: "todo_withdraw", Supervisor: "m1", State: "needs_user",
			Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		seedFeishuAsyncTask(t, store, "todo_ext_sup", "External supervision case", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: briefs.ExternalSupervisionPrefix + " sync status", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_ext",
			},
		}, "", now)
		seedFeishuAsyncTask(t, store, "todo_group_thread", "Group thread case", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Group thread task", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_grp",
			},
		}, "", now)
		store.todoThreads["todo_group_thread"] = db.TodoThread{
			Channel: channel.Feishu, ChatID: "oc_group_1", ThreadID: "omt_1",
		}

		svc := newFeishuAsyncService(t, store, hub)
		callReview := func(args map[string]any) {
			raw, _ := json.Marshal(args)
			res := svc.Tool(t.Context(), assistant.ToolCall{
				Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
			})
			if res.IsError {
				t.Fatalf("task_review(%v) failed: %+v", args["todo_id"], res)
			}
		}

		callReview(map[string]any{"todo_id": "todo_rework", "verdict": "rework", "note": "Need more tests"})
		callReview(map[string]any{
			"todo_id": "todo_park", "verdict": "parked",
			"reason":     "Waiting for external vendor reply",
			"waiting_on": "someone_else",
			"until":      now.Add(2 * time.Hour).Format(time.RFC3339),
			"evidence": map[string]any{
				"kind": "person_reply", "next_actor": "external",
				"target": "vendor-support", "wake": "Vendor replies with root cause",
				"contact": map[string]any{
					"channel": "email", "url": "https://example.test/tickets/1",
					"sender": "owner", "sent_at": now.Add(-time.Minute).Format(time.RFC3339),
					"request": "Please share root cause", "status": "sent",
				},
			},
		})
		callReview(map[string]any{
			"todo_id": "todo_withdraw", "verdict": "accepted", "withdraw_needs_user": true, "note": "Resolved without owner",
		})
		callReview(map[string]any{
			"todo_id": "todo_ext_sup", "verdict": "accepted", "user_check": true, "note": "External check done",
		})
		callReview(map[string]any{
			"todo_id": "todo_group_thread", "verdict": "accepted", "user_check": true, "note": "Group thread done",
		})

		if posts := hub.recordedPosts(); len(posts) != 0 {
			t.Fatalf("excluded/non-terminal cases produced %d Feishu posts, want 0: %+v", len(posts), posts)
		}
	})

	t.Run("transient initial send failure retries once under low_distraction with same uuid and reply_to", func(t *testing.T) {
		store := newFeishuAsyncStore()
		hub := newFeishuAsyncHub()
		var mu sync.Mutex
		attempts := 0
		var seenUUIDs []string
		hub.postHook = func(p map[string]any) error {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			if u, _ := p["uuid"].(string); u != "" {
				seenUUIDs = append(seenUUIDs, u)
			}
			if attempts == 1 {
				return errors.New("temporary 503 unavailable")
			}
			return nil
		}
		seedFeishuAsyncTask(t, store, "todo_retry_feishu", "Retry Feishu delivery", briefs.BriefRecord{
			StartedBy: briefs.ByOwner,
			Request: &briefs.BriefRequest{
				Text: "Retry Feishu delivery", At: now, Conversation: "m1",
				Channel: channel.Feishu, ChannelMessageID: "om_retry_orig",
			},
		}, "", now)
		if !larkhost.InBuild(moduleswitch.Set{}) {
			t.Skip("the lark module is not in this build")
		}
		if err := store.PutSetting(t.Context(), "assistant", map[string]any{
			"main": "m1", "machine_id": "server", "tasks_kernel": true, "delivery_gate": "off",
		}); err != nil {
			t.Fatal(err)
		}
		svc := newService(assistant.Options{
			Hub:         hub,
			Store:       func() assistant.Store { return store },
			Devices:     feishuAsyncDevs{Devices: devices.New(devices.Options{}), hub: hub},
			TaskTimings: testTaskTimings{AcceptTick: 25 * time.Millisecond},
			Logf:        safeTestLogf(t),
		})
		t.Cleanup(svc.Close)

		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_retry_feishu", "verdict": "accepted", "user_check": true, "note": "Retry note body.",
		})
		if res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "task_review", MachineID: "server", SessionID: "m1", Arguments: raw,
		}); res.IsError {
			t.Fatalf("task_review failed: %+v", res)
		}
		stop, stopped, _ := startBusHubRun(t, svc, helloHub(t))
		defer func() {
			stop()
			waitChan(t, "manager stop", 8*time.Second, stopped)
		}()
		waitUntil(t, "retried Feishu delivery", func() bool { return len(hub.recordedPosts()) == 1 })
		posts := hub.recordedPosts()
		if posts[0].ReplyTo != "om_retry_orig" {
			t.Fatalf("retried reply_to = %q, want om_retry_orig", posts[0].ReplyTo)
		}
		mu.Lock()
		uuids := slices.Clone(seenUUIDs)
		mu.Unlock()
		if len(uuids) < 2 || uuids[0] == "" || uuids[0] != uuids[1] {
			t.Fatalf("retry must reuse the exact idempotency uuid, got %v", uuids)
		}
	})
}
