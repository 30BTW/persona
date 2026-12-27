package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type recentWorkerTestStore struct {
	*dispositionTestStore
}

func newRecentWorkerTestStore() *recentWorkerTestStore {
	return &recentWorkerTestStore{dispositionTestStore: newDispositionTestStore()}
}

func (s *recentWorkerTestStore) FailTodo(_ context.Context, id, reason string, at time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	row.DoneAt, row.StartError, row.UpdatedAt = &at, reason, at
	s.todos[id] = row
	return &row, nil
}

type recentWorkerHub struct {
	*resumeFakeHub
	startedCh chan struct{}
}

func (h *recentWorkerHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionStart {
		res, err := h.resumeFakeHub.DeviceCall(ctx, p)
		if h.startedCh != nil {
			select {
			case h.startedCh <- struct{}{}:
			default:
			}
		}
		if err != nil {
			return res, err
		}
		var out map[string]any
		if json.Unmarshal(res, &out) == nil && out["session_id"] == "" {
			out["session_id"] = "fresh0001"
			return json.Marshal(out)
		}
		return res, nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

func (s *recentWorkerTestStore) FeedConversations(_ context.Context, refs, kinds []string) (map[string][]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]string, len(refs))
	for _, f := range s.feed {
		if !slices.Contains(refs, f.Ref) {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, f.Kind) {
			continue
		}
		if f.Conversation != "" && !slices.Contains(out[f.Ref], f.Conversation) {
			out[f.Ref] = append(out[f.Ref], f.Conversation)
		}
	}
	return out, nil
}

type recentWorkerTodoView struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	PartOf      string     `json:"part_of"`
	DoneAt      *time.Time `json:"done_at"`
	Supervision *struct {
		Supervisor string   `json:"supervisor"`
		State      string   `json:"state"`
		DoneWhen   []string `json:"done_when"`
		Reviews    []struct {
			At            time.Time `json:"at"`
			OwnerResponse string    `json:"owner_response"`
			HoldReleased  bool      `json:"hold_released"`
		} `json:"reviews"`
	} `json:"supervision"`
	Agents []struct {
		MachineID  string     `json:"machine_id"`
		SessionID  string     `json:"session_id"`
		ReleasedAt *time.Time `json:"released_at"`
	} `json:"agents"`
}

func readRecentWorkerTodo(t *testing.T, s *assistant.Service, id string) recentWorkerTodoView {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []recentWorkerTodoView `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	for _, td := range resp.Todos {
		if td.ID == id {
			return td
		}
	}
	t.Fatalf("todo %s not found in %s", id, body)
	return recentWorkerTodoView{}
}

func allRecentWorkerTodos(t *testing.T, s *assistant.Service) []recentWorkerTodoView {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []recentWorkerTodoView `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, body)
	}
	return resp.Todos
}

func parseParentPreview(t *testing.T, out string) (string, []assistantwire.ParentPreview) {
	t.Helper()
	header, raw, ok := strings.Cut(out, "\n")
	if !ok {
		t.Fatalf("preview receipt missing JSON payload: %q", out)
	}
	var rows []assistantwire.ParentPreview
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("parse preview JSON: %v (%s)", err, raw)
	}
	return header, rows
}

type acceptedWorkerFixture struct {
	svc     *assistant.Service
	hub     *recentWorkerHub
	store   *recentWorkerTestStore
	rootID  string
	priorID string
	worker  proto.Session
}

// setupAcceptedIdleWorker creates a realistic lead workflow using synthetic IDs:
// a matter root to-do, an accepted to-do under that root whose worker ran with an explicit
// launcher/profile and model in /code/dashboard, and the worker now live & idle.
func setupAcceptedIdleWorker(t *testing.T, policy string) acceptedWorkerFixture {
	t.Helper()
	fh := &recentWorkerHub{resumeFakeHub: newResumeFakeHub(), startedCh: make(chan struct{}, 4)}
	st := newRecentWorkerTestStore()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "main0001",
		"leaders":              []string{"lead0001", "lead0002"},
		"orchestration_policy": policy,
	}); err != nil {
		t.Fatal(err)
	}
	// Configure an explicit profile tier matching the worker's launcher and model.
	if err := st.PutSetting(t.Context(), "model_profiles", map[string]any{
		"profiles": []map[string]any{{
			"id":   "work",
			"name": "Work",
			"tiers": map[string]any{
				"dev-pro": map[string]any{
					"launcher": "claude-pro",
					"model":    "claude-opus-4-6",
				},
				"codex-other": map[string]any{
					"launcher": "codex-pro",
					"model":    "gpt-5.4",
				},
				"review-ro": map[string]any{
					"readonly": true,
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "model_profiles.state", map[string]any{"active": "work"}); err != nil {
		t.Fatal(err)
	}
	fh.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"},
		proto.Session{SessionID: "lead0002", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"},
	)
	reqModel := "claude-opus-4-6"
	worker := proto.Session{
		SessionID:        "wrk00001",
		MachineID:        "box",
		Agent:            "claude",
		Launcher:         "claude-pro",
		Model:            "claude-opus-4-6",
		RequestedModel:   &reqModel,
		Status:           proto.StatusIdle,
		State:            proto.StateIdle,
		PaneID:           "%1",
		Cwd:              "/code/dashboard",
		WorkspaceCwd:     "/code/dashboard",
		PermissionMode:   proto.ModeBypass,
		StartedByPersona: true,
		Capabilities:     &proto.SessionCapabilities{Send: true},
	}
	fh.setSessions("box", worker)

	svc := newService(assistant.Options{Hub: fh, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	// Create matter root to-do under lead0001.
	rootOut, err := runToolJSON(t, svc, "lead0001", "todo_create", map[string]any{"title": "Metrics dashboard initiative"})
	if err != nil {
		t.Fatalf("create root todo: %v (%s)", err, rootOut)
	}
	todos := allRecentWorkerTodos(t, svc)
	if len(todos) != 1 {
		t.Fatalf("expected 1 root todo, got %d", len(todos))
	}
	rootID := todos[0].ID

	// Put wrk00001 on the initial task under rootID, then accept that task via real task_review.
	res, err := runToolJSON(t, svc, "lead0001", "agent_send", map[string]any{
		"machine":    "box",
		"session_id": "wrk00001",
		"text":       "Redesign the metrics dashboard layout",
		"task": map[string]any{
			"title":     "Redesign metrics dashboard",
			"done_when": []string{"Dashboard layout updated"},
			"part_of":   rootID,
		},
	})
	if err != nil {
		t.Fatalf("adopt initial task: %v (%s)", err, res)
	}
	var priorID string
	for _, td := range allRecentWorkerTodos(t, svc) {
		if td.ID != rootID {
			priorID = td.ID
		}
	}
	if priorID == "" {
		t.Fatal("initial task todo was not created")
	}
	if got := readRecentWorkerTodo(t, svc, priorID); got.PartOf != rootID {
		t.Fatalf("initial task part_of = %q, want %q", got.PartOf, rootID)
	}
	// Close the matter root as the initial delivery completes, then accept the worker's step.
	if out, err := runToolJSON(t, svc, "lead0001", "todo_complete", map[string]any{"id": rootID}); err != nil {
		t.Fatalf("complete root todo: %v (%s)", err, out)
	}
	revOut, err := runToolJSON(t, svc, "lead0001", "task_review", map[string]any{
		"todo_id": priorID,
		"verdict": "accepted",
		"note":    "Dashboard redesign verified",
		"checks":  []map[string]any{{"criterion": "Dashboard layout updated", "met": true, "evidence": "Verified layout"}},
	})
	if err != nil {
		t.Fatalf("accept initial task: %v (%s)", err, revOut)
	}
	prior := readRecentWorkerTodo(t, svc, priorID)
	if prior.DoneAt == nil || prior.Supervision == nil || prior.Supervision.State != "accepted" {
		t.Fatalf("prior task was not accepted and closed: %+v", prior)
	}
	// Reset send/start counters so tests measure only follow-up activity.
	fh.mu.Lock()
	fh.sends = nil
	fh.starts = nil
	fh.mu.Unlock()

	return acceptedWorkerFixture{svc: svc, hub: fh, store: st, rootID: rootID, priorID: priorID, worker: worker}
}

// Concrete end-to-end regression: an accepted idle worker in a specific checkout with an explicitly
// selected launcher/profile and model is discovered via read-only task_plan(preview_parents: true)
// for a differently titled follow-up with an explicit parent, then explicitly adopted via
// agent_send(task) with create_only + part_of so it receives its own acceptance record while keeping
// the prior acceptance closed and intact.
func TestRecentAcceptedWorkerPreviewAndSeparateAcceptanceFlow(t *testing.T) {
	fx := setupAcceptedIdleWorker(t, "autonomous")

	// 1. Preview with explicit parent, different title, explicit launcher and model.
	previewOut, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
		"preview_parents": true,
		"tasks": []map[string]any{{
			"title":          "Explain metric labels",
			"prompt":         "Add concise inline explanations next to each metric label.",
			"role":           "worker",
			"machine":        "box",
			"cwd":            "/code/dashboard",
			"launcher":       "claude-pro",
			"model":          "claude-opus-4-6",
			"readonly":       false,
			"user_requested": true,
			"why":            "Same dashboard checkout",
			"part_of":        fx.rootID,
			"done_when":      []string{"Inline label explanations shown"},
		}},
	})
	if err != nil {
		t.Fatalf("preview_parents failed: %v (%s)", err, previewOut)
	}
	header, rows := parseParentPreview(t, previewOut)
	if len(rows) != 1 {
		t.Fatalf("expected 1 preview row, got %+v", rows)
	}
	if string(rows[0].PartOf) != fx.rootID {
		t.Fatalf("part_of = %q, want %q", rows[0].PartOf, fx.rootID)
	}
	if rows[0].ConfirmParent || len(rows[0].ParentCandidates) != 0 {
		t.Fatalf("explicit part_of should not ask to confirm parent: %+v", rows[0])
	}
	if len(rows[0].RecentWorkers) != 1 {
		t.Fatalf("expected 1 recent worker candidate, got %+v", rows[0].RecentWorkers)
	}
	cand := rows[0].RecentWorkers[0]
	if string(cand.TodoID) != fx.priorID || string(cand.MachineID) != "box" || string(cand.SessionID) != "wrk00001" ||
		cand.Launcher != "claude-pro" || cand.Model != "claude-opus-4-6" {
		t.Fatalf("unexpected candidate: %+v", cand)
	}
	for _, want := range []string{"agent_send", "create_only: true", "part_of", "prior accepted to-do closed"} {
		if !strings.Contains(header, want) {
			t.Errorf("preview receipt missing guidance %q: %s", want, header)
		}
	}
	// Preview must have zero side effects.
	if len(allRecentWorkerTodos(t, fx.svc)) != 2 || fx.hub.startCount() != 0 || len(fx.hub.sends) != 0 {
		t.Fatalf("preview had side effects: todos=%d starts=%d sends=%d", len(allRecentWorkerTodos(t, fx.svc)), fx.hub.startCount(), len(fx.hub.sends))
	}

	// Also verify preview using explicit profile tier (dev-pro matches; codex-other and review-ro exclude).
	tierOut, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
		"preview_parents": true,
		"tasks": []map[string]any{
			{
				"title": "Explain metric labels via profile", "prompt": "Add explanations",
				"role": "worker", "machine": "box", "cwd": "/code/dashboard", "tier": "dev-pro",
				"readonly": false, "user_requested": true, "why": "same checkout", "part_of": fx.rootID,
				"done_when": []string{"Labels explained"},
			},
			{
				"title": "Different profile task", "prompt": "Add explanations",
				"role": "worker", "machine": "box", "cwd": "/code/dashboard", "tier": "codex-other",
				"readonly": false, "user_requested": true, "why": "other profile", "part_of": fx.rootID,
				"done_when": []string{"Labels explained"},
			},
			{
				"title": "Readonly role review", "prompt": "Audit labels",
				"role": "worker", "machine": "box", "cwd": "/code/dashboard", "tier": "review-ro",
				"readonly": false, "user_requested": true, "why": "readonly role", "part_of": fx.rootID,
				"goal": "Audit labels",
			},
		},
	})
	if err != nil {
		t.Fatalf("tier preview failed: %v (%s)", err, tierOut)
	}
	_, tierRows := parseParentPreview(t, tierOut)
	if len(tierRows) != 3 || len(tierRows[0].RecentWorkers) != 1 || len(tierRows[1].RecentWorkers) != 0 || len(tierRows[2].RecentWorkers) != 0 {
		t.Fatalf("tier filtering mismatch: %+v", tierRows)
	}

	// 2. Explicitly adopt wrk00001 via agent_send(task) with create_only: true and part_of: rootID.
	sendOut, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
		"machine":    string(cand.MachineID),
		"session_id": string(cand.SessionID),
		"text":       "Add concise inline explanations next to each metric label.",
		"task": map[string]any{
			"title":       "Explain metric labels",
			"done_when":   []string{"Inline label explanations shown"},
			"part_of":     fx.rootID,
			"create_only": true,
		},
	})
	if err != nil {
		t.Fatalf("explicit adoption via agent_send failed: %v (%s)", err, sendOut)
	}
	select {
	case ix := <-fx.hub.ixCh:
		t.Fatalf("explicit adoption must not trigger an unexpected owner confirmation card: %+v", ix)
	default:
	}

	// Verify new to-do created with explicit parent, and prior accepted to-do stays closed and intact.
	var followUpID string
	for _, td := range allRecentWorkerTodos(t, fx.svc) {
		if td.ID != fx.rootID && td.ID != fx.priorID {
			followUpID = td.ID
		}
	}
	if followUpID == "" {
		t.Fatalf("follow-up todo was not created; sendOut=%s", sendOut)
	}
	followUp := readRecentWorkerTodo(t, fx.svc, followUpID)
	if followUp.PartOf != fx.rootID || followUp.DoneAt != nil || followUp.Title != "Explain metric labels" {
		t.Fatalf("unexpected follow-up todo: %+v", followUp)
	}
	priorAfter := readRecentWorkerTodo(t, fx.svc, fx.priorID)
	if priorAfter.DoneAt == nil || priorAfter.Supervision == nil || priorAfter.Supervision.State != "accepted" || priorAfter.Title != "Redesign metrics dashboard" {
		t.Fatalf("prior accepted todo was mutated or reopened: %+v", priorAfter)
	}
	fx.hub.mu.Lock()
	sendCount := len(fx.hub.sends)
	fx.hub.mu.Unlock()
	if sendCount != 1 {
		t.Fatalf("expected 1 message delivered to wrk00001, got %d", sendCount)
	}

	// 3. Independently accept the follow-up; both deliveries retain separate acceptance records.
	rev2, err := runToolJSON(t, fx.svc, "lead0001", "task_review", map[string]any{
		"todo_id": followUpID,
		"verdict": "accepted",
		"note":    "Label explanations verified",
		"checks":  []map[string]any{{"criterion": "Inline label explanations shown", "met": true, "evidence": "Checked UI"}},
	})
	if err != nil {
		t.Fatalf("accept follow-up failed: %v (%s)", err, rev2)
	}
	if got := readRecentWorkerTodo(t, fx.svc, followUpID); got.DoneAt == nil || got.Supervision == nil || got.Supervision.State != "accepted" {
		t.Fatalf("follow-up was not independently accepted: %+v", got)
	}
	if got := readRecentWorkerTodo(t, fx.svc, fx.priorID); got.DoneAt == nil || got.Supervision == nil || got.Supervision.State != "accepted" {
		t.Fatalf("prior acceptance did not remain closed: %+v", got)
	}
}

func TestRecentWorkerPreviewExpiryExclusionsAndScopeIsolation(t *testing.T) {
	t.Run("expired beyond dispatchRecentClose window", func(t *testing.T) {
		fx := setupAcceptedIdleWorker(t, "guided")
		expired := time.Now().Add(-20 * time.Minute).UTC()
		fx.store.mu.Lock()
		row := fx.store.todos[fx.priorID]
		row.DoneAt = &expired
		fx.store.todos[fx.priorID] = row
		fx.store.mu.Unlock()
		// Rebuild service from store so in-memory book loads the expired DoneAt.
		svc2 := newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
		out, err := runToolJSON(t, svc2, "lead0001", "task_plan", map[string]any{
			"preview_parents": true,
			"tasks": []map[string]any{{
				"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
				"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
			}},
		})
		if err != nil {
			t.Fatalf("preview failed: %v (%s)", err, out)
		}
		_, rows := parseParentPreview(t, out)
		if len(rows[0].RecentWorkers) != 0 {
			t.Fatalf("expired accepted worker must not be suggested: %+v", rows[0].RecentWorkers)
		}
	})

	t.Run("other lead scope isolation and privacy boundary", func(t *testing.T) {
		fx := setupAcceptedIdleWorker(t, "guided")
		out, err := runToolJSON(t, fx.svc, "lead0002", "task_plan", map[string]any{
			"preview_parents": true,
			"tasks": []map[string]any{{
				"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
				"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
			}},
		})
		if err != nil {
			t.Fatalf("lead0002 preview failed: %v (%s)", err, out)
		}
		_, rows := parseParentPreview(t, out)
		if len(rows[0].RecentWorkers) != 0 {
			t.Fatalf("lead0002 must never see lead0001's accepted worker: %+v", rows[0].RecentWorkers)
		}
		// Unknown/hidden part_of on agent_send(task) must fail cleanly without sending.
		if _, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001", "text": "Do work",
			"task": map[string]any{"title": "Follow up", "done_when": []string{"done"}, "part_of": "todo_nonexistent", "create_only": true},
		}); err == nil || !strings.Contains(err.Error(), "part_of") {
			t.Fatalf("expected part_of refusal, got %v", err)
		}
		fx.hub.mu.Lock()
		sends := len(fx.hub.sends)
		fx.hub.mu.Unlock()
		if sends != 0 {
			t.Fatalf("refused part_of still sent %d messages", sends)
		}
	})

	t.Run("unavailable, archived, stopped, pending interaction, exhausted and cancelled exclusions", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(fx *acceptedWorkerFixture)
		}{
			{"archived session", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.Archived = true
				fx.hub.setSessions("box", s)
			}},
			{"owner stopped", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.Status = proto.StatusOffline
				s.Capabilities = &proto.SessionCapabilities{Send: false, StopCause: proto.StopUser}
				fx.hub.setSessions("box", s)
			}},
			{"pending interaction", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.PendingInteractions = 1
				fx.hub.setSessions("box", s)
			}},
			{"busy working", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.Status = proto.StatusWorking
				s.State = proto.StateWorking
				fx.hub.setSessions("box", s)
			}},
			{"context exhausted", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.ContextTokens = 190000
				s.ContextWindow = 200000
				fx.hub.setSessions("box", s)
			}},
			{"context restart recommended", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.ContextRestartRecommended = true
				fx.hub.setSessions("box", s)
			}},
			{"view only", func(fx *acceptedWorkerFixture) {
				s := fx.worker
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: false}
				fx.hub.setSessions("box", s)
			}},
			{"session missing on node", func(fx *acceptedWorkerFixture) {
				fx.hub.setSessions("box")
			}},
			{"machine unreachable", func(fx *acceptedWorkerFixture) {
				fx.hub.setReachable("box", false)
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fx := setupAcceptedIdleWorker(t, "guided")
				tc.mutate(&fx)
				out, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
					"preview_parents": true,
					"tasks": []map[string]any{{
						"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
						"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
					}},
				})
				if err != nil {
					t.Fatalf("preview failed: %v (%s)", err, out)
				}
				_, rows := parseParentPreview(t, out)
				if len(rows[0].RecentWorkers) != 0 {
					t.Fatalf("%s should exclude worker: %+v", tc.name, rows[0].RecentWorkers)
				}
			})
		}

		t.Run("cancelled todo is excluded", func(t *testing.T) {
			fh := newResumeFakeHub()
			st := newRecentWorkerTestStore()
			if err := st.PutSetting(t.Context(), "assistant", map[string]any{
				"machine_id": "server", "main": "main0001", "leaders": []string{"lead0001"}, "orchestration_policy": "guided",
			}); err != nil {
				t.Fatal(err)
			}
			fh.setSessions("server", proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"})
			fh.setSessions("box", proto.Session{
				SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
				PaneID: "%1", Cwd: "/code/dashboard", WorkspaceCwd: "/code/dashboard", PermissionMode: proto.ModeBypass,
				StartedByPersona: true, Capabilities: &proto.SessionCapabilities{Send: true},
			})
			svc := newService(assistant.Options{Hub: fh, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
			if out, err := runToolJSON(t, svc, "lead0001", "agent_send", map[string]any{
				"machine": "box", "session_id": "wrk00001", "text": "Draft prototype",
				"task": map[string]any{"title": "Draft prototype", "done_when": []string{"Prototype done"}},
			}); err != nil {
				t.Fatalf("adopt task: %v (%s)", err, out)
			}
			todos := allRecentWorkerTodos(t, svc)
			if len(todos) != 1 {
				t.Fatalf("expected 1 todo, got %d", len(todos))
			}
			if out, err := runToolJSON(t, svc, "lead0001", "task_review", map[string]any{
				"todo_id": todos[0].ID, "verdict": "cancelled", "note": "Abandoned prototype",
			}); err != nil {
				t.Fatalf("cancel task: %v (%s)", err, out)
			}
			out, err := runToolJSON(t, svc, "lead0001", "task_plan", map[string]any{
				"preview_parents": true,
				"tasks": []map[string]any{{
					"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
					"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
				}},
			})
			if err != nil {
				t.Fatalf("preview failed: %v (%s)", err, out)
			}
			_, rows := parseParentPreview(t, out)
			if len(rows[0].RecentWorkers) != 0 {
				t.Fatalf("cancelled todo must not suggest worker: %+v", rows[0].RecentWorkers)
			}
		})
	})
}

// Verify stale previews between preview_parents and agent_send(task):
//  1. A worker that retires/stops after preview fails safely without sending or creating a to-do.
//  2. A competing sibling assignment (same supervisor, both with the same part_of AND with both unset,
//     under both guided AND autonomous policies) is rejected before sending, without retitling or
//     editing the sibling task's criteria.
//  3. Intentional legacy updates without create_only continue working.
func TestStalePreviewRetiredAndCompetingSiblingSafety(t *testing.T) {
	t.Run("worker retired after preview fails safely", func(t *testing.T) {
		fx := setupAcceptedIdleWorker(t, "autonomous")
		// Preview discovers wrk00001 while idle.
		out, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
			"preview_parents": true,
			"tasks": []map[string]any{{
				"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
				"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
				"part_of": fx.rootID,
			}},
		})
		if err != nil {
			t.Fatalf("preview failed: %v (%s)", err, out)
		}
		_, rows := parseParentPreview(t, out)
		if len(rows[0].RecentWorkers) != 1 {
			t.Fatalf("expected candidate before retirement: %+v", rows)
		}
		// Worker retires and archives before send.
		retired := fx.worker
		retired.Status = proto.StatusOffline
		retired.Archived = true
		retired.Capabilities = &proto.SessionCapabilities{Send: false, StopCause: proto.StopTaskCompleted}
		fx.hub.setSessions("box", retired)

		if _, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001", "text": "Add metric label tooltips",
			"task": map[string]any{"title": "Explain metric labels", "done_when": []string{"Tooltips shown"}, "part_of": fx.rootID, "create_only": true},
		}); err == nil {
			t.Fatal("stale send to retired worker must fail")
		}
		if len(allRecentWorkerTodos(t, fx.svc)) != 2 || len(fx.hub.sends) != 0 {
			t.Fatalf("retired send mutated state: todos=%d sends=%d", len(allRecentWorkerTodos(t, fx.svc)), len(fx.hub.sends))
		}
		if prior := readRecentWorkerTodo(t, fx.svc, fx.priorID); prior.DoneAt == nil {
			t.Fatalf("prior acceptance was reopened: %+v", prior)
		}
	})

	for _, policy := range []string{"guided", "autonomous"} {
		for _, sameParent := range []bool{true, false} {
			name := policy + "/unset_parent"
			if sameParent {
				name = policy + "/same_parent"
			}
			t.Run("competing sibling assignment/"+name, func(t *testing.T) {
				fx := setupAcceptedIdleWorker(t, policy)
				parent := ""
				if sameParent {
					parent = fx.rootID
				}
				// Preview succeeds while wrk00001 is still idle.
				previewTask := map[string]any{
					"title": "Explain metric labels", "prompt": "Add tooltips", "role": "worker",
					"machine": "box", "cwd": "/code/dashboard", "readonly": false, "user_requested": true, "why": "same checkout",
				}
				if parent != "" {
					previewTask["part_of"] = parent
				}
				out, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
					"preview_parents": true, "tasks": []map[string]any{previewTask},
				})
				if err != nil {
					t.Fatalf("preview failed: %v (%s)", err, out)
				}
				_, rows := parseParentPreview(t, out)
				if len(rows[0].RecentWorkers) != 1 {
					t.Fatalf("expected 1 candidate before race, got %+v", rows)
				}

				// Competing sibling task claims wrk00001 before the follow-up sends.
				siblingTask := map[string]any{
					"title":       "Fix chart legend",
					"done_when":   []string{"Legend alignment fixed"},
					"create_only": true,
				}
				if parent != "" {
					siblingTask["part_of"] = parent
				}
				if sibOut, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "Fix chart legend alignment", "task": siblingTask,
				}); err != nil {
					t.Fatalf("competing sibling adoption failed: %v (%s)", err, sibOut)
				}
				var siblingID string
				for _, td := range allRecentWorkerTodos(t, fx.svc) {
					if td.ID != fx.rootID && td.ID != fx.priorID {
						siblingID = td.ID
					}
				}
				if siblingID == "" {
					t.Fatal("competing sibling todo missing")
				}
				fx.hub.mu.Lock()
				fx.hub.sends = nil
				fx.hub.mu.Unlock()

				// Stale follow-up using the suggested create_only path must be rejected before send or rescope.
				staleTask := map[string]any{
					"title":       "Explain metric labels",
					"done_when":   []string{"Inline label explanations shown"},
					"create_only": true,
				}
				if parent != "" {
					staleTask["part_of"] = parent
				}
				if _, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "Add inline explanations", "task": staleTask,
				}); err == nil || !strings.Contains(err.Error(), "create_only") {
					t.Fatalf("competing sibling must be rejected by create_only, got err=%v", err)
				} else if strings.Contains(err.Error(), siblingID) || strings.Contains(err.Error(), "Fix chart legend") {
					t.Fatalf("create_only refusal leaked competing task metadata: %v", err)
				}
				// Another lead using create_only against the assigned worker must also fail without leaking task metadata.
				if _, err := runToolJSON(t, fx.svc, "lead0002", "agent_send", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "Cross-lead attempt",
					"task": map[string]any{"title": "Other lead task", "done_when": []string{"Done"}, "create_only": true},
				}); err == nil || !strings.Contains(err.Error(), "create_only") ||
					strings.Contains(err.Error(), siblingID) || strings.Contains(err.Error(), "Fix chart legend") {
					t.Fatalf("cross-lead create_only refusal leaked metadata or did not reject: %v", err)
				}
				fx.hub.mu.Lock()
				staleSends := len(fx.hub.sends)
				fx.hub.mu.Unlock()
				if staleSends != 0 {
					t.Fatalf("rejected stale send still delivered %d messages", staleSends)
				}
				if len(allRecentWorkerTodos(t, fx.svc)) != 3 {
					t.Fatalf("rejected stale send created extra todo: count=%d", len(allRecentWorkerTodos(t, fx.svc)))
				}
				sib := readRecentWorkerTodo(t, fx.svc, siblingID)
				if sib.Title != "Fix chart legend" || sib.Supervision == nil ||
					len(sib.Supervision.DoneWhen) != 1 || sib.Supervision.DoneWhen[0] != "Legend alignment fixed" {
					t.Fatalf("competing sibling was retitled or had criteria mutated: %+v", sib)
				}

				// Intentional legacy update WITHOUT create_only still updates the existing open task's criteria.
				if updOut, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "Also verify legend mobile layout",
					"task": map[string]any{"title": "Fix chart legend", "done_when": []string{"Legend alignment fixed", "Mobile legend verified"}},
				}); err != nil {
					t.Fatalf("legacy same-task update failed: %v (%s)", err, updOut)
				}
				sibAfter := readRecentWorkerTodo(t, fx.svc, siblingID)
				if sibAfter.Title != "Fix chart legend" || sibAfter.Supervision == nil || len(sibAfter.Supervision.DoneWhen) != 2 {
					t.Fatalf("legacy update did not update criteria cleanly: %+v", sibAfter)
				}
			})
		}
	}

	t.Run("busy untracked worker after preview rejected by create_only", func(t *testing.T) {
		fx := setupAcceptedIdleWorker(t, "autonomous")
		busy := fx.worker
		busy.Status = proto.StatusWorking
		busy.State = proto.StateWorking
		fx.hub.setSessions("box", busy)

		if _, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
			"machine": "box", "session_id": "wrk00001", "text": "Add inline explanations",
			"task": map[string]any{"title": "Explain metric labels", "done_when": []string{"Tooltips shown"}, "create_only": true},
		}); err == nil || !strings.Contains(err.Error(), "create_only") {
			t.Fatalf("busy worker must be rejected by create_only, got %v", err)
		}
		if len(fx.hub.sends) != 0 || len(allRecentWorkerTodos(t, fx.svc)) != 2 {
			t.Fatalf("busy rejection mutated state: sends=%d todos=%d", len(fx.hub.sends), len(allRecentWorkerTodos(t, fx.svc)))
		}
	})

	t.Run("starting and blocked workers rejected by create_only", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*proto.Session)
		}{
			{"starting with StatusIdle", func(s *proto.Session) {
				s.Status = proto.StatusIdle
				s.State = proto.StateIdle
				s.Starting = true
			}},
			{"StatusBlocked without StateNeedsYou", func(s *proto.Session) {
				s.Status = proto.StatusBlocked
				s.State = proto.StateIdle
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fx := setupAcceptedIdleWorker(t, "autonomous")
				s := fx.worker
				tc.mutate(&s)
				fx.hub.setSessions("box", s)

				if _, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
					"machine": "box", "session_id": "wrk00001", "text": "Add inline explanations",
					"task": map[string]any{"title": "Explain metric labels", "done_when": []string{"Tooltips shown"}, "create_only": true},
				}); err == nil || !strings.Contains(err.Error(), "create_only") {
					t.Fatalf("%s must be rejected by create_only, got %v", tc.name, err)
				}
				if len(fx.hub.sends) != 0 || len(allRecentWorkerTodos(t, fx.svc)) != 2 {
					t.Fatalf("%s rejection mutated state: sends=%d todos=%d", tc.name, len(fx.hub.sends), len(allRecentWorkerTodos(t, fx.svc)))
				}
			})
		}
	})
}

// Autonomous mismatched-title agent_send(task) without create_only routes onto the existing open task
// without overwriting its done_when, while still releasing any follow-up hold set by not_what_i_asked.
func TestRecentMismatchedTitleSendReleasesHoldWithoutRescope(t *testing.T) {
	fx := setupAcceptedIdleWorker(t, "autonomous")

	// Start a new open task on wrk00001.
	adoptOut, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Fix chart legend alignment",
		"task": map[string]any{"title": "Fix chart legend", "done_when": []string{"Legend alignment fixed"}, "create_only": true},
	})
	if err != nil {
		t.Fatalf("adopt open task: %v (%s)", err, adoptOut)
	}
	var openID string
	for _, td := range allRecentWorkerTodos(t, fx.svc) {
		if td.ID != fx.rootID && td.ID != fx.priorID {
			openID = td.ID
		}
	}
	if openID == "" {
		t.Fatal("open task not found")
	}

	// Put the open task in needs_user, then have the owner answer not_what_i_asked to hold follow-ups.
	if revOut, err := runToolJSON(t, fx.svc, "lead0001", "task_review", map[string]any{
		"todo_id": openID, "verdict": "needs_user", "note": "Need direction on legend placement",
		"prior_decision": "none", "new_context": "two valid legend layouts exist",
		"why_owner": "priority", "headline": "Pick legend layout", "reason": "Two valid options",
		"cost_of_waiting": "Delays completing the chart polish.",
		"recommend":       "Option A", "options": []map[string]any{
			{"label": "Option A", "leads_to": "Keep legend below chart"},
			{"label": "Option B", "leads_to": "Move legend to sidebar"},
		},
	}); err != nil {
		t.Fatalf("needs_user review failed: %v (%s)", err, revOut)
	}
	beforeAns := readRecentWorkerTodo(t, fx.svc, openID)
	if beforeAns.Supervision == nil || len(beforeAns.Supervision.Reviews) == 0 {
		t.Fatalf("expected review on open task: %+v", beforeAns)
	}
	code, body := resumeHTTPJSON(t, fx.svc, http.MethodPost, "/api/v1/tasks/"+openID+"/accept", map[string]any{
		"asked_at": beforeAns.Supervision.Reviews[0].At,
		"response": "not_what_i_asked",
	})
	if code != http.StatusOK {
		t.Fatalf("not_what_i_asked = %d: %s", code, body)
	}
	held := readRecentWorkerTodo(t, fx.svc, openID)
	if n := len(held.Supervision.Reviews); n == 0 || held.Supervision.Reviews[n-1].OwnerResponse != "not_what_i_asked" || held.Supervision.Reviews[n-1].HoldReleased {
		t.Fatalf("expected active follow-up hold before mismatched send: %+v", held.Supervision)
	}

	// Send an autonomous mismatched-title task update without create_only.
	sendOut, err := runToolJSON(t, fx.svc, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": "wrk00001", "text": "Keep legend below chart and tighten spacing",
		"task": map[string]any{"title": "Completely different follow-up title", "done_when": []string{"Should not overwrite existing criteria"}},
	})
	if err != nil {
		t.Fatalf("autonomous mismatched-title send failed: %v (%s)", err, sendOut)
	}
	if !strings.Contains(sendOut, "already working on your task") {
		t.Fatalf("expected mismatched-title advisory in send response, got: %s", sendOut)
	}
	after := readRecentWorkerTodo(t, fx.svc, openID)
	if after.Supervision == nil || len(after.Supervision.Reviews) == 0 {
		t.Fatalf("missing supervision after mismatched send: %+v", after)
	}
	if !after.Supervision.Reviews[len(after.Supervision.Reviews)-1].HoldReleased {
		t.Fatalf("follow-up hold was NOT released after autonomous mismatched-title send: %+v", after.Supervision.Reviews)
	}
	if !slices.Equal(after.Supervision.DoneWhen, []string{"Legend alignment fixed"}) {
		t.Fatalf("mismatched-title send overwrote done_when: got %v", after.Supervision.DoneWhen)
	}
}

// Verify normal fresh dispatch controls: independent reviews and parallel work stay fresh,
// and ordinary task_plan without preview_parents dispatches normally without forced reuse.
func TestRecentWorkerPreviewNormalFreshDispatchControl(t *testing.T) {
	fx := setupAcceptedIdleWorker(t, "autonomous")

	// Independent review and workspace: new must not suggest reusing the previous worker.
	out, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
		"preview_parents": true,
		"tasks": []map[string]any{
			{
				"title": "Independent review", "prompt": "Review dashboard changes independently",
				"role": "worker", "task_type": "review", "machine": "box", "cwd": "/code/dashboard",
				"readonly": true, "user_requested": true, "why": "independent review", "goal": "Verify dashboard PR",
			},
			{
				"title": "Parallel refactor", "prompt": "Refactor chart colors in a new worktree",
				"role": "worker", "machine": "box", "cwd": "/code/dashboard", "workspace": "new",
				"readonly": false, "user_requested": true, "why": "parallel branch", "done_when": []string{"Colors refactored"},
			},
		},
	})
	if err != nil {
		t.Fatalf("fresh control preview failed: %v (%s)", err, out)
	}
	_, rows := parseParentPreview(t, out)
	if len(rows) != 2 || len(rows[0].RecentWorkers) != 0 || len(rows[1].RecentWorkers) != 0 {
		t.Fatalf("independent review or parallel work suggested reuse: %+v", rows)
	}

	// Normal task_plan (without preview_parents) dispatches a fresh worker with no forced reuse.
	dispatchOut, err := runToolJSON(t, fx.svc, "lead0001", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Explain metric labels", "prompt": "Add inline explanations next to metric labels.",
			"role": "worker", "machine": "box", "cwd": "/code/dashboard", "workspace": "none",
			"readonly": false, "user_requested": true, "why": "Fresh session requested",
			"part_of": fx.rootID, "done_when": []string{"Inline label explanations shown"},
		}},
	})
	if err != nil {
		t.Fatalf("normal task_plan dispatch failed: %v (%s)", err, dispatchOut)
	}
	// Wait for the async auto-start goroutine to invoke DeviceSessionStart without polling sleep.
	select {
	case <-fx.hub.startedCh:
	case <-time.After(3 * time.Second):
	}
	if fx.hub.startCount() != 1 {
		t.Fatalf("expected 1 fresh agent start from normal task_plan, got %d (out=%s)", fx.hub.startCount(), dispatchOut)
	}
	if prior := readRecentWorkerTodo(t, fx.svc, fx.priorID); prior.DoneAt == nil || prior.Supervision.State != "accepted" {
		t.Fatalf("normal fresh dispatch altered prior acceptance: %+v", prior)
	}
}
