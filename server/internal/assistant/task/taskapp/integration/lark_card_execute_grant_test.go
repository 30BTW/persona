package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	grantWritableChoice = "Authorize writable execution on server"
	grantResearchChoice = "Continue read-only investigation"
	grantDeferChoice    = "Defer until next cycle"
	grantAltWritable    = "Authorize writable hotfix on server"
)

type larkGrantTodoWritesStub interface {
	SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error)
	RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error)
	FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(context.Context, string) error
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, w.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}

type larkGrantStore struct {
	*platformtest.MemStore
	larkGrantTodoWritesStub

	mu          sync.Mutex
	todos       map[string]db.TodoRow
	agents      []db.TodoAgentRow
	decisions   []db.TodoDecisionRow
	sups        map[string]db.TodoSupervisionRow
	plans       map[string]db.TaskPlanRow
	handoffs    map[string]db.TodoContextHandoffRow
	feed        []db.FeedRow
	checkAskErr error
}

func (s *larkGrantStore) CheckTodoAsk(_ context.Context, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkAskErr
}

func newLarkGrantStore() *larkGrantStore {
	return &larkGrantStore{
		MemStore: &platformtest.MemStore{},
		todos:    map[string]db.TodoRow{},
		sups:     map[string]db.TodoSupervisionRow{},
		plans:    map[string]db.TaskPlanRow{},
		handoffs: map[string]db.TodoContextHandoffRow{},
	}
}

func (s *larkGrantStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, row := range s.todos {
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return &row, nil
}

func (s *larkGrantStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos[row.ID] = row
	return nil
}

func (s *larkGrantStore) UpdateTodo(_ context.Context, id string, title, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if title != nil {
		row.Title = *title
	}
	if notes != nil {
		row.Notes = *notes
	}
	if done != nil {
		if *done {
			row.DoneAt = &updatedAt
		} else {
			row.DoneAt = nil
		}
	}
	row.UpdatedAt = updatedAt
	s.todos[id] = row
	cp := row
	return &cp, nil
}

func (s *larkGrantStore) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if e.Title != nil {
		row.Title = *e.Title
	}
	if e.Notes != nil {
		row.Notes = *e.Notes
	}
	if e.DueAt != nil {
		due := *e.DueAt
		row.DueAt = &due
	}
	if e.Done != nil {
		row.DoneAt = nil
		if *e.Done {
			row.DoneAt = &updatedAt
		}
	}
	row.UpdatedAt = updatedAt
	s.todos[id] = row
	cp := row
	return &cp, nil
}

func (s *larkGrantStore) UnlinkTodoAgent(_ context.Context, todoID, machineID, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	for i := range s.agents {
		if s.agents[i].TodoID == todoID && s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			s.agents[i].ReleasedAt = &now
		}
	}
	return nil
}

func (s *larkGrantStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *larkGrantStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *larkGrantStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID,
		Title: title, Cwd: cwd, Agent: agent, StartError: startError,
		Source: source, Via: via, LinkedAt: linkedAt,
	})
	return nil, nil
}

func (s *larkGrantStore) UpdateTodoAgentSnapshot(_ context.Context, machineID, sessionID, title, startError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].MachineID == machineID && s.agents[i].SessionID == sessionID {
			s.agents[i].Title = title
			s.agents[i].StartError = startError
		}
	}
	return nil
}

func (s *larkGrantStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}

func (s *larkGrantStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

func (s *larkGrantStore) ListTodoDecisions(_ context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoDecisionRow
	for _, row := range s.decisions {
		if row.TodoID != todoID {
			continue
		}
		if !all && row.SupersededBy != "" {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) InsertTodoDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.decisions {
		if existing.ID == row.ID {
			return false, nil
		}
	}
	s.decisions = append(s.decisions, row)
	return true, nil
}

func (s *larkGrantStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.sups))
	for _, row := range s.sups {
		out = append(out, row)
	}
	return out, nil
}

func (s *larkGrantStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sups[row.TodoID] = row
	return nil
}

func (s *larkGrantStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans[p.ID] = p
	return nil
}

func (s *larkGrantStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}

func (s *larkGrantStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := s.plans[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if !p.CreatedAt.Before(since) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *larkGrantStore) CreateTodoContextHandoff(_ context.Context, r db.TodoContextHandoffRow) (*db.TodoContextHandoffRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.handoffs {
		if existing.TodoID == r.TodoID && existing.OperationID == r.OperationID && r.OperationID != "" {
			cp := existing
			return &cp, false, nil
		}
	}
	s.handoffs[r.ID] = r
	cp := r
	return &cp, true, nil
}

func (s *larkGrantStore) UpdateTodoContextHandoffDelivery(_ context.Context, id, targetMachine, targetSession, targetAgent, status, deliveryError string, at time.Time) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.handoffs[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.TargetMachine, r.TargetSession, r.TargetAgent = targetMachine, targetSession, targetAgent
	r.DeliveryStatus, r.DeliveryError, r.UpdatedAt = status, deliveryError, at
	s.handoffs[id] = r
	cp := r
	return &cp, nil
}

func (s *larkGrantStore) GetTodoContextHandoff(_ context.Context, id string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.handoffs[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (s *larkGrantStore) GetTodoContextHandoffByOperation(_ context.Context, todoID, operationID string) (*db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.handoffs {
		if r.TodoID == todoID && r.OperationID == operationID {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *larkGrantStore) ListTodoContextHandoffs(_ context.Context, todoID string) ([]db.TodoContextHandoffRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TodoContextHandoffRow
	for _, r := range s.handoffs {
		if r.TodoID == todoID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *larkGrantStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	s.plans[id] = p
	return true, nil
}

func (s *larkGrantStore) AppendFeed(_ context.Context, f db.FeedRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.feed = append(s.feed, f)
	return nil
}

func (s *larkGrantStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if row.Conversation == conversation {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *larkGrantStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.feed {
		if s.feed[i].ID == id {
			cp := s.feed[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *larkGrantStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *larkGrantStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

type larkGrantStart struct {
	machine string
	params  map[string]any
}

type larkGrantHub struct {
	mu          sync.Mutex
	sessions    map[string][]proto.Session
	posts       []string
	postedCards []string
	notes       []string
	sends       []string
	publicURL   string
	starts      []larkGrantStart
	nextCard    int
	nextSess    int
	posting     func() // runs while a card is being sent
	pushes      int
}

func newLarkGrantHub() *larkGrantHub {
	now := time.Now().UTC()
	return &larkGrantHub{
		sessions: map[string][]proto.Session{
			"box": {
				{
					SessionID:      "agent01",
					MachineID:      "box",
					Cwd:            "/code/app",
					Agent:          "codex",
					Launcher:       "codex",
					PermissionMode: "plan",
					Status:         proto.StatusIdle,
					State:          proto.StateIdle,
					UpdatedAt:      now,
				},
			},
			"server": {
				{
					SessionID: "m1",
					MachineID: "server",
					Assistant: true,
					Status:    proto.StatusIdle,
					State:     proto.StateIdle,
					UpdatedAt: now,
				},
			},
		},
	}
}

func (h *larkGrantHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	pub := h.publicURL
	h.mu.Unlock()
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		PublicURL: pub,
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *larkGrantHub) DeviceCall(_ context.Context, call w.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call.Device == w.DeviceAll && call.Method == w.DeviceDevicesList {
		return json.Marshal(map[string]any{
			"devices": []w.Device{
				{ID: "box", Name: "Box", Online: true, Reachable: true},
				{ID: "server", Name: "Server", Online: true, Reachable: true},
			},
			"complete": true,
		})
	}
	if call.Device == w.DeviceAll && call.Method == w.DeviceInteractionsList {
		return json.RawMessage(`{"interactions":[]}`), nil
	}
	var args map[string]any
	_ = json.Unmarshal(call.Params, &args)
	switch call.Method {
	case w.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(h.sessions[call.Device])})
	case w.DeviceSessionGet:
		sid, _ := args["session_id"].(string)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == sid {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case w.DeviceSessionItems:
		return json.Marshal(map[string]any{
			"items": []proto.Item{
				{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Investigate and prepare the fix."},
			},
		})
	case w.DeviceLaunchersList:
		return json.Marshal(map[string]any{
			"launchers": []proto.Launcher{
				{Name: "claude", Agent: "claude"},
				{Name: "codex", Agent: "codex"},
			},
		})
	case w.DeviceLaunchersProbe:
		name, _ := args["name"].(string)
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: name}})
	case "fs.stat":
		rawPaths, _ := args["paths"].([]any)
		stats := make([]map[string]string, 0, len(rawPaths))
		for _, p := range rawPaths {
			if s, ok := p.(string); ok {
				stats = append(stats, map[string]string{"path": s, "kind": "dir"})
			}
		}
		return json.Marshal(map[string]any{"stats": stats})
	case w.DeviceSessionStart:
		h.nextSess++
		sid := fmt.Sprintf("cont_%d", h.nextSess)
		cwd, _ := args["cwd"].(string)
		agent, _ := args["agent"].(string)
		if agent == "" {
			agent = "codex"
		}
		perm, _ := args["permission_mode"].(string)
		sess := proto.Session{
			SessionID:      sid,
			MachineID:      call.Device,
			Cwd:            cwd,
			Agent:          agent,
			Launcher:       agent,
			PermissionMode: perm,
			Status:         proto.StatusWorking,
			State:          proto.StateWorking,
			UpdatedAt:      time.Now().UTC(),
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		h.starts = append(h.starts, larkGrantStart{machine: call.Device, params: args})
		return json.Marshal(map[string]any{"session": sess})
	case w.DeviceSessionSend, w.DeviceSessionSendOnce:
		h.sends = append(h.sends, string(call.Params))
		return json.RawMessage(`{"ok":true}`), nil
	case w.DeviceSessionRename, w.DeviceSessionRenameTabIfCurrent:
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *larkGrantHub) AppCall(_ context.Context, call w.AppCall) (json.RawMessage, error) {
	if call.AppID == w.AppFeishu {
		switch call.Method {
		case w.FeishuStatusGet:
			h.mu.Lock()
			pub := h.publicURL
			h.mu.Unlock()
			return json.Marshal(w.FeishuStatus{
				Ready:     true,
				Enabled:   true,
				Owner:     "ou_owner",
				PublicURL: pub,
				PairedAt:  time.Unix(100, 0),
				Features:  w.FeishuFeatures{Main: true, Reports: true, Cards: true, Agents: true},
			})
		case w.FeishuPost:
			h.mu.Lock()
			h.nextCard++
			mid := fmt.Sprintf("om_card_%d", h.nextCard)
			h.posts = append(h.posts, mid)
			h.postedCards = append(h.postedCards, string(call.Params))
			h.mu.Unlock()
			if h.posting != nil {
				h.posting()
			}
			return json.Marshal(map[string]any{"message_id": mid})
		case w.FeishuText:
			h.mu.Lock()
			h.notes = append(h.notes, string(call.Params))
			h.mu.Unlock()
			return json.RawMessage(`{"ok":true}`), nil
		case w.FeishuUpdateCard:
			return json.RawMessage(`{"ok":true}`), nil
		}
	}
	return json.RawMessage(`{}`), nil
}

func (*larkGrantHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *larkGrantHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pushes++
	return assistant.NotifyResult{}, nil
}
func (*larkGrantHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*larkGrantHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*larkGrantHub) InboxChanged(context.Context, w.InboxChanged) {}
func (*larkGrantHub) Tell(string, any) error                       { return nil }

func (h *larkGrantHub) recordedStarts() []larkGrantStart {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

func (h *larkGrantHub) latestCardID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.posts) == 0 {
		return ""
	}
	return h.posts[len(h.posts)-1]
}

type larkGrantEnv struct {
	t       *testing.T
	svc     *assistant.Service
	store   *larkGrantStore
	hub     *larkGrantHub
	todoID  string
	askedAt string
}

type decisionSeed struct {
	recommend  string
	whyOwner   string
	publicURL  string
	reversible bool
	deadline   string
	options    []map[string]any
	reviews    string                                // the to-do's reviews before the decision, for one that already waits for the owner
	posting    func(svc http.Handler, todoID string) // runs while the decision's card is being sent
}

func newLarkGrantEnv(t *testing.T, seed decisionSeed) (*larkGrantEnv, string, string) {
	t.Helper()
	if !realLarkInBuild() {
		t.Skip("the lark module is not in this build")
	}
	ctx := t.Context()
	store := newLarkGrantStore()
	hub := newLarkGrantHub()
	hub.publicURL = seed.publicURL
	const todoID = "todo_exec_grant"
	linkedAt := time.Now().UTC().Add(-2 * time.Minute)
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":         "m1",
		"machine_id":   "server",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID:        todoID,
		Title:     "Investigate and fix refresh race",
		Notes:     "Inspect on box, then apply writable fix on server once approved.",
		Origin:    "m1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: linkedAt.Add(-time.Minute),
		UpdatedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, todoID, "box", "agent01", "Investigate and fix refresh race", "/code/app", "codex", "", "", "", linkedAt); err != nil {
		t.Fatal(err)
	}
	supervision := db.TodoSupervisionRow{TodoID: todoID, Supervisor: "m1", State: "pending_review", Reviews: json.RawMessage(`[]`), UpdatedAt: linkedAt}
	if seed.reviews != "" {
		supervision.State, supervision.Reviews = "needs_user", json.RawMessage(seed.reviews)
	}
	if err := store.PutTodoSupervision(ctx, supervision); err != nil {
		t.Fatal(err)
	}
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	if seed.posting != nil {
		hub.posting = func() { seed.posting(svc, todoID) }
	}
	env := &larkGrantEnv{t: t, svc: svc, store: store, hub: hub, todoID: todoID}
	cardID, askedAt := env.raiseDecision(seed)
	env.askedAt = askedAt
	return env, cardID, askedAt
}

func (e *larkGrantEnv) raiseDecision(seed decisionSeed) (cardID, askedAt string) {
	e.t.Helper()
	if seed.whyOwner == "" {
		seed.whyOwner = "priority"
	}
	if len(seed.options) == 0 {
		seed.options = []map[string]any{
			{"label": grantResearchChoice, "leads_to": "Keep inspecting read-only on box"},
			{"label": grantWritableChoice, "leads_to": "Apply writable fix on server", "grants_execute": true},
		}
	}
	if seed.recommend == "" {
		seed.recommend = grantWritableChoice
	}
	args := map[string]any{
		"todo_id":         e.todoID,
		"verdict":         "needs_user",
		"why_owner":       seed.whyOwner,
		"prior_decision":  "none",
		"new_context":     "Read-only audit confirmed root cause and fix plan.",
		"reason":          "Choose whether to authorize writable continuation on server.",
		"recommend":       seed.recommend,
		"options":         seed.options,
		"cost_of_waiting": "The fix stays blocked until decided.",
		"reversible":      seed.reversible,
	}
	if seed.deadline != "" {
		args["deadline"] = seed.deadline
	}
	raw, err := json.Marshal(args)
	if err != nil {
		e.t.Fatal(err)
	}
	res := e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_review",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
	if res.IsError {
		e.t.Fatalf("task_review failed: %+v", res)
	}
	cardID = e.hub.latestCardID()
	if cardID == "" {
		e.t.Fatal("expected Feishu decision card to be posted")
	}
	var asks map[string]struct {
		AskedAt   time.Time `json:"asked_at"`
		MessageID string    `json:"message_id"`
		Messages  []string  `json:"messages"`
	}
	ok, err := e.store.Setting(e.t.Context(), "assistant.acceptance", &asks)
	if err != nil || !ok || asks[e.todoID].AskedAt.IsZero() {
		e.t.Fatalf("expected persisted decision ask, ok=%v err=%v asks=%+v", ok, err, asks)
	}
	return cardID, asks[e.todoID].AskedAt.UTC().Format(time.RFC3339Nano)
}

func (e *larkGrantEnv) addReminderCardID(reminderID string) {
	e.t.Helper()
	e.editStoredAsk(func(ask map[string]any) {
		msgs, _ := ask["messages"].([]any)
		ask["messages"] = append(msgs, reminderID)
	})
}

// editStoredAsk changes the to-do's decision as it is stored, and reads it again through a fresh service.
func (e *larkGrantEnv) editStoredAsk(edit func(ask map[string]any)) {
	e.t.Helper()
	var asks map[string]map[string]any
	ok, err := e.store.Setting(e.t.Context(), "assistant.acceptance", &asks)
	if err != nil || !ok || asks[e.todoID] == nil {
		e.t.Fatalf("missing acceptance setting: ok=%v err=%v", ok, err)
	}
	edit(asks[e.todoID])
	if err := e.store.PutSetting(e.t.Context(), "assistant.acceptance", asks); err != nil {
		e.t.Fatal(err)
	}
	e.svc = newService(assistant.Options{
		Hub:   e.hub,
		Store: func() assistant.Store { return e.store },
		Logf:  safeTestLogf(e.t),
	})
	e.t.Cleanup(e.svc.Close)
}

func (e *larkGrantEnv) decisions() []db.TodoDecisionRow {
	e.t.Helper()
	rows, err := e.store.ListTodoDecisions(e.t.Context(), e.todoID, false)
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func (e *larkGrantEnv) pressFeishuCard(value map[string]any, option, cardID string, verified bool) (*botcard.CardResponse, error) {
	e.t.Helper()
	var press botcard.CardAction
	press.Operator.OpenID = "ou_owner"
	press.Context.ChatID = "oc_p2p"
	press.Context.MessageID = cardID
	press.Action.Value = value
	press.Action.Option = option
	raw, err := json.Marshal(press)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.FeishuAction(e.t.Context(), assistant.FeishuAction{
		Event:               raw,
		VerifiedOwnerButton: verified,
	})
}

func (e *larkGrantEnv) callTaskScope(decisionID string) proto.ToolResult {
	e.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"todo_id":     e.todoID,
		"work_mode":   "execute",
		"decision_id": decisionID,
		"change":      "Switch to writable execution after owner approval.",
		"why":         "Owner approved writable cross-machine continuation.",
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_scope",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
}

// callTaskPlan plans the writable continuation on machine with launcher; "" leaves either to the hub.
func (e *larkGrantEnv) callTaskPlan(machine, launcher string) proto.ToolResult {
	e.t.Helper()
	task := map[string]any{
		"title":          "Continue writable fix",
		"prompt":         "Apply the approved fix and verify tests.",
		"cwd":            "/code/app",
		"role":           "worker",
		"readonly":       false,
		"permission":     "default",
		"continues":      e.todoID,
		"continues_why":  "Continue with writable permission.",
		"user_requested": true,
	}
	if machine != "" {
		task["machine"] = machine
	}
	if launcher != "" {
		task["launcher"] = launcher
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.svc.Tool(e.t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "m1",
		Arguments: raw,
	})
}

func (e *larkGrantEnv) waitForContinuationStart(wantMachine, wantPerm string) {
	e.t.Helper()
	waitUntil(e.t, "continuation start", func() bool {
		return len(e.hub.recordedStarts()) == 1
	})
	starts := e.hub.recordedStarts()
	if starts[0].machine != wantMachine || starts[0].params["permission_mode"] != wantPerm {
		e.t.Fatalf("continuation start = (%q, %v), want (%q, %q)", starts[0].machine, starts[0].params["permission_mode"], wantMachine, wantPerm)
	}
}

// permissionChangedText starts assistant-reports.execution_permission_changed in the fixture's English.
const permissionChangedText = "The execution permission or workspace has changed"

// confirmInAppText is assistant-reports.execution_confirm_in_app in the fixture's English.
const confirmInAppText = "This option lets the agent edit files. Open this to-do in the Persona app to choose permissions and confirm."

func (e *larkGrantEnv) ownerHTTP(method, path string, body map[string]any) *httptest.ResponseRecorder {
	e.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, strings.NewReader(string(raw)))
	req.Header.Set(assistant.RoleHeader, "full")
	req.Header.Set(w.PersonHeader, "1")
	rec := httptest.NewRecorder()
	e.svc.ServeHTTP(rec, req)
	return rec
}

// writableOffer is the execution permission the owner's app shows on the writable option (#35900): the predecessor's
// computer and workspace, the runtime that would run there, and the modes it can enforce.
func (e *larkGrantEnv) writableOffer() *w.TodoExecutionPermission {
	e.t.Helper()
	rec := e.ownerHTTP(http.MethodGet, "/api/v1/todos/"+e.todoID, nil)
	var view struct {
		Todo struct {
			Ask *struct {
				Options []struct {
					Label               string                     `json:"label"`
					ExecutionPermission *w.TodoExecutionPermission `json:"execution_permission"`
				} `json:"options"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK || view.Todo.Ask == nil {
		e.t.Fatalf("todo view %d: %s (%v)", rec.Code, rec.Body.String(), err)
	}
	for _, o := range view.Todo.Ask.Options {
		if offer := o.ExecutionPermission; o.Label == grantWritableChoice {
			if offer == nil || offer.Revision == "" || offer.Reason != "" || offer.Machine != "box" || offer.Workspace != "/code/app" ||
				offer.Launcher == "" || offer.Agent == "" || !slices.Contains(offer.AllowedModes, proto.ModeDefault) {
				e.t.Fatalf("writable option offer = %+v", offer)
			}
			return offer
		}
	}
	e.t.Fatalf("no writable option on the decision: %+v", view.Todo.Ask.Options)
	return nil
}

// confirmInApp answers the writable option as the owner's app does since #35900: that option, the mode the owner
// picked from its offer, and the offer's revision.
func (e *larkGrantEnv) confirmInApp(askedAt string) *w.TodoExecutionPermission {
	e.t.Helper()
	offer := e.writableOffer()
	rec := e.ownerHTTP(http.MethodPost, "/api/v1/todos/"+e.todoID+"/accept", map[string]any{"asked_at": askedAt,
		"option": grantWritableChoice, "execution_mode": proto.ModeDefault, "execution_revision": offer.Revision})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("app confirmation HTTP %d: %s", rec.Code, rec.Body.String())
	}
	return offer
}

// assertNeedsExplicitMode checks a Feishu press of the writable option: the card cannot carry an execution mode, and
// a new writable grant needs one for the offered target (#35900), so the press is refused with plain in-app guidance
// (not execution_permission_changed) without recording anything and the exact same Ask round stays open for the app.
func (e *larkGrantEnv) assertNeedsExplicitMode(what string, resp *botcard.CardResponse, err error) {
	e.t.Helper()
	var toast *botcard.Toast
	if resp != nil {
		toast = resp.Toast
	}
	if err != nil || toast == nil || toast.Type != "error" || !strings.Contains(toast.Content, confirmInAppText) {
		e.t.Fatalf("%s = (%+v, %v), want plain in-app confirmation refusal", what, toast, err)
	}
	if strings.Contains(toast.Content, permissionChangedText) || strings.Contains(strings.ToLower(toast.Content), "could not reach") {
		e.t.Fatalf("%s returned misleading error toast: %q", what, toast.Content)
	}
	if rows := e.decisions(); len(rows) != 0 {
		e.t.Fatalf("%s recorded decisions without an execution mode: %+v", what, rows)
	}
	e.assertAskStillOpen(e.askedAt, 0)
	e.assertExecuteBlocked("")
}

func (e *larkGrantEnv) assertAskStillOpen(origAskedAt string, origDecisions int) {
	e.t.Helper()
	wantAt, err := time.Parse(time.RFC3339Nano, origAskedAt)
	if err != nil {
		e.t.Fatalf("parse origAskedAt %q: %v", origAskedAt, err)
	}
	var asks map[string]struct {
		AskedAt    time.Time `json:"asked_at"`
		AcceptedAt time.Time `json:"accepted_at"`
		RecheckAt  time.Time `json:"recheck_at"`
	}
	ok, err := e.store.Setting(e.t.Context(), "assistant.acceptance", &asks)
	if err != nil || !ok || !asks[e.todoID].AskedAt.Equal(wantAt) || !asks[e.todoID].AcceptedAt.IsZero() || !asks[e.todoID].RecheckAt.IsZero() {
		e.t.Fatalf("expected ask %s round %s to remain open/unanswered/unrechecked, ok=%v err=%v ask=%+v", e.todoID, origAskedAt, ok, err, asks[e.todoID])
	}
	if rows := e.decisions(); len(rows) != origDecisions {
		e.t.Fatalf("decision count = %d, want %d: %+v", len(rows), origDecisions, rows)
	}
}

// assertRefusedWithoutMode is assertNeedsExplicitMode for an owner HTTP answer that names no execution mode.
func (e *larkGrantEnv) assertRefusedWithoutMode(rec *httptest.ResponseRecorder) {
	e.t.Helper()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"execution_permission_changed"`) {
		e.t.Fatalf("answer without an execution mode = HTTP %d: %s, want 409 execution_permission_changed", rec.Code, rec.Body.String())
	}
	if rows := e.decisions(); len(rows) != 0 {
		e.t.Fatalf("answer without an execution mode recorded decisions: %+v", rows)
	}
	e.assertExecuteBlocked("")
}

// assertExecuteUnlocked checks the owner's confirmed grant: card provenance bound to the offered target and mode, a
// continuation elsewhere refused, and the continuation on that target started in the confirmed mode.
func (e *larkGrantEnv) assertExecuteUnlocked(wantChoice string, offer *w.TodoExecutionPermission) {
	e.t.Helper()
	rows := e.decisions()
	if len(rows) != 1 {
		e.t.Fatalf("expected 1 recorded decision, got %+v", rows)
	}
	row := rows[0]
	if row.Choice != wantChoice || row.Source != db.DecisionCard || !row.GrantsExecute ||
		row.SourceMachine != "box" || row.SourceSession != "agent01" || !strings.HasPrefix(row.SourceMessage, "todo:decision@") ||
		row.ExecutionMode != proto.ModeDefault || row.ExecutionWorkspace != offer.Workspace || row.ExecutionRole != offer.RoleHandle ||
		row.ExecutionLauncher != offer.Launcher || row.ExecutionAgent != offer.Agent || row.ExecutionHost != offer.Host {
		e.t.Fatalf("decision provenance mismatch: %+v (offer %+v)", row, offer)
	}
	scopeRes := e.callTaskScope(row.ID)
	if scopeRes.IsError {
		e.t.Fatalf("task_scope(work_mode=execute, decision_id=%s) failed: %+v", row.ID, scopeRes)
	}
	if planRes := e.callTaskPlan("server", "codex"); !planRes.IsError || len(planRes.Content) == 0 ||
		!strings.Contains(planRes.Content[0].Text, permissionChangedText) || len(e.hub.recordedStarts()) != 0 {
		e.t.Fatalf("task_plan on a target the owner did not confirm = %+v, starts %+v", planRes, e.hub.recordedStarts())
	}
	if planRes := e.callTaskPlan("", ""); planRes.IsError {
		e.t.Fatalf("task_plan(continues=%s) on the confirmed target failed: %+v", e.todoID, planRes)
	}
	e.waitForContinuationStart("box", proto.ModeDefault)
	if start := e.hub.recordedStarts()[0]; start.params["launcher"] != offer.Launcher || start.params["cwd"] != offer.Workspace {
		e.t.Fatalf("continuation start %+v, want launcher %q in %q", start.params, offer.Launcher, offer.Workspace)
	}
}

func (e *larkGrantEnv) assertExecuteBlocked(decisionID string) {
	e.t.Helper()
	if decisionID != "" {
		scopeRes := e.callTaskScope(decisionID)
		if !scopeRes.IsError || len(scopeRes.Content) == 0 || !strings.Contains(scopeRes.Content[0].Text, "permission_escalation") {
			e.t.Fatalf("task_scope unexpectedly accepted decision %q: %+v", decisionID, scopeRes)
		}
	}
	planRes := e.callTaskPlan("server", "codex")
	if !planRes.IsError || len(planRes.Content) == 0 || !strings.Contains(planRes.Content[0].Text, "permission_escalation") {
		e.t.Fatalf("task_plan unexpectedly permitted writable continuation: %+v", planRes)
	}
	if starts := e.hub.recordedStarts(); len(starts) != 0 {
		e.t.Fatalf("refused continuation started agents: %+v", starts)
	}
}

// A verified press of the current card reaches the writable option's decision, but since #35900 a new writable grant
// needs an execution mode the owner picked for the offered target, which a Feishu card cannot carry: every such press
// is refused and records nothing, and the owner's confirmation in the app grants the confirmed target.
func TestFeishuIndividualCardOwnerDecisionProvenancePositive(t *testing.T) {
	t.Run("verified recommendation button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction recommendation button", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified explicit non-recommended option button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction explicit option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified explicit recommended option button leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice}, "", cardID, true)
		e.assertNeedsExplicitMode("FeishuAction explicit recommended option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified overflow menu option leaves the grant to the app", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{
			recommend: grantResearchChoice,
			options: []map[string]any{
				{"label": grantResearchChoice, "leads_to": "Keep inspecting read-only on box"},
				{"label": grantDeferChoice, "leads_to": "Pause until later"},
				{"label": grantAltWritable, "leads_to": "Apply hotfix on server", "grants_execute": true},
				{"label": grantWritableChoice, "leads_to": "Apply full fix on server", "grants_execute": true},
			},
		})
		encoded := url.Values{"opt": []string{grantWritableChoice}}.Encode()
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "_menu": "1"}, encoded, cardID, true)
		e.assertNeedsExplicitMode("FeishuAction overflow option", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})

	t.Run("verified reminder card in ask.Messages leaves the grant to the app", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		const reminderCard = "om_card_reminder_1"
		e.addReminderCardID(reminderCard)
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", reminderCard, true)
		e.assertNeedsExplicitMode("FeishuAction reminder card", resp, err)
		e.assertExecuteUnlocked(grantWritableChoice, e.confirmInApp(askedAt))
	})
}

func TestFeishuIndividualCardOwnerDecisionProvenanceFailClosedMatrix(t *testing.T) {
	t.Run("unverified FeishuAction recommendation button refuses and records nothing", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "verified_owner_button": true}, "", cardID, false)
		e.assertNeedsExplicitMode("unverified recommendation button", resp, err)
	})

	t.Run("unverified FeishuAction explicit option button refuses and records nothing", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice, "verified_owner_button": true}, "", cardID, false)
		e.assertNeedsExplicitMode("unverified explicit option button", resp, err)
	})

	t.Run("companion HTTP notices action route refuses writable choices and records nothing", func(t *testing.T) {
		for _, opt := range []string{"", grantWritableChoice} {
			name := "recommendation"
			rec := grantWritableChoice
			if opt != "" {
				name = "explicit_option"
				rec = grantResearchChoice
			}
			t.Run(name, func(t *testing.T) {
				e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: rec})
				var press botcard.CardAction
				press.Operator.OpenID = "ou_owner"
				press.Context.ChatID = "oc_p2p"
				press.Context.MessageID = cardID
				val := map[string]any{"a": "accept", "id": e.todoID}
				if opt != "" {
					val["opt"] = opt
				}
				press.Action.Value = val
				raw, _ := json.Marshal(press)
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/assistant/feishu/notices/action", strings.NewReader(string(raw)))
				req.Header.Set(assistant.RoleHeader, "full")
				req.Header.Set(w.PersonHeader, "1")
				recHTTP := httptest.NewRecorder()
				e.svc.ServeHTTP(recHTTP, req)
				if recHTTP.Code != http.StatusOK {
					t.Fatalf("companion action HTTP %d: %s", recHTTP.Code, recHTTP.Body.String())
				}
				var resp botcard.CardResponse
				if err := json.Unmarshal(recHTTP.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				e.assertNeedsExplicitMode("companion HTTP "+name, &resp, nil)
			})
		}
	})

	t.Run("empty Context.MessageID refuses writable choices and records nothing", func(t *testing.T) {
		for _, opt := range []string{"", grantWritableChoice} {
			name := "recommendation"
			rec := grantWritableChoice
			if opt != "" {
				name = "explicit_option"
				rec = grantResearchChoice
			}
			t.Run(name, func(t *testing.T) {
				e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: rec})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if opt != "" {
					val["opt"] = opt
				}
				resp, err := e.pressFeishuCard(val, "", "", true)
				e.assertNeedsExplicitMode("empty MessageID "+name, resp, err)
			})
		}
	})

	t.Run("historical ask with GrantsExecute=true and nil ExecutionPermission is refused", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		e.editStoredAsk(func(ask map[string]any) {
			opts, _ := ask["options"].([]any)
			for _, raw := range opts {
				if m, ok := raw.(map[string]any); ok {
					delete(m, "execution_permission")
				}
			}
		})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true)
		e.assertNeedsExplicitMode("historical nil-offer writable button", resp, err)
	})

	t.Run("closed round still returns already_handled", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		e.editStoredAsk(func(ask map[string]any) {
			ask["accepted_at"] = time.Now().UTC()
		})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
			t.Fatalf("closed round = (%+v, %v), want info already_handled", resp, err)
		}
		if rows := e.decisions(); len(rows) != 0 {
			t.Fatalf("closed round recorded decisions: %+v", rows)
		}
	})

	t.Run("explicit option with stale asked_at returns already_handled and never falls through", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		staleAt := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "opt": grantWritableChoice, "asked_at": staleAt}, "", cardID, true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
			t.Fatalf("stale asked_at opt = (%+v, %v), want info already_handled", resp, err)
		}
		if rows := e.decisions(); len(rows) != 0 {
			t.Fatalf("stale asked_at opt recorded decisions: %+v", rows)
		}
		e.assertAskStillOpen(e.askedAt, 0)
	})

	t.Run("old briefing press after Persona app confirmation returns already_handled without replaying", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		// Confirm in the Persona app first, producing a real persisted AcceptedAt + Answer receipt.
		_ = e.confirmInApp(askedAt)
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "asked_at": askedAt}, "", "om_briefing_old", true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
			t.Fatalf("old briefing press after app confirmation = (%+v, %v), want info already_handled", resp, err)
		}
		if rows := e.decisions(); len(rows) != 1 {
			t.Fatalf("old briefing press altered decisions: %+v", rows)
		}
	})

	t.Run("persisted CheckTodoAsk round conflict returns already_handled before confirm-in-app refusal", func(t *testing.T) {
		e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		e.store.mu.Lock()
		e.store.checkAskErr = db.ErrTodoStateConflict
		e.store.mu.Unlock()
		for _, tc := range []struct {
			name string
			val  map[string]any
		}{
			{"decision card button", map[string]any{"a": "accept", "id": e.todoID}},
			{"briefing quick-accept button", map[string]any{"a": "accept", "id": e.todoID, "asked_at": askedAt}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := e.pressFeishuCard(tc.val, "", cardID, true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
					t.Fatalf("%s with persisted conflict = (%+v, %v), want info already_handled", tc.name, resp, err)
				}
				if rows := e.decisions(); len(rows) != 0 {
					t.Fatalf("%s recorded decisions on persisted conflict: %+v", tc.name, rows)
				}
			})
		}
	})

	t.Run("Feishu chat reply with option letter, number, or full label for writable choice refuses and keeps round open", func(t *testing.T) {
		sendReply := func(e *larkGrantEnv, cardID, msgID, text string) {
			t.Helper()
			var ev botcard.MessageEvent
			ev.Sender.SenderID.OpenID = "ou_owner"
			ev.Sender.SenderType = "user"
			ev.Message.MessageID = msgID
			ev.Message.ParentID = cardID
			ev.Message.RootID = cardID
			ev.Message.ChatID = "oc_p2p"
			ev.Message.ChatType = "p2p"
			ev.Message.MessageType = "text"
			rawContent, _ := json.Marshal(map[string]string{"text": text})
			ev.Message.Content = string(rawContent)
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.svc.FeishuMessage(t.Context(), assistant.FeishuMessage{Event: raw}); err != nil {
				t.Fatalf("FeishuMessage(%q): %v", text, err)
			}
		}
		for _, tc := range []struct {
			name     string
			reply    string
			nilOffer bool
			check    string
			options  []map[string]any
			rec      string
		}{
			{"option letter B", "B", false, "", nil, grantResearchChoice},
			{"option number 2 on normal decision", "2", false, "", nil, grantResearchChoice},
			{"full writable label", grantWritableChoice, false, "", nil, grantResearchChoice},
			{"historical nil-offer letter B", "B", true, "", nil, grantResearchChoice},
			{
				name:  "letter B labeled Approve does not match PassPattern to accept Hold",
				reply: "B",
				rec:   "Hold",
				options: []map[string]any{
					{"label": "Hold", "leads_to": "Stay read-only"},
					{"label": "Approve", "leads_to": "Apply writable fix on server", "grants_execute": true},
				},
			},
			{
				name:  "number 2 labeled Approve does not match PassPattern to accept Hold",
				reply: "2",
				rec:   "Hold",
				options: []map[string]any{
					{"label": "Hold", "leads_to": "Stay read-only"},
					{"label": "Approve", "leads_to": "Apply writable fix on server", "grants_execute": true},
				},
			},
			{
				name:  "option number 2 on periodic check Ask.Check refuses writable option",
				reply: "2",
				check: "daily_check",
				rec:   grantResearchChoice,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: tc.rec, options: tc.options})
				if tc.nilOffer || tc.check != "" {
					e.editStoredAsk(func(ask map[string]any) {
						if tc.nilOffer {
							opts, _ := ask["options"].([]any)
							for _, raw := range opts {
								if m, ok := raw.(map[string]any); ok {
									delete(m, "execution_permission")
								}
							}
						}
						if tc.check != "" {
							ask["check"] = tc.check
						}
					})
				}
				sendReply(e, cardID, "om_reply_opt_"+tc.name, tc.reply)
				waitUntil(t, "option reply note sent", func() bool {
					e.hub.mu.Lock()
					defer e.hub.mu.Unlock()
					return len(e.hub.notes) > 0
				})
				e.hub.mu.Lock()
				note := strings.Join(e.hub.notes, "\n")
				sends := slices.Clone(e.hub.sends)
				e.hub.mu.Unlock()
				if !strings.Contains(note, confirmInAppText) {
					t.Fatalf("reply %q note = %q, want %q", tc.reply, note, confirmInAppText)
				}
				if len(sends) != 0 {
					t.Fatalf("writable reply %q unexpectedly forwarded to supervisor: %+v", tc.reply, sends)
				}
				e.assertAskStillOpen(askedAt, 0)
				e.assertExecuteBlocked("")
			})
		}

		// Non-writable option reply ("A" / label) remains actionable and records a non-writable decision.
		t.Run("non-writable option letter A still records decision", func(t *testing.T) {
			e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
			sendReply(e, cardID, "om_reply_non_writable_A", "A")
			waitUntil(t, "non-writable decision recorded", func() bool {
				return len(e.decisions()) == 1
			})
			rows := e.decisions()
			if rows[0].GrantsExecute || rows[0].Choice != grantResearchChoice {
				t.Fatalf("non-writable letter A decision = %+v", rows[0])
			}
		})

		// Free-text discussion on a conclusion card reaches the supervisor asynchronously while keeping the ask open.
		t.Run("free-text discussion reaches supervisor without confirm-in-app block", func(t *testing.T) {
			e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
			const freeText = "Wait until QA verifies staging tomorrow."
			sendReply(e, cardID, "om_reply_free", freeText)
			waitUntil(t, "free-text discussion delivered to supervisor", func() bool {
				e.hub.mu.Lock()
				defer e.hub.mu.Unlock()
				return len(e.hub.sends) > 0
			})
			e.hub.mu.Lock()
			note := strings.Join(e.hub.notes, "\n")
			delivered := strings.Join(e.hub.sends, "\n")
			e.hub.mu.Unlock()
			if !strings.Contains(delivered, freeText) {
				t.Fatalf("supervisor sends = %q, want %q", delivered, freeText)
			}
			if strings.Contains(note, confirmInAppText) {
				t.Fatalf("free-text discussion unexpectedly got confirm-in-app note: %q", note)
			}
			e.assertAskStillOpen(askedAt, 0)
		})

		// Ambiguous replies and signed numbers must never fall through to PassPattern or record a decision.
		for _, tc := range []struct {
			name    string
			reply   string
			rec     string
			check   string
			options []map[string]any
		}{
			{
				name:  "ambiguous 2 vs 2. on normal decision records nothing",
				reply: "2",
				rec:   "2",
				options: []map[string]any{
					{"label": "2", "leads_to": "Option 2"},
					{"label": "2.", "leads_to": "Option 2 dot", "grants_execute": true},
				},
			},
			{
				name:  "ambiguous 2 vs 2. on periodic check records nothing",
				reply: "2",
				rec:   "2",
				check: "daily_check",
				options: []map[string]any{
					{"label": "2", "leads_to": "Option 2"},
					{"label": "2.", "leads_to": "Option 2 dot", "grants_execute": true},
				},
			},
			{
				name:  "ambiguous Approve vs Approve! does not accept Hold via PassPattern",
				reply: "Approve",
				rec:   "Hold",
				options: []map[string]any{
					{"label": "Hold", "leads_to": "Stay read-only"},
					{"label": "Approve", "leads_to": "Apply fix", "grants_execute": true},
					{"label": "Approve!", "leads_to": "Apply urgent fix"},
				},
			},
			{
				name:  "signed +1 is not treated as option 1",
				reply: "+1",
				rec:   grantResearchChoice,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: tc.rec, options: tc.options})
				if tc.check != "" {
					e.editStoredAsk(func(ask map[string]any) { ask["check"] = tc.check })
				}
				sendReply(e, cardID, "om_reply_ambig_"+tc.name, tc.reply)
				if tc.reply != "+1" {
					waitUntil(t, "ambiguous reply note sent", func() bool {
						e.hub.mu.Lock()
						defer e.hub.mu.Unlock()
						return len(e.hub.notes) > 0
					})
				} else {
					waitUntil(t, "signed +1 routed as discussion", func() bool {
						e.hub.mu.Lock()
						defer e.hub.mu.Unlock()
						return len(e.hub.sends) > 0
					})
				}
				e.assertAskStillOpen(askedAt, 0)
			})
		}

		// Outside non-writable decision replying "B" must expand to option B's display label ("Publish").
		t.Run("outside non-writable decision reply B expands to Publish", func(t *testing.T) {
			e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
			rev := false
			rawReq, err := json.Marshal(w.OutsideDecisionRequest{
				Ref:           "nightly-r5-check",
				Title:         "Publish nightly build?",
				Background:    "Checks passed.",
				WhyOwner:      "only_owner_knows",
				Recommend:     "Hold",
				CostOfWaiting: "Next nightly waits.",
				Reversible:    &rev,
				Options: []w.OutsideDecisionOption{
					{Label: "Publish", LeadsTo: "Users receive build"},
					{Label: "Hold", LeadsTo: "No build goes out"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/decisions", strings.NewReader(string(rawReq)))
			req.Header.Set(assistant.RoleHeader, "extension")
			req.Header.Set(w.ExtensionHeader, "nightly")
			rec := httptest.NewRecorder()
			e.svc.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("raise outside decision HTTP %d: %s", rec.Code, rec.Body.String())
			}
			var raised w.OutsideDecisionReply
			if err := json.Unmarshal(rec.Body.Bytes(), &raised); err != nil || raised.Decision == nil {
				t.Fatalf("decode outside decision: %v %s", err, rec.Body.String())
			}
			const outCardID = "om_card_outside_r5"
			var asks map[string]map[string]any
			if ok, err := e.store.Setting(t.Context(), "assistant.acceptance", &asks); err != nil || !ok || asks[string(raised.Decision.AskTodoID)] == nil {
				t.Fatalf("missing outside ask %s: ok=%v err=%v", raised.Decision.AskTodoID, ok, err)
			}
			asks[string(raised.Decision.AskTodoID)]["message_id"] = outCardID
			asks[string(raised.Decision.AskTodoID)]["messages"] = []any{outCardID}
			if err := e.store.PutSetting(t.Context(), "assistant.acceptance", asks); err != nil {
				t.Fatal(err)
			}
			e.svc = newService(assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.store }, Logf: safeTestLogf(t)})
			t.Cleanup(e.svc.Close)
			sendReply(e, outCardID, "om_reply_outside_B", "B")
			waitUntil(t, "outside decision answered", func() bool {
				pollReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/decisions/"+string(raised.Decision.ID), nil)
				pollReq.Header.Set(assistant.RoleHeader, "extension")
				pollReq.Header.Set(w.ExtensionHeader, "nightly")
				pollRec := httptest.NewRecorder()
				e.svc.ServeHTTP(pollRec, pollReq)
				var polled w.OutsideDecisionReply
				_ = json.Unmarshal(pollRec.Body.Bytes(), &polled)
				return polled.Decision != nil && polled.Decision.State == w.OutsideDecisionAnswered
			})
			pollReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/decisions/"+string(raised.Decision.ID), nil)
			pollReq.Header.Set(assistant.RoleHeader, "extension")
			pollReq.Header.Set(w.ExtensionHeader, "nightly")
			pollRec := httptest.NewRecorder()
			e.svc.ServeHTTP(pollRec, pollReq)
			var polled w.OutsideDecisionReply
			if err := json.Unmarshal(pollRec.Body.Bytes(), &polled); err != nil || polled.Decision == nil || polled.Decision.Answer == nil {
				t.Fatalf("poll outside decision: %v %s", err, pollRec.Body.String())
			}
			if got := polled.Decision.Answer.Text; got != "Publish" {
				t.Fatalf("outside decision Answer.Text = %q (Option=%q), want %q", got, polled.Decision.Answer.Option, "Publish")
			}
		})
	})

	t.Run("real posted Feishu card with publicURL emits exactly one deduplicated open_url button", func(t *testing.T) {
		e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice, publicURL: "https://hub.example"})
		e.hub.mu.Lock()
		posts := slices.Clone(e.hub.postedCards)
		e.hub.mu.Unlock()
		if len(posts) == 0 {
			t.Fatal("expected at least one FeishuPost card")
		}
		var payload struct {
			Card string `json:"card"`
		}
		if err := json.Unmarshal([]byte(posts[len(posts)-1]), &payload); err != nil {
			t.Fatal(err)
		}
		cardJSON := payload.Card
		if err := botcard.ValidateOverflowActions(cardJSON); err != nil {
			t.Fatalf("ValidateOverflowActions failed: %v\n%s", err, cardJSON)
		}
		wantURL := "https://hub.example/todos/" + e.todoID
		var root any
		if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
			t.Fatal(err)
		}
		openCount, mdLinks := 0, 0
		var walk func(any)
		walk = func(node any) {
			switch v := node.(type) {
			case map[string]any:
				if v["tag"] == "markdown" {
					if content, _ := v["content"].(string); strings.Contains(content, "]("+wantURL+")") {
						mdLinks += strings.Count(content, "]("+wantURL+")")
					}
				}
				if v["tag"] == "button" {
					behaviors, _ := v["behaviors"].([]any)
					for _, b := range behaviors {
						bm, _ := b.(map[string]any)
						if bm["type"] == "open_url" && bm["default_url"] == wantURL {
							openCount++
						}
					}
				}
				for _, child := range v {
					walk(child)
				}
			case []any:
				for _, child := range v {
					walk(child)
				}
			}
		}
		walk(root)
		if openCount != 1 || mdLinks != 0 {
			t.Fatalf("posted card with publicURL emitted openCount=%d mdLinks=%d for %s, want 1 and 0:\n%s", openCount, mdLinks, wantURL, cardJSON)
		}
		if strings.Contains(cardJSON, "Reply to this: “OK”") || strings.Contains(cardJSON, "Take the recommendation") {
			t.Fatalf("posted writable card still offers OK/take recommendation: %s", cardJSON)
		}
	})

	t.Run("recheck round still returns already_handled", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		e.editStoredAsk(func(ask map[string]any) {
			ask["recheck_at"] = time.Now().UTC()
		})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", cardID, true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
			t.Fatalf("recheck round = (%+v, %v), want info already_handled", resp, err)
		}
		if rows := e.decisions(); len(rows) != 0 {
			t.Fatalf("recheck round recorded decisions: %+v", rows)
		}
	})

	t.Run("real posted Feishu card JSON omits writable callbacks and OK hint", func(t *testing.T) {
		extractCardJSON := func(t *testing.T, postRaw string) string {
			t.Helper()
			var payload struct {
				Card string `json:"card"`
			}
			if err := json.Unmarshal([]byte(postRaw), &payload); err != nil {
				t.Fatalf("decode FeishuPost params: %v", err)
			}
			if !strings.HasPrefix(strings.TrimSpace(payload.Card), "{") {
				t.Fatalf("expected CardKit JSON object string, got: %q", payload.Card)
			}
			return payload.Card
		}
		walkCard := func(t *testing.T, cardJSON string, fn func(map[string]any)) {
			t.Helper()
			var root any
			if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
				t.Fatalf("unmarshal CardKit JSON: %v\n%s", err, cardJSON)
			}
			var visit func(any)
			visit = func(node any) {
				switch v := node.(type) {
				case map[string]any:
					fn(v)
					for _, child := range v {
						visit(child)
					}
				case []any:
					for _, child := range v {
						visit(child)
					}
				}
			}
			visit(root)
		}
		assertNoWritableCallbacks := func(t *testing.T, cardJSON string) {
			t.Helper()
			if err := botcard.ValidateOverflowActions(cardJSON); err != nil {
				t.Fatalf("ValidateOverflowActions failed on posted card: %v\n%s", err, cardJSON)
			}
			walkCard(t, cardJSON, func(m map[string]any) {
				if m["tag"] == "overflow" {
					opts, _ := m["options"].([]any)
					for _, rawOpt := range opts {
						optMap, _ := rawOpt.(map[string]any)
						qStr, _ := optMap["value"].(string)
						vals, _ := url.ParseQuery(qStr)
						if vals.Get("opt") == grantWritableChoice {
							t.Fatalf("writable option leaked into overflow menu: %s", cardJSON)
						}
					}
				}
				if m["tag"] == "button" {
					behaviors, _ := m["behaviors"].([]any)
					for _, b := range behaviors {
						bm, _ := b.(map[string]any)
						if bm["type"] == "callback" {
							val, _ := bm["value"].(map[string]any)
							if val["a"] == "accept" && (val["opt"] == nil || val["opt"] == grantWritableChoice) {
								t.Fatalf("doomed callback button found in posted card: %v", m)
							}
						}
					}
				}
			})
		}

		e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		e.hub.mu.Lock()
		posts := slices.Clone(e.hub.postedCards)
		e.hub.mu.Unlock()
		if len(posts) == 0 {
			t.Fatal("expected at least one FeishuPost card")
		}
		cardJSON := extractCardJSON(t, posts[len(posts)-1])
		assertNoWritableCallbacks(t, cardJSON)
		if strings.Contains(cardJSON, "Reply to this: “OK”") || strings.Contains(cardJSON, "Take the recommendation") {
			t.Fatalf("posted writable card still offers OK/take recommendation: %s", cardJSON)
		}
		if !strings.Contains(cardJSON, "Persona app") {
			t.Fatalf("posted writable card without public URL missing plain Persona app guidance: %s", cardJSON)
		}

		// Negative control: prove ValidateOverflowActions catches an invalid overflow option.
		badOverflow := `{"schema":"2.0","body":{"elements":[{"tag":"overflow","options":[{"text":{"tag":"plain_text","content":"Bad"},"url":"https://hub.example/bad"}],"behaviors":[{"type":"callback","value":{"a":"accept"}}]}]}}`
		if err := botcard.ValidateOverflowActions(badOverflow); err == nil {
			t.Fatal("ValidateOverflowActions failed to reject invalid overflow card")
		}
	})

	t.Run("grants_execute=false option never grants execute even when verified", func(t *testing.T) {
		for _, tc := range []struct {
			name, recommend, opt string
		}{
			{"recommended read-only option", grantResearchChoice, ""},
			{"explicit read-only option", grantWritableChoice, grantResearchChoice},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: tc.recommend})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if tc.opt != "" {
					val["opt"] = tc.opt
				}
				resp, err := e.pressFeishuCard(val, "", cardID, true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
					t.Fatalf("unexpected response: (%+v, %v)", resp, err)
				}
				rows := e.decisions()
				if len(rows) != 1 || rows[0].Source != db.DecisionCard || rows[0].GrantsExecute {
					t.Fatalf("read-only option gained execute grant: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})

	t.Run("briefing shortcut button refuses writable recommendation and records nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			withOpt   bool
			useCardID bool
		}{
			{"briefing accept button", false, false},
			{"crafted opt plus asked_at on current card", true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, cardID, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
				val := map[string]any{"a": "accept", "id": e.todoID, "asked_at": askedAt}
				if tc.withOpt {
					val["opt"] = grantWritableChoice
				}
				mid := "om_briefing_card"
				if tc.useCardID {
					mid = cardID
				}
				resp, err := e.pressFeishuCard(val, "", mid, true)
				e.assertNeedsExplicitMode("briefing "+tc.name, resp, err)
			})
		}
	})

	t.Run("Feishu chat text reply OK refuses writable recommendation and records nothing", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		var ev botcard.MessageEvent
		ev.Sender.SenderID.OpenID = "ou_owner"
		ev.Sender.SenderType = "user"
		ev.Message.MessageID = "om_reply_ok"
		ev.Message.ParentID = cardID
		ev.Message.RootID = cardID
		ev.Message.ChatID = "oc_p2p"
		ev.Message.ChatType = "p2p"
		ev.Message.MessageType = "text"
		ev.Message.Content = `{"text":"OK"}`
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.svc.FeishuMessage(t.Context(), assistant.FeishuMessage{Event: raw}); err != nil {
			t.Fatalf("FeishuMessage reply OK: %v", err)
		}
		waitUntil(t, "chat text reply sends in-app guidance", func() bool {
			e.hub.mu.Lock()
			defer e.hub.mu.Unlock()
			return len(e.hub.notes) > 0
		})
		e.hub.mu.Lock()
		note := strings.Join(e.hub.notes, "\n")
		e.hub.mu.Unlock()
		if !strings.Contains(note, confirmInAppText) {
			t.Fatalf("reply OK note = %q, want %q", note, confirmInAppText)
		}
		e.assertAskStillOpen(e.askedAt, 0)
		e.assertExecuteBlocked("")
	})

	// A batch confirm never accepts a recommendation that grants execution, even for historical asks with reversible=true.
	t.Run("Feishu batch card action never grants execute", func(t *testing.T) {
		withDefault := decisionSeed{recommend: grantResearchChoice, reversible: true, deadline: "2h"}
		for _, tc := range []struct {
			name     string
			seed     decisionSeed
			earlier  bool // kept from a version that gave a recommended grant a default
			option   string
			toast    string
			recorded bool
		}{
			{"recommends the grant, kept with a default", decisionSeed{recommend: grantWritableChoice}, true, grantWritableChoice, "warning", false},
			{"recommends the grant", decisionSeed{recommend: grantWritableChoice}, false, grantWritableChoice, "warning", false},
			{"names a grant that is not recommended", withDefault, false, grantWritableChoice, "warning", false},
			{"recommends no grant", withDefault, false, grantResearchChoice, "success", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, _, askedAt := newLarkGrantEnv(t, tc.seed)
				if tc.earlier {
					e.editStoredAsk(func(ask map[string]any) {
						ask["reversible"], ask["deadline"] = true, time.Now().UTC().Add(2*time.Hour)
					})
				}
				items, _ := json.Marshal([]map[string]string{{
					"todo_id":           e.todoID,
					"option":            tc.option,
					"expected_ask_id":   "todo:decision@" + askedAt,
					"expected_asked_at": askedAt,
				}})
				resp, err := e.pressFeishuCard(map[string]any{
					"a":     "batch_decide",
					"label": "Batch confirm",
					"items": string(items),
				}, "", "om_batch_card", true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != tc.toast {
					t.Fatalf("batch_decide response = (%+v, %v), want %s", resp, err, tc.toast)
				}
				rows := e.decisions()
				if !tc.recorded {
					if len(rows) != 0 {
						t.Fatalf("a refused batch confirm recorded decisions: %+v", rows)
					}
					if !strings.Contains(resp.Toast.Content, confirmInAppText) {
						t.Fatalf("batch_decide toast = %q, want %q", resp.Toast.Content, confirmInAppText)
					}
					if resp.Card == nil {
						t.Fatal("batch_decide response missing result card")
					}
					cardRaw, _ := json.Marshal(resp.Card.Data)
					if !strings.Contains(string(cardRaw), confirmInAppText) {
						t.Fatalf("batch_decide result card missing %q: %s", confirmInAppText, cardRaw)
					}
					e.assertAskStillOpen(askedAt, 0)
					e.assertExecuteBlocked("")
					return
				}
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("Feishu batch card gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}

		t.Run("multi-item all-writable batch returns exact in-app toast and deduplicated todoURL links", func(t *testing.T) {
			e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice, publicURL: "https://hub.example"})
			secondID := "todo_exec_grant_2"
			now := time.Now().UTC()
			if err := e.store.CreateTodo(t.Context(), db.TodoRow{
				ID: secondID, Title: "Second writable task", Origin: "m1", ItemType: db.ItemTypeTask, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := e.store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: secondID, Supervisor: "m1", State: "pending_review", Reviews: json.RawMessage(`[]`), UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			e.svc = newService(assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.store }, Logf: safeTestLogf(t)})
			t.Cleanup(e.svc.Close)
			e2 := &larkGrantEnv{t: t, svc: e.svc, store: e.store, hub: e.hub, todoID: secondID}
			_, askedAt2 := e2.raiseDecision(decisionSeed{recommend: grantWritableChoice})
			items, _ := json.Marshal([]map[string]string{
				{"todo_id": e.todoID, "option": grantWritableChoice, "expected_ask_id": "todo:decision@" + askedAt, "expected_asked_at": askedAt},
				{"todo_id": secondID, "option": grantWritableChoice, "expected_ask_id": "todo:decision@" + askedAt2, "expected_asked_at": askedAt2},
			})
			resp, err := e.pressFeishuCard(map[string]any{"a": "batch_decide", "label": "Batch writable", "items": string(items)}, "", "om_batch_multi", true)
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != confirmInAppText {
				t.Fatalf("multi all-writable batch = (%+v, %v), want warning %q", resp, err, confirmInAppText)
			}
			if resp.Card == nil {
				t.Fatal("multi all-writable batch missing result card")
			}
			cardRaw, _ := json.Marshal(resp.Card.Data)
			cardStr := string(cardRaw)
			if count := strings.Count(cardStr, confirmInAppText); count < 2 {
				t.Fatalf("result card should cite %q for both items (got %d): %s", confirmInAppText, count, cardStr)
			}
			for _, id := range []string{e.todoID, secondID} {
				wantURL := "https://hub.example/todos/" + id
				if c := strings.Count(cardStr, "]("+wantURL+")"); c != 1 {
					t.Fatalf("batch result card linked %s %d times in markdown, want strictly 1:\n%s", wantURL, c, cardStr)
				}
			}
			e.assertAskStillOpen(askedAt, 0)
			e2.assertAskStillOpen(askedAt2, 0)
		})

		t.Run("all-stale and persisted-conflict batch callbacks return already_handled", func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				conflict bool
				multi    bool
			}{
				{"single stale item", false, false},
				{"multi stale items", false, true},
				{"persisted round conflict", true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
					if tc.conflict {
						e.store.mu.Lock()
						e.store.checkAskErr = db.ErrTodoStateConflict
						e.store.mu.Unlock()
					} else {
						e.editStoredAsk(func(ask map[string]any) {
							ask["accepted_at"] = time.Now().UTC()
						})
					}
					batchItems := []map[string]string{{
						"todo_id": e.todoID, "option": grantWritableChoice,
						"expected_ask_id": "todo:decision@" + askedAt, "expected_asked_at": askedAt,
					}}
					if tc.multi {
						batchItems = append(batchItems, map[string]string{
							"todo_id": "todo_missing_stale", "option": grantWritableChoice,
							"expected_ask_id": "todo:decision@" + askedAt, "expected_asked_at": askedAt,
						})
					}
					rawItems, _ := json.Marshal(batchItems)
					resp, err := e.pressFeishuCard(map[string]any{"a": "batch_decide", "label": "Batch stale", "items": string(rawItems)}, "", "om_batch_stale", true)
					if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || !strings.Contains(strings.ToLower(resp.Toast.Content), "already") {
						t.Fatalf("%s batch = (%+v, %v), want info already_handled", tc.name, resp, err)
					}
					if rows := e.decisions(); len(rows) != 0 {
						t.Fatalf("%s recorded decisions: %+v", tc.name, rows)
					}
				})
			}
		})

		t.Run("mixed batch confirms non-writable item and keeps writable item open with exact reason", func(t *testing.T) {
			e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
			safeID := "todo_exec_safe_2"
			now := time.Now().UTC()
			if err := e.store.CreateTodo(t.Context(), db.TodoRow{
				ID: safeID, Title: "Safe routine decision", Origin: "m1", ItemType: db.ItemTypeTask, CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := e.store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: safeID, Supervisor: "m1", State: "pending_review", Reviews: json.RawMessage(`[]`), UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			e.svc = newService(assistant.Options{Hub: e.hub, Store: func() assistant.Store { return e.store }, Logf: safeTestLogf(t)})
			t.Cleanup(e.svc.Close)
			eSafe := &larkGrantEnv{t: t, svc: e.svc, store: e.store, hub: e.hub, todoID: safeID}
			_, askedAtSafe := eSafe.raiseDecision(decisionSeed{recommend: grantResearchChoice, reversible: true, deadline: "2h"})
			items, _ := json.Marshal([]map[string]string{
				{"todo_id": safeID, "option": grantResearchChoice, "expected_ask_id": "todo:decision@" + askedAtSafe, "expected_asked_at": askedAtSafe},
				{"todo_id": e.todoID, "option": grantWritableChoice, "expected_ask_id": "todo:decision@" + askedAt, "expected_asked_at": askedAt},
			})
			resp, err := e.pressFeishuCard(map[string]any{"a": "batch_decide", "label": "Batch mixed", "items": string(items)}, "", "om_batch_mixed", true)
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || !strings.Contains(resp.Toast.Content, "1") {
				t.Fatalf("mixed batch = (%+v, %v), want partial warning toast", resp, err)
			}
			if resp.Card == nil {
				t.Fatal("mixed batch missing result card")
			}
			cardRaw, _ := json.Marshal(resp.Card.Data)
			if !strings.Contains(string(cardRaw), confirmInAppText) {
				t.Fatalf("mixed batch result card missing %q: %s", confirmInAppText, cardRaw)
			}
			e.assertAskStillOpen(askedAt, 0)
			if safeRows := eSafe.decisions(); len(safeRows) != 1 || safeRows[0].GrantsExecute {
				t.Fatalf("safe item decisions = %+v, want 1 non-writable decision", safeRows)
			}
		})
	})

	t.Run("stale or wrong Context.MessageID is rejected without recording", func(t *testing.T) {
		for _, tc := range []struct {
			name, recommend, opt string
		}{
			{"wrong card recommendation button", grantWritableChoice, ""},
			{"wrong card explicit option button", grantResearchChoice, grantWritableChoice},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, _, _ := newLarkGrantEnv(t, decisionSeed{recommend: tc.recommend})
				val := map[string]any{"a": "accept", "id": e.todoID}
				if tc.opt != "" {
					val["opt"] = tc.opt
				}
				resp, err := e.pressFeishuCard(val, "", "om_stale_card", true)
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
					t.Fatalf("stale card response = (%+v, %v), want info/already_handled", resp, err)
				}
				if rows := e.decisions(); len(rows) != 0 {
					t.Fatalf("stale card unexpectedly recorded decisions: %+v", rows)
				}
				e.assertExecuteBlocked("")
			})
		}

		t.Run("superseded round 1 card pressed after round 2 replaces it", func(t *testing.T) {
			e, round1Card, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
			// Round 2 is a new round: the supervisor sent the work back after asking round 1. Raised again in the same
			// round, the decision would be a repeat of the card still waiting.
			if res := e.svc.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "m1",
				Arguments: json.RawMessage(`{"todo_id":"` + e.todoID + `","verdict":"rework","note":"Narrow the fix to the refresh path."}`)}); res.IsError {
				t.Fatalf("rework: %+v", res)
			}
			round2Card, _ := e.raiseDecision(decisionSeed{recommend: grantWritableChoice})
			if round1Card == round2Card {
				t.Fatalf("expected distinct card IDs across rounds: %q", round1Card)
			}
			resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID}, "", round1Card, true)
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
				t.Fatalf("superseded card response = (%+v, %v), want info/already_handled", resp, err)
			}
			if rows := e.decisions(); len(rows) != 0 {
				t.Fatalf("superseded round 1 card recorded decision: %+v", rows)
			}
			e.assertExecuteBlocked("")
		})
	})

	t.Run("resp button never grants execute", func(t *testing.T) {
		e, cardID, _ := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		resp, err := e.pressFeishuCard(map[string]any{"a": "accept", "id": e.todoID, "resp": "decide_yourself"}, "", cardID, true)
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("resp button response = (%+v, %v)", resp, err)
		}
		if rows := e.decisions(); len(rows) != 0 {
			t.Fatalf("resp button unexpectedly recorded decisions: %+v", rows)
		}
		e.assertExecuteBlocked("")
	})
}

func TestHTTPOwnerDecisionRoutesProvenanceAudit(t *testing.T) {
	postJSON := func(t *testing.T, svc *assistant.Service, path string, body map[string]any, role, person, ext string) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(string(raw)))
		if role != "" {
			req.Header.Set(assistant.RoleHeader, role)
		}
		if person != "" {
			req.Header.Set(w.PersonHeader, person)
		}
		if ext != "" {
			req.Header.Set(assistant.ExtensionHeader, ext)
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}

	// Since #35900 an owner answer to the writable option names the mode the owner picked from its offer and the offer's
	// revision; one without them is refused with nothing recorded, and only the confirmed answer grants.
	t.Run("owner accept route 1-click recommendation needs the explicit option and mode", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantWritableChoice})
		path := "/api/v1/todos/" + e.todoID + "/accept"
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt}, "full", "1", ""))
		offer := e.writableOffer()
		// A mode belongs to the option it was picked for: the 1-click accept cannot carry one.
		if rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "execution_mode": proto.ModeDefault,
			"execution_revision": offer.Revision}, "full", "1", ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("1-click accept with a mode = HTTP %d: %s, want 400", rec.Code, rec.Body.String())
		}
		rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("accept HTTP %d: %s", rec.Code, rec.Body.String())
		}
		e.assertExecuteUnlocked(grantWritableChoice, offer)
	})

	t.Run("owner accept route explicit option preserves card grant with its confirmed mode", func(t *testing.T) {
		e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
		path := "/api/v1/todos/" + e.todoID + "/accept"
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice}, "full", "1", ""))
		offer := e.writableOffer()
		e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": "stale-" + offer.Revision}, "full", "1", ""))
		rec := postJSON(t, e.svc, path, map[string]any{"asked_at": askedAt, "option": grantWritableChoice,
			"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("accept HTTP %d: %s", rec.Code, rec.Body.String())
		}
		e.assertExecuteUnlocked(grantWritableChoice, offer)
	})

	t.Run("owner asks answer route recommended and non-recommended options preserve card grant with its confirmed mode", func(t *testing.T) {
		for _, recChoice := range []string{grantWritableChoice, grantResearchChoice} {
			t.Run("recommend="+recChoice, func(t *testing.T) {
				e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: recChoice})
				path := "/api/v1/todos/" + e.todoID + "/asks/todo:decision@" + askedAt + "/answer"
				e.assertRefusedWithoutMode(postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice}, "full", "1", ""))
				offer := e.writableOffer()
				rec := postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice,
					"execution_mode": proto.ModeDefault, "execution_revision": offer.Revision}, "full", "1", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("asks answer HTTP %d: %s", rec.Code, rec.Body.String())
				}
				e.assertExecuteUnlocked(grantWritableChoice, offer)
			})
		}
	})

	t.Run("non-person, extension, and read-only HTTP callers cannot mint execute grant", func(t *testing.T) {
		for _, tc := range []struct {
			name, role, person, ext string
			wantStatus              int
		}{
			{"missing person header", "full", "", "", http.StatusOK},
			{"extension header", "full", "1", "ext_1", http.StatusOK},
			{"read-only device", "read", "1", "", http.StatusForbidden},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, _, askedAt := newLarkGrantEnv(t, decisionSeed{recommend: grantResearchChoice})
				path := "/api/v1/todos/" + e.todoID + "/asks/todo:decision@" + askedAt + "/answer"
				rec := postJSON(t, e.svc, path, map[string]any{"option": grantWritableChoice}, tc.role, tc.person, tc.ext)
				if rec.Code != tc.wantStatus {
					t.Fatalf("HTTP %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
				}
				rows := e.decisions()
				if tc.wantStatus == http.StatusForbidden {
					if len(rows) != 0 {
						t.Fatalf("read-only caller wrote decision: %+v", rows)
					}
					e.assertExecuteBlocked("")
					return
				}
				if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].GrantsExecute {
					t.Fatalf("untrusted HTTP caller gained card provenance: %+v", rows)
				}
				e.assertExecuteBlocked(rows[0].ID)
			})
		}
	})
}
