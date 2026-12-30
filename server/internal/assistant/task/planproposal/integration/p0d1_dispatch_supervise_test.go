package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type p0d1TodoWritesStub interface {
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
	SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}

// p0d1MemStore is a self-contained in-memory store supporting todos, supervision, review
// transactions, plans, briefs, and feed entries for P0D1 dispatch/supervision integration tests.
type p0d1MemStore struct {
	*platformtest.MemStore
	p0d1TodoWritesStub
	mu     sync.Mutex
	todos  map[string]db.TodoRow
	sups   map[string]db.TodoSupervisionRow
	agents []db.TodoAgentRow
	plans  map[string]db.TaskPlanRow
	briefs map[string]db.TaskBriefRow
	links  map[string]db.TaskBriefTodoRow
	feed   []db.FeedRow
}

func newP0D1MemStore() *p0d1MemStore {
	return &p0d1MemStore{
		MemStore: &platformtest.MemStore{},
		todos:    map[string]db.TodoRow{},
		sups:     map[string]db.TodoSupervisionRow{},
		plans:    map[string]db.TaskPlanRow{},
		briefs:   map[string]db.TaskBriefRow{},
		links:    map[string]db.TaskBriefTodoRow{},
	}
}

func (s *p0d1MemStore) seedOriginBrief(t *testing.T, todoID string, origin briefs.BriefRecord) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	briefID := "brief_" + todoID
	rec := origin
	rec.ID = briefID
	rawBrief, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.briefs[briefID] = db.TaskBriefRow{
		ID:        briefID,
		Brief:     rawBrief,
		State:     json.RawMessage(`{}`),
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.links[todoID] = db.TaskBriefTodoRow{
		TodoID:   todoID,
		BriefID:  briefID,
		LinkedAt: now,
	}
	s.mu.Unlock()
}

func (s *p0d1MemStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoRow, 0, len(s.todos))
	for _, r := range s.todos {
		out = append(out, r)
	}
	return out, nil
}

func (s *p0d1MemStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (s *p0d1MemStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	s.mu.Lock()
	s.todos[row.ID] = row
	s.mu.Unlock()
	return nil
}

func (s *p0d1MemStore) UpdateTodo(_ context.Context, id string, title, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if title != nil {
		r.Title = *title
	}
	if notes != nil {
		r.Notes = *notes
	}
	if done != nil {
		if *done {
			r.DoneAt = &updatedAt
		} else {
			r.DoneAt = nil
		}
	}
	r.UpdatedAt = updatedAt
	s.todos[id] = r
	cp := r
	return &cp, nil
}

func (s *p0d1MemStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) { return nil, nil }
func (s *p0d1MemStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (s *p0d1MemStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (s *p0d1MemStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *p0d1MemStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return true, nil
}
func (s *p0d1MemStore) EditTodo(_ context.Context, id string, _ db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.UpdatedAt = updatedAt
	s.todos[id] = r
	cp := r
	return &cp, nil
}
func (s *p0d1MemStore) UnlinkTodoAgent(_ context.Context, todoID, machineID, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.agents[:0]
	for _, a := range s.agents {
		if a.TodoID == todoID && a.MachineID == machineID && a.SessionID == sessionID {
			continue
		}
		out = append(out, a)
	}
	s.agents = out
	return nil
}
func (s *p0d1MemStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}

func (s *p0d1MemStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *p0d1MemStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID,
		Title: title, Cwd: cwd, Agent: agent, StartError: startError,
		Source: source, Via: via, LinkedAt: linkedAt,
	})
	return nil, nil
}

func (s *p0d1MemStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.sups))
	for _, r := range s.sups {
		out = append(out, r)
	}
	return out, nil
}

func (s *p0d1MemStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	s.sups[row.TodoID] = row
	s.mu.Unlock()
	return nil
}

type p0d1ReviewTxReads struct{ s *p0d1MemStore }

func (r p0d1ReviewTxReads) TodoRowForReview(_ context.Context, todoID string) (db.TodoRow, bool, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	row, ok := r.s.todos[todoID]
	return row, ok, nil
}

func (r p0d1ReviewTxReads) TodoSupervisionForReview(_ context.Context, todoID string) (db.TodoSupervisionRow, bool, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	sup, ok := r.s.sups[todoID]
	return sup, ok, nil
}

func (r p0d1ReviewTxReads) TodoDecisionsForReview(_ context.Context, todoID string) ([]db.TodoDecisionRow, error) {
	return nil, nil
}

func (s *p0d1MemStore) ReviewTodo(
	ctx context.Context,
	id, reason string,
	accepted bool,
	at time.Time,
	review *db.TodoSupervisionRow,
	notice *db.FeedRow,
	expected db.TodoReviewGuard,
	guard func() error,
) (*db.TodoRow, bool, error) {
	if expected.CheckTx != nil {
		if err := expected.CheckTx(ctx, p0d1ReviewTxReads{s}); err != nil {
			return nil, false, err
		}
	}
	if guard != nil {
		if err := guard(); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	doneBy := db.DoneByReview
	if !accepted {
		doneBy = db.DoneByCancelled
	}
	row.DoneAt = &at
	row.DoneBy = doneBy
	row.DoneReason = reason
	row.StartError = ""
	row.UpdatedAt = at
	s.todos[id] = row
	if review != nil {
		s.sups[id] = *review
	}
	if notice != nil {
		s.feed = append(s.feed, *notice)
	}
	cp := row
	return &cp, true, nil
}

func (s *p0d1MemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.mu.Lock()
	s.plans[p.ID] = p
	s.mu.Unlock()
	return nil
}

func (s *p0d1MemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, nil
	}
	cp := p
	return &cp, nil
}

func (s *p0d1MemStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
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

func (s *p0d1MemStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if conversation == "" || p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *p0d1MemStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.State == "open" {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *p0d1MemStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	if len(tasks) > 0 {
		p.Tasks = slices.Clone(tasks)
	}
	p.UpdatedAt = at
	s.plans[id] = p
	return true, nil
}

func (s *p0d1MemStore) AppendFeed(_ context.Context, f db.FeedRow) error {
	s.mu.Lock()
	s.feed = append(s.feed, f)
	s.mu.Unlock()
	return nil
}

func (s *p0d1MemStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, f := range s.feed {
		if conversation == "" || f.Conversation == conversation {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *p0d1MemStore) ListTaskBriefs(context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]db.TaskBriefRow, 0, len(s.briefs))
	for _, r := range s.briefs {
		rows = append(rows, r)
	}
	links := make([]db.TaskBriefTodoRow, 0, len(s.links))
	for _, l := range s.links {
		links = append(links, l)
	}
	return rows, links, nil
}

func (s *p0d1MemStore) CreateTaskBrief(_ context.Context, r db.TaskBriefRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.briefs[r.ID]; exists {
		return false, nil
	}
	s.briefs[r.ID] = r
	return true, nil
}

func (s *p0d1MemStore) PutTaskBriefState(_ context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.briefs[id]
	if !ok {
		return false, nil
	}
	row.State = slices.Clone(state)
	row.UpdatedAt = at
	s.briefs[id] = row
	return true, nil
}

func (s *p0d1MemStore) LinkTaskBriefTodo(_ context.Context, l db.TaskBriefTodoRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.links[l.TodoID]; exists {
		return false, nil
	}
	s.links[l.TodoID] = l
	return true, nil
}

func (s *p0d1MemStore) UnlinkTaskBriefTodo(_ context.Context, todoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.links, todoID)
	return nil
}

// p0d1SuperviseHub is a self-contained hub recording pushes, card posts, and supervisor notices.
type p0d1SuperviseHub struct {
	mu       sync.Mutex
	devices  []assistant.Device
	sessions map[string][]proto.Session
	items    map[string][]proto.Item
	pushes   []assistantwire.Notification
	posts    []string
	notices  chan string
	triage   *aiwire.Config
}

func newP0D1SuperviseHub() *p0d1SuperviseHub {
	return &p0d1SuperviseHub{
		devices: []assistant.Device{
			{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
			{ID: "box", Name: "Box", Home: "/example/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		},
		sessions: map[string][]proto.Session{
			"server": {
				{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
				{SessionID: "app", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
			},
		},
		items:   map[string][]proto.Item{},
		notices: make(chan string, 32),
	}
}

func (h *p0d1SuperviseHub) setSessions(machine string, rows ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(rows)
	h.mu.Unlock()
}

func (h *p0d1SuperviseHub) setConvItems(sessionID string, items ...proto.Item) {
	h.mu.Lock()
	h.items[sessionID] = slices.Clone(items)
	h.mu.Unlock()
}

func (h *p0d1SuperviseHub) Hello(context.Context) (assistant.Hello, error) {
	hello := assistant.Hello{
		Owner:       "owner",
		Locale:      "en",
		DoneDelayMS: 1,
		Assistant:   assistant.Placement{MachineID: "server"},
	}
	h.mu.Lock()
	triage := h.triage
	h.mu.Unlock()
	if triage != nil {
		hello.Models.AI = *triage
		hello.Models.TriageAI = triage
		hello.Models.JudgeAI = triage
	}
	return hello, nil
}

func (h *p0d1SuperviseHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceDevicesList:
		h.mu.Lock()
		devs := slices.Clone(h.devices)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"devices": devs, "complete": true})
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		rows := slices.Clone(h.sessions[p.Device])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": rows})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		rows := h.sessions[p.Device]
		for _, r := range rows {
			if r.SessionID == in.SessionID {
				h.mu.Unlock()
				return json.Marshal(map[string]any{"session": r, "ok": true})
			}
		}
		h.mu.Unlock()
		return json.RawMessage(`{"ok":false}`), nil
	case assistantwire.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		items := slices.Clone(h.items[in.SessionID])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	case assistant.DeviceAssistantSend, assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce:
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(p.Params, &in)
		select {
		case h.notices <- in.Text:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*p0d1SuperviseHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*p0d1SuperviseHub) Broadcast(context.Context, assistant.Broadcast)          {}
func (*p0d1SuperviseHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{OK: true}, nil
}
func (*p0d1SuperviseHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*p0d1SuperviseHub) Tell(string, any) error                                   { return nil }

func (h *p0d1SuperviseHub) NotifyRequest(_ context.Context, p assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.pushes = append(h.pushes, p.Notification)
	h.mu.Unlock()
	return assistant.NotifyResult{OK: true}, nil
}

func (h *p0d1SuperviseHub) AppCall(_ context.Context, p assistant.AppCall) (json.RawMessage, error) {
	if p.Method == "card.send" || strings.Contains(p.Method, "post") || strings.Contains(p.Method, "send") {
		h.mu.Lock()
		h.posts = append(h.posts, string(p.Params))
		h.mu.Unlock()
	}
	return json.RawMessage(`{}`), nil
}

func (h *p0d1SuperviseHub) pushesForTodo(todoID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.pushes {
		if p.Todo != nil && p.Todo.ID == todoID {
			n++
		}
	}
	return n
}

func (h *p0d1SuperviseHub) postsMatching(substr string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, p := range h.posts {
		if strings.Contains(p, substr) {
			out = append(out, p)
		}
	}
	return out
}

func p0d1ToolText(res proto.ToolResult) string {
	parts := make([]string, 0, len(res.Content))
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func p0d1HTTPJSON(t *testing.T, s *assistant.Service, method, path string, body any) (int, []byte) {
	t.Helper()
	var r *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	} else {
		r = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set(assistant.RoleHeader, "full")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func p0d1PlanOverlaps(t *testing.T, s *assistant.Service, conversation, planID string) []assistantwire.PlanTaskOverlap {
	t.Helper()
	code, body := p0d1HTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans?conversation="+conversation, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/task-plans: %d %s", code, body)
	}
	var resp struct {
		Plans []struct {
			ID    string `json:"id"`
			Start *struct {
				Overlaps []assistantwire.PlanTaskOverlap `json:"overlaps"`
			} `json:"start"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode task-plans: %v (%s)", err, body)
	}
	for _, p := range resp.Plans {
		if p.ID == planID {
			if p.Start == nil {
				return nil
			}
			return p.Start.Overlaps
		}
	}
	t.Fatalf("plan %s not found in GET /api/v1/task-plans response: %s", planID, body)
	return nil
}

func seedP0D1OpenPlan(t *testing.T, st *p0d1MemStore, planID, conversation string, tasks []assistant.PlanTask) {
	t.Helper()
	rawTasks, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{
		ID:           planID,
		Conversation: conversation,
		State:        "open",
		Tasks:        rawTasks,
		CreatedAt:    now,
		UpdatedAt:    now,
	}); err != nil {
		t.Fatal(err)
	}
}

func newP0D1Service(t *testing.T, hub *p0d1SuperviseHub, st *p0d1MemStore) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s
}

func TestP0D1PlanOverlapSameRequestDistinctSubtasksNoSuspectedOverlap(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	st := newP0D1MemStore()
	hub := newP0D1SuperviseHub()
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
		t.Fatal(err)
	}
	origin := briefs.BriefRecord{Request: &briefs.BriefRequest{Conversation: "main", MessageID: "owner-turn", Via: []string{"main"}}}
	for _, item := range []struct{ id, title string }{
		{"todo_tests", "Add regression tests"},
		{"todo_trace", "Trace the crash"},
	} {
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID:          item.id,
			Title:       item.title,
			Origin:      "app",
			DirectionID: "app",
			ItemType:    db.ItemTypeTask,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			t.Fatal(err)
		}
		st.seedOriginBrief(t, item.id, origin)
	}
	seedP0D1OpenPlan(t, st, "plan_split_subtasks", "app", []assistant.PlanTask{{
		Title:       "Fix login",
		DirectionID: "app",
		Machine:     "box",
		Cwd:         "/code/app",
		Prompt:      "Fix login",
		Brief:       &briefs.TaskBrief{BriefRecord: origin},
	}})
	s := newP0D1Service(t, hub, st)

	if overlaps := p0d1PlanOverlaps(t, s, "app", "plan_split_subtasks"); len(overlaps) != 0 {
		t.Fatalf("splitting one user request into distinct subtasks triggered suspected overlap: %+v", overlaps)
	}
}

func TestP0D1RedlineOverlapTrueDuplicatesAndReadonlyPreserved(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	origin := briefs.BriefRecord{Request: &briefs.BriefRequest{Conversation: "main", MessageID: "owner-turn", Via: []string{"main"}}}

	newOverlapService := func(t *testing.T, readonlyExisting bool) (*assistant.Service, *p0d1MemStore) {
		t.Helper()
		st := newP0D1MemStore()
		hub := newP0D1SuperviseHub()
		if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID:          "todo_dup",
			Title:       "Fix login crash",
			Origin:      "app",
			DirectionID: "app",
			InboxItem:   "inbox_dup_1",
			ItemType:    db.ItemTypeTask,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			t.Fatal(err)
		}
		st.seedOriginBrief(t, "todo_dup", origin)
		if readonlyExisting {
			if err := st.PutSetting(ctx, db.TodoStagesKey, map[string]any{"todo_dup": map[string]bool{"readonly": true}}); err != nil {
				t.Fatal(err)
			}
		}
		return newP0D1Service(t, hub, st), st
	}

	assertHardCovered := func(t *testing.T, s *assistant.Service, planID string) {
		t.Helper()
		code, body := p0d1HTTPJSON(t, s, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", map[string]any{
			"allow_overlap_indices": []int{0},
		})
		var started struct {
			AutoCovered bool `json:"auto_covered"`
			Plan        struct {
				State      string `json:"state"`
				Resolution string `json:"resolution"`
				Tasks      []struct {
					Skipped   bool `json:"skipped"`
					CoveredBy *struct {
						TodoID string `json:"todo_id"`
					} `json:"covered_by"`
				} `json:"tasks"`
			} `json:"plan"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &started) != nil || !started.AutoCovered ||
			started.Plan.State != "dismissed" || started.Plan.Resolution != "covered" ||
			len(started.Plan.Tasks) != 1 || !started.Plan.Tasks[0].Skipped ||
			started.Plan.Tasks[0].CoveredBy == nil || started.Plan.Tasks[0].CoveredBy.TodoID != "todo_dup" {
			t.Fatalf("hard-identity overlap did not auto-cover and refuse separate start: %d %s", code, body)
		}
	}

	// Rule 2: ReservedTodoID still confirms overlap as a hard identity match.
	t.Run("ReservedTodoID confirms hard overlap", func(t *testing.T) {
		s, st := newOverlapService(t, false)
		seedP0D1OpenPlan(t, st, "plan_reserved", "app", []assistant.PlanTask{{
			Title:          "Other",
			ReservedTodoID: "todo_dup",
			Machine:        "box",
			Cwd:            "/code/app",
			Prompt:         "Other work",
		}})
		overlaps := p0d1PlanOverlaps(t, s, "app", "plan_reserved")
		if len(overlaps) != 1 || overlaps[0].TodoID != "todo_dup" || overlaps[0].Certainty != assistantwire.PlanOverlapCertaintyConfirmed {
			t.Fatalf("ReservedTodoID failed to confirm overlap: %+v", overlaps)
		}
		assertHardCovered(t, s, "plan_reserved")
	})

	// Rule 3: InboxItem still confirms overlap as a hard identity match.
	t.Run("InboxItem confirms hard overlap", func(t *testing.T) {
		s, st := newOverlapService(t, false)
		seedP0D1OpenPlan(t, st, "plan_inbox", "app", []assistant.PlanTask{{
			Title:     "Other",
			InboxItem: "inbox_dup_1",
			Machine:   "box",
			Cwd:       "/code/app",
			Prompt:    "Other work",
		}})
		overlaps := p0d1PlanOverlaps(t, s, "app", "plan_inbox")
		if len(overlaps) != 1 || overlaps[0].TodoID != "todo_dup" || overlaps[0].Certainty != assistantwire.PlanOverlapCertaintyConfirmed {
			t.Fatalf("InboxItem failed to confirm overlap: %+v", overlaps)
		}
		assertHardCovered(t, s, "plan_inbox")
	})

	// Rule 4: exact sameReq && sameTitle still confirms overlap.
	t.Run("sameReq and sameTitle confirms overlap", func(t *testing.T) {
		s, st := newOverlapService(t, false)
		seedP0D1OpenPlan(t, st, "plan_same_title", "app", []assistant.PlanTask{{
			Title:       "  fix  login crash ",
			DirectionID: "app",
			Machine:     "box",
			Cwd:         "/code/app",
			Prompt:      "Fix login crash",
			Brief:       &briefs.TaskBrief{BriefRecord: origin},
		}})
		overlaps := p0d1PlanOverlaps(t, s, "app", "plan_same_title")
		if len(overlaps) != 1 || overlaps[0].TodoID != "todo_dup" || overlaps[0].Certainty != assistantwire.PlanOverlapCertaintyConfirmed {
			t.Fatalf("sameReq && sameTitle failed to confirm overlap: %+v", overlaps)
		}
	})

	// Readonly-to-writable upgrade on sameReq && sameTitle stays suspected (never auto-covered).
	t.Run("readonly to writable stays suspected", func(t *testing.T) {
		s, st := newOverlapService(t, true)
		seedP0D1OpenPlan(t, st, "plan_upgrade", "app", []assistant.PlanTask{{
			Title:       "Fix login crash",
			Readonly:    false,
			DirectionID: "app",
			Machine:     "box",
			Cwd:         "/code/app",
			Prompt:      "Fix login crash",
			Brief:       &briefs.TaskBrief{BriefRecord: origin},
		}})
		overlaps := p0d1PlanOverlaps(t, s, "app", "plan_upgrade")
		if len(overlaps) != 1 || overlaps[0].TodoID != "todo_dup" || overlaps[0].Certainty != assistantwire.PlanOverlapCertaintySuspected {
			t.Fatalf("readonly-to-writable sameReq+sameTitle did not stay suspected: %+v", overlaps)
		}
	})
}

func p0d1CloseoutReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func TestP0D1AcceptanceGapAllowsMetChecksAndRefusesCloseoutText(t *testing.T) {
	doneWhen := []string{"Tests pass", "Docs updated"}
	metChecks := func(firstEvidence string) []map[string]any {
		return []map[string]any{
			{"criterion": "Tests pass", "met": true, "evidence": firstEvidence},
			{"criterion": "Docs updated", "met": true, "evidence": "README updated"},
		}
	}

	seedReviewTask := func(t *testing.T, todoID, sessionID, notes, report string) (*assistant.Service, *p0d1MemStore) {
		t.Helper()
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		st := newP0D1MemStore()
		hub := newP0D1SuperviseHub()
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":           "server",
			"main":                 "conv1",
			"tasks_kernel":         true,
			"orchestration_policy": "autonomous",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Parent delivery task", Notes: notes,
			Origin: "conv1", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: todoID, Supervisor: "conv1", State: "pending_review",
			DoneWhen: doneWhen, Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", sessionID, "Parent worker", "/code/app", "codex", "", "", "", now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		hub.setSessions("box", proto.Session{SessionID: sessionID, MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"})
		hub.setConvItems(sessionID,
			proto.Item{Role: "user", Kind: proto.KindText, Text: notes, TS: now.Add(-30 * time.Second)},
			proto.Item{Role: "assistant", Kind: proto.KindText, Text: report, TS: now},
		)
		return newP0D1Service(t, hub, st), st
	}

	t.Run("met check with pending wording is not hard-refused", func(t *testing.T) {
		s, st := seedReviewTask(t, "todo_p0d1_met", "sess_p0d1_met", "Analyze the crash.", "The analysis is ready.")
		raw, _ := json.Marshal(map[string]any{
			"todo_id": "todo_p0d1_met",
			"verdict": "accepted",
			"note":    "Verified result",
			"checks":  metChecks("Local checks passed; CI pending"),
		})
		res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: raw})
		if res.IsError {
			t.Fatalf("all-met acceptance refused on evidence wording: %s", p0d1ToolText(res))
		}
		got, err := st.GetTodo(t.Context(), "todo_p0d1_met")
		if err != nil || got == nil || got.DoneAt == nil {
			t.Fatalf("task did not close after all-met acceptance: %+v (err=%v)", got, err)
		}
	})

	t.Run("raw agent closeout Missing and Waiting lines hard-refuse bare acceptance", func(t *testing.T) {
		for _, field := range []string{"Missing", "Waiting"} {
			t.Run(field, func(t *testing.T) {
				todoID := "todo_p0d1_gap_" + strings.ToLower(field)
				s, st := seedReviewTask(t, todoID, "sess_"+strings.ToLower(field), "Validate production.", p0d1CloseoutReport(field, "Production validation"))
				raw, _ := json.Marshal(map[string]any{
					"todo_id": todoID,
					"verdict": "accepted",
					"note":    "All work is finished",
					"checks":  metChecks("All unit tests pass"),
				})
				res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: raw})
				if !res.IsError || !strings.Contains(p0d1ToolText(res), "outstanding acceptance gap") {
					t.Fatalf("raw closeout %s line did not hard-refuse bare acceptance: isError=%v text=%q", field, res.IsError, p0d1ToolText(res))
				}
				got, err := st.GetTodo(t.Context(), todoID)
				if err != nil || got == nil || got.DoneAt != nil {
					t.Fatalf("refused acceptance closed task after raw closeout %s: %+v (err=%v)", field, got, err)
				}
			})
		}
	})
}

func p0d1RolloutDecision() map[string]any {
	return map[string]any{
		"verdict":         "needs_user",
		"why_owner":       "priority",
		"reason":          "先灰度还是直接全量",  // i18n-ignore: fixture decision text
		"recommend":       "先灰度 10%",    // i18n-ignore: fixture decision text
		"cost_of_waiting": "新版本每天晚一天上线", // i18n-ignore: fixture decision text
		"prior_decision":  "none in fixture",
		"new_context":     "new fixture context",
		"options": []map[string]string{
			{"label": "先灰度 10%", "leads_to": "今天放 10%，明天看数据再全量"}, // i18n-ignore: fixture decision text
			{"label": "直接全量", "leads_to": "今天全部用户都用上，出问题要整体回滚"},  // i18n-ignore: fixture decision text
		},
	}
}

func p0d1DropTableDecision() map[string]any {
	return map[string]any{
		"verdict":         "needs_user",
		"why_owner":       "irreversible",
		"reason":          "删不删旧表",   // i18n-ignore: fixture decision text
		"recommend":       "删掉旧表",    // i18n-ignore: fixture decision text
		"cost_of_waiting": "磁盘两周后写满", // i18n-ignore: fixture decision text
		"prior_decision":  "none in fixture",
		"new_context":     "new fixture context",
		"options": []map[string]string{
			{"label": "删掉旧表", "leads_to": "旧数据不能恢复，释放 40 GB"}, // i18n-ignore: fixture decision text
			{"label": "先留着", "leads_to": "继续占空间，迁移算没收尾"},      // i18n-ignore: fixture decision text
			{"label": "先导出再删", "leads_to": "多花半天，数据留一份备份"},    // i18n-ignore: fixture decision text
		},
	}
}

func newP0D1DecisionService(t *testing.T, todoID string) (*assistant.Service, *p0d1SuperviseHub, *p0d1MemStore) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	st := newP0D1MemStore()
	hub := newP0D1SuperviseHub()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"timezone":             "Asia/Shanghai",
		"orchestration_policy": "autonomous",
	}); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour).In(loc)
	if err := st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{{
		ID:      "morning",
		Title:   "morning",
		Prompt:  "p",
		Repeat:  schedule.RepeatDaily,
		Time:    at.Format("15:04"),
		Enabled: true,
		Facts:   true,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Rollout decision task", Origin: "conv1",
		ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: todoID, Supervisor: "conv1", State: "pending_review",
		DoneWhen: []string{"Decide rollout plan"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "worker_1", "Worker", "/code/app", "claude", "", "", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("box", proto.Session{
		SessionID: "worker_1", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app",
	})
	hub.setConvItems("worker_1", proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Two rollout options available.", TS: now})
	return newP0D1Service(t, hub, st), hub, st
}

func p0d1StoredAsk(t *testing.T, st *p0d1MemStore, todoID string) *acceptance.Ask {
	t.Helper()
	var asks map[string]*acceptance.Ask
	if _, err := st.Setting(t.Context(), "assistant.acceptance", &asks); err != nil {
		t.Fatal(err)
	}
	return asks[todoID]
}

func TestP0D1AutonomousReversibleNeedsUserDoesNotPushRealTime(t *testing.T) {
	const todoID = "todo_p0d1_rev"
	s, hub, st := newP0D1DecisionService(t, todoID)
	args := p0d1RolloutDecision() // priority, reversible (default 24h), can_wait NOT explicitly set
	args["todo_id"] = todoID
	raw, _ := json.Marshal(args)
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: raw,
	})
	if res.IsError {
		t.Fatalf("task_review(needs_user) failed: %s", p0d1ToolText(res))
	}
	if n := hub.pushesForTodo(todoID); n != 0 {
		t.Fatalf("autonomous reversible needs_user pushed %d times in real time, want 0", n)
	}
	if cards := hub.postsMatching("先灰度还是直接全量"); len(cards) != 0 { // i18n-ignore: fixture decision text
		t.Fatalf("autonomous reversible needs_user posted interrupting card: %q", cards)
	}
	a := p0d1StoredAsk(t, st, todoID)
	if a == nil || !a.ForBriefing || !a.NoCard || !a.Reversible {
		t.Fatalf("expected held reversible ask without card, got %+v", a)
	}
}

func TestP0D1RedlineAutonomousIrreversibleAndExplicitOwnerNeedsUserStillPush(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func() map[string]any
	}{
		{
			name: "irreversible why_owner",
			args: p0d1DropTableDecision,
		},
		{
			name: "visible_to_others why_owner",
			args: func() map[string]any {
				a := p0d1RolloutDecision()
				a["why_owner"] = "visible_to_others"
				return a
			},
		},
		{
			name: "only_owner_knows why_owner",
			args: func() map[string]any {
				a := p0d1RolloutDecision()
				a["why_owner"] = "only_owner_knows"
				return a
			},
		},
		{
			name: "explicit reversible false with deadline",
			args: func() map[string]any {
				a := p0d1RolloutDecision()
				a["deadline"] = "20h"
				a["reversible"] = false
				return a
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			todoID := "todo_p0d1_push_" + strings.ReplaceAll(tc.name, " ", "_")
			s, hub, st := newP0D1DecisionService(t, todoID)
			args := tc.args()
			args["todo_id"] = todoID
			raw, _ := json.Marshal(args)
			res := s.Tool(t.Context(), assistant.ToolCall{
				Name: "task_review", MachineID: "server", SessionID: "conv1", Arguments: raw,
			})
			if res.IsError {
				t.Fatalf("%s task_review failed: %s", tc.name, p0d1ToolText(res))
			}
			a := p0d1StoredAsk(t, st, todoID)
			if a == nil || a.ForBriefing {
				t.Fatalf("%s must not be auto-held for briefing: %+v", tc.name, a)
			}
			if n := hub.pushesForTodo(todoID); n != 1 {
				t.Fatalf("%s pushed %d times, want 1", tc.name, n)
			}
		})
	}
}

func TestP0D1DriftCheckDoesNotFireOnSingleRoundIdleSilence(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	keyFile := filepath.Join(t.TempDir(), "model.key")
	if err := os.WriteFile(keyFile, []byte("test-key-value"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		round int
		want  bool
	}{
		{round: 1, want: false},
		{round: 2, want: true},
	} {
		t.Run("round_"+string(rune('0'+tc.round)), func(t *testing.T) {
			var mu sync.Mutex
			var triggers []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []struct {
						Role    string `json:"role"`
						Content string `json:"content"`
					} `json:"messages"`
				}
				isDrift := false
				if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
					for _, m := range req.Messages {
						if m.Role == "user" {
							var in struct {
								Trigger string `json:"trigger"`
								Signal  string `json:"signal"`
							}
							if json.Unmarshal([]byte(m.Content), &in) == nil && in.Trigger != "" {
								isDrift = true
								mu.Lock()
								triggers = append(triggers, in.Trigger)
								mu.Unlock()
							}
						}
					}
				}
				content := `{"verdict":"not_done","reason":"Stopped before finishing tests."}`
				if isDrift {
					content = `{"goal_drift":"minor_drift","goal_note":"Repeating incomplete stops.","failure_loop":true,"loop_note":"Stopped idle across rounds.","action":"converge","guidance":"Inspect root cause before another round."}`
				}
				chunk, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{"content": content},
						"finish_reason": "stop",
					}},
				})
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))
			}))
			t.Cleanup(srv.Close)

			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			st := newP0D1MemStore()
			hub := newP0D1SuperviseHub()
			hub.triage = &aiwire.Config{
				API:        "chat",
				BaseURL:    srv.URL,
				APIKeyFile: keyFile,
				Model:      "drift-audit-model",
			}
			if err := st.PutSetting(ctx, "assistant", map[string]any{
				"machine_id":           "server",
				"main":                 "conv1",
				"orchestration_policy": "autonomous",
			}); err != nil {
				t.Fatal(err)
			}
			todoID := "todo_idle"
			if err := st.CreateTodo(ctx, db.TodoRow{
				ID:        todoID,
				Title:     "Fix login regression",
				Origin:    "conv1",
				ItemType:  db.ItemTypeTask,
				CreatedAt: now.Add(-10 * time.Minute),
				UpdatedAt: now.Add(-time.Minute),
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(ctx, db.TodoStagesKey, map[string]any{
				todoID: map[string]any{"stage_kind": "code"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
				TodoID:     todoID,
				Supervisor: "conv1",
				State:      "rework",
				Round:      tc.round,
				DoneWhen:   []string{"Tests pass"},
				Reviews:    json.RawMessage(`[]`),
				UpdatedAt:  now.Add(-time.Minute),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "worker_idle", "Worker", "/code/app", "claude", "", "", "", now.Add(-5*time.Minute)); err != nil {
				t.Fatal(err)
			}
			working := proto.Session{
				SessionID: "worker_idle",
				MachineID: "box",
				Agent:     "claude",
				Status:    proto.StatusWorking,
				State:     proto.StateWorking,
				Cwd:       "/code/app",
				UpdatedAt: now.Add(-30 * time.Second),
			}
			hub.setSessions("box", working)
			hub.setConvItems("worker_idle", proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Still working on login.", TS: now})

			s := newP0D1Service(t, hub, st)

			// Observe worker turn start, then end as unread/incomplete to emit sigIdle.
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "worker_idle"})
			idle := working
			idle.Status = proto.StatusIdle
			idle.State = proto.StateUnread
			idle.LastText = "Still working on login, not done yet."
			idle.UpdatedAt = time.Now().UTC()
			hub.setSessions("box", idle)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "worker_idle"})

			var digest string
			deadline := time.After(8 * time.Second)
			for digest == "" {
				select {
				case msg := <-hub.notices:
					if strings.Contains(msg, todoID) {
						digest = msg
					}
				case <-deadline:
					t.Fatalf("round %d: timed out waiting for supervision digest for %s", tc.round, todoID)
				}
			}

			mu.Lock()
			gotTriggers := slices.Clone(triggers)
			mu.Unlock()
			if tc.want {
				if !slices.Contains(gotTriggers, "repeated_incomplete_stop") {
					t.Fatalf("round %d: drift check triggers = %v, want repeated_incomplete_stop (digest=%q)", tc.round, gotTriggers, digest)
				}
				if !strings.Contains(digest, "[Drift Check]") {
					t.Fatalf("round %d: expected [Drift Check] advisory in digest, got %q", tc.round, digest)
				}
			} else {
				if len(gotTriggers) != 0 {
					t.Fatalf("round %d: single-round idle unexpectedly triggered drift check: %v", tc.round, gotTriggers)
				}
				if strings.Contains(digest, "[Drift Check]") {
					t.Fatalf("round %d: single-round idle unexpectedly attached [Drift Check] advisory: %q", tc.round, digest)
				}
			}
		})
	}
}
