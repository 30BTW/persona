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
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type workTurn1Hub struct {
	mu            sync.Mutex
	devices       []assistant.Device
	sessions      map[string][]proto.Session
	launchers     map[string][]proto.Launcher
	agentModels   map[string]map[string][]proto.AgentModel
	items         map[string][]proto.Item
	hasMore       map[string]bool
	itemsErr      map[string]error
	dirs          map[string]map[string]bool
	startErr      error
	nextSeq       int
	startAttempts int
	starts        []workTurn1StartCall
	stops         []string
	sends         []string
	listCalls     int
	getCalls      int
	strictReads   map[string]bool
	worktreeReqs  int
	startCh       chan workTurn1StartCall
	stopCh        chan string
	itemsCh       chan string
	onItems       func(sid string)
}

type workTurn1StartCall struct {
	Machine string
	Session proto.Session
	Params  map[string]any
}

func newWorkTurn1Hub() *workTurn1Hub {
	defaultLaunchers := []proto.Launcher{
		{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
		{Name: "gateway-b", Agent: "codex", Source: "zshrc", Assistant: true, Model: "gpt-5"},
		{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true, Assistant: true, Model: "gemini-4-neon-high"},
	}
	defaultModels := map[string][]proto.AgentModel{
		"gateway-a": {
			{ID: "vendor/claude-opus-5-5", Default: true},
			{ID: "vendor/claude-sonnet-5-5"},
		},
		"gateway-b": {
			{ID: "gpt-5", Default: true},
		},
		"agy": {
			{ID: "gemini-4-neon-high", Default: true},
		},
	}
	return &workTurn1Hub{
		devices: []assistant.Device{
			{ID: "box", Name: "box", Home: "/home/me", Online: true, Reachable: true, ModelConfiguration: true},
			{ID: "box-b", Name: "box-b", Home: "/home/me", Online: true, Reachable: true, ModelConfiguration: true},
		},
		sessions: map[string][]proto.Session{"box": nil, "box-b": nil},
		launchers: map[string][]proto.Launcher{
			"box":   slices.Clone(defaultLaunchers),
			"box-b": slices.Clone(defaultLaunchers),
		},
		agentModels: map[string]map[string][]proto.AgentModel{
			"box":   defaultModels,
			"box-b": defaultModels,
		},
		items:       map[string][]proto.Item{},
		hasMore:     map[string]bool{},
		itemsErr:    map[string]error{},
		strictReads: map[string]bool{},
		dirs: map[string]map[string]bool{
			"box":   {"/repo": true, "/wt/1": true},
			"box-b": {"/repo": true},
		},
		startCh: make(chan workTurn1StartCall, 16),
		stopCh:  make(chan string, 16),
		itemsCh: make(chan string, 32),
	}
}

func (h *workTurn1Hub) setSessions(machine string, rows ...proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(rows)
	h.mu.Unlock()
}

func (h *workTurn1Hub) setItems(sid string, items []proto.Item, hasMore bool) {
	h.mu.Lock()
	h.items[sid] = slices.Clone(items)
	h.hasMore[sid] = hasMore
	delete(h.itemsErr, sid)
	h.mu.Unlock()
}

func (h *workTurn1Hub) setItemsErr(sid string, err error) {
	h.mu.Lock()
	h.itemsErr[sid] = err
	h.mu.Unlock()
}

func (h *workTurn1Hub) startCalls() []workTurn1StartCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

func (h *workTurn1Hub) stopCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.stops)
}

func (h *workTurn1Hub) sendCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sends)
}

func (h *workTurn1Hub) listCallCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.listCalls
}

func (h *workTurn1Hub) getCallCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.getCalls
}

func (h *workTurn1Hub) worktreeCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.worktreeReqs
}

func (h *workTurn1Hub) startAttemptCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.startAttempts
}

func (h *workTurn1Hub) sawStrictRead(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.strictReads[sid]
}

func (*workTurn1Hub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:       "owner",
		Locale:      "en",
		DoneDelayMS: 1,
		Assistant:   assistant.Placement{MachineID: "box", Launcher: "gateway-a"},
		Agents: w.AgentsConfig{
			Triage: w.TriageConfig{
				SettleSeconds:    1,
				RetryBaseSeconds: 60,
			},
		},
	}, nil
}

func (*workTurn1Hub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *workTurn1Hub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case assistant.DeviceSessionsList:
		h.listCalls++
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		h.getCalls++
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case w.DeviceSessionItems:
		var args struct {
			SessionID  string `json:"session_id"`
			StrictRead bool   `json:"strict_read"`
		}
		_ = json.Unmarshal(call.Params, &args)
		if args.StrictRead {
			h.strictReads[args.SessionID] = true
		}
		select {
		case h.itemsCh <- args.SessionID:
		default:
		}
		if fn := h.onItems; fn != nil {
			h.mu.Unlock()
			fn(args.SessionID)
			h.mu.Lock()
		}
		if err := h.itemsErr[args.SessionID]; err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"items":    h.items[args.SessionID],
			"has_more": h.hasMore[args.SessionID],
		})
	case w.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": h.launchers[call.Device]})
	case w.DeviceLaunchersModels:
		var args struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(call.Params, &args)
		agent := "claude"
		for _, l := range h.launchers[call.Device] {
			if l.Name == args.Name && l.Agent != "" {
				agent = l.Agent
				break
			}
		}
		return json.Marshal(proto.LauncherModels{Agent: agent, Models: h.agentModels[call.Device][args.Name]})
	case "fs.stat":
		var args struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(call.Params, &args)
		type statRow struct {
			Path             string `json:"path"`
			Kind             string `json:"kind"`
			MissingConfirmed bool   `json:"missing_confirmed"`
		}
		var stats []statRow
		for _, p := range args.Paths {
			if h.dirs[call.Device][p] {
				stats = append(stats, statRow{Path: p, Kind: "dir"})
			} else {
				stats = append(stats, statRow{Path: p, Kind: "missing", MissingConfirmed: true})
			}
		}
		return json.Marshal(map[string]any{"stats": stats})
	case "worktree.status":
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(call.Params, &args)
		return json.Marshal(proto.WorktreeStatus{Path: args.Path, Root: "/repo", Branch: "main"})
	case "worktree.create", "worktree.prepare":
		h.worktreeReqs++
		return json.Marshal(proto.WorktreeCreateResult{Path: "/wt/dup", Branch: "dup"})
	case assistant.DeviceSessionStart:
		h.startAttempts++
		if h.startErr != nil {
			return nil, h.startErr
		}
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.nextSeq++
		sid, _ := params["session_id"].(string)
		if sid == "" {
			sid = fmt.Sprintf("repl-%d", h.nextSeq)
		}
		launcher, _ := params["launcher"].(string)
		model, _ := params["model"].(string)
		cwd, _ := params["cwd"].(string)
		agent := "claude"
		for _, l := range h.launchers[call.Device] {
			if l.Name == launcher && l.Agent != "" {
				agent = l.Agent
				break
			}
		}
		sess := proto.Session{
			MachineID: call.Device,
			SessionID: sid,
			Launcher:  launcher,
			Agent:     agent,
			Model:     model,
			Cwd:       cwd,
			Status:    proto.StatusWorking,
			State:     proto.StateWorking,
			PaneID:    "pane-" + sid,
			UpdatedAt: time.Now().UTC(),
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		rec := workTurn1StartCall{Machine: call.Device, Session: sess, Params: params}
		h.starts = append(h.starts, rec)
		select {
		case h.startCh <- rec:
		default:
		}
		return json.Marshal(map[string]any{"session": sess})
	case "session.send":
		var args struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &args)
		h.sends = append(h.sends, call.Device+"/"+args.SessionID+":"+args.Text)
		return json.RawMessage(`{"ok":true}`), nil
	case "session.stop", "session.close", "session.interrupt":
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		h.stops = append(h.stops, call.Device+"/"+args.SessionID)
		select {
		case h.stopCh <- call.Device + "/" + args.SessionID:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*workTurn1Hub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*workTurn1Hub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*workTurn1Hub) Broadcast(context.Context, assistant.Broadcast) {}
func (*workTurn1Hub) InboxChanged(context.Context, w.InboxChanged)   {}
func (*workTurn1Hub) Tell(string, any) error                         { return nil }
func (*workTurn1Hub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

type workTurn1Store struct {
	g.CompositeStore
	mu          sync.Mutex
	todos       map[string]db.TodoRow
	plans       map[string]db.TaskPlanRow
	agents      []db.TodoAgentRow
	sups        map[string]db.TodoSupervisionRow
	feeds       []db.FeedRow
	works       map[[2]string]db.SessionWork
	custody     map[[2]string]db.CustodyRow
	putCh       chan db.SessionWork
	feedCh      chan db.FeedRow
	linkCh      chan db.TodoAgentRow
	onPlanPatch func(id string, tasks json.RawMessage)
}

func newWorkTurn1Store() *workTurn1Store {
	return &workTurn1Store{
		todos:   map[string]db.TodoRow{},
		plans:   map[string]db.TaskPlanRow{},
		sups:    map[string]db.TodoSupervisionRow{},
		works:   map[[2]string]db.SessionWork{},
		custody: map[[2]string]db.CustodyRow{},
		putCh:   make(chan db.SessionWork, 64),
		feedCh:  make(chan db.FeedRow, 64),
		linkCh:  make(chan db.TodoAgentRow, 64),
	}
}

func (m *workTurn1Store) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	m.mu.Lock()
	m.plans[p.ID] = p
	m.mu.Unlock()
	return nil
}

func (m *workTurn1Store) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[id]
	if !ok {
		return nil, nil
	}
	cp := p
	cp.Tasks = slices.Clone(p.Tasks)
	return &cp, nil
}

func (m *workTurn1Store) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := m.plans[id]; ok {
			cp := p
			cp.Tasks = slices.Clone(p.Tasks)
			out = append(out, cp)
		}
	}
	return out, nil
}

func (m *workTurn1Store) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if conv == "" || p.Conversation == conv {
			cp := p
			cp.Tasks = slices.Clone(p.Tasks)
			out = append(out, cp)
		}
	}
	return out, nil
}

func (m *workTurn1Store) TaskPlansMadeSince(ctx context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	return m.TaskPlans(ctx, "")
}

func (m *workTurn1Store) StartedTaskPlansForTodo(ctx context.Context, _ string) ([]db.TaskPlanRow, error) {
	return m.TaskPlans(ctx, "")
}

func (m *workTurn1Store) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	m.mu.Lock()
	p, ok := m.plans[id]
	if !ok || (from != "" && p.State != from) {
		m.mu.Unlock()
		return false, nil
	}
	if to != "" {
		p.State = to
	}
	if tasks != nil {
		p.Tasks = slices.Clone(tasks)
	}
	p.UpdatedAt = at
	m.plans[id] = p
	hook := m.onPlanPatch
	m.mu.Unlock()
	if hook != nil && tasks != nil {
		hook(id, slices.Clone(tasks))
	}
	return true, nil
}

func (m *workTurn1Store) PutSessionWork(_ context.Context, sw db.SessionWork) error {
	m.mu.Lock()
	cp := sw
	if sw.WakeAt != nil {
		t := *sw.WakeAt
		cp.WakeAt = &t
	}
	m.works[[2]string{sw.MachineID, sw.SessionID}] = cp
	m.mu.Unlock()
	select {
	case m.putCh <- cp:
	default:
	}
	return nil
}

func (m *workTurn1Store) SessionWorks(_ context.Context, _ time.Time) ([]db.SessionWork, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.SessionWork, 0, len(m.works))
	for _, sw := range m.works {
		cp := sw
		if sw.WakeAt != nil {
			t := *sw.WakeAt
			cp.WakeAt = &t
		}
		out = append(out, cp)
	}
	return out, nil
}

func (*workTurn1Store) PruneSessionWork(context.Context, time.Time) error { return nil }
func (*workTurn1Store) AddWorkEvent(context.Context, db.WorkEvent) error  { return nil }
func (*workTurn1Store) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	return nil, nil
}

func (m *workTurn1Store) PutCustody(_ context.Context, r db.CustodyRow) error {
	m.mu.Lock()
	k := [2]string{r.ChildMachine, r.ChildSession}
	if prev, ok := m.custody[k]; ok && len(r.ResolvedLaunch) == 0 {
		r.ResolvedLaunch = prev.ResolvedLaunch
	}
	m.custody[k] = r
	m.mu.Unlock()
	return nil
}

func (m *workTurn1Store) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.custody[[2]string{machine, session}]
	if !ok {
		return nil, nil
	}
	return &r, nil
}

func (m *workTurn1Store) AppendFeed(_ context.Context, r db.FeedRow) error {
	m.mu.Lock()
	m.feeds = append(m.feeds, r)
	m.mu.Unlock()
	select {
	case m.feedCh <- r:
	default:
	}
	return nil
}

func (m *workTurn1Store) Feed(_ context.Context, conv string, _ time.Time, _ int) ([]db.FeedRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.FeedRow
	for _, r := range m.feeds {
		if r.Conversation == conv {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *workTurn1Store) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.feeds {
		if r.ID == id {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (*workTurn1Store) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}
func (*workTurn1Store) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (m *workTurn1Store) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, r := range m.todos {
		out = append(out, r)
	}
	return out, nil
}
func (*workTurn1Store) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) { return nil, nil }
func (m *workTurn1Store) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.agents), nil
}
func (*workTurn1Store) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (*workTurn1Store) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (m *workTurn1Store) CreateTodo(_ context.Context, t db.TodoRow) error {
	m.mu.Lock()
	m.todos[t.ID] = t
	m.mu.Unlock()
	return nil
}
func (m *workTurn1Store) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return &r, nil
}
func (m *workTurn1Store) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *workTurn1Store) EditTodo(_ context.Context, id string, _ db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.UpdatedAt = updatedAt
	m.todos[id] = r
	return &r, nil
}
func (*workTurn1Store) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (*workTurn1Store) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (*workTurn1Store) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *workTurn1Store) FailTodo(_ context.Context, id, startError string, at time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	r.StartError = startError
	r.UpdatedAt = at
	m.todos[id] = r
	return &r, nil
}
func (*workTurn1Store) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (*workTurn1Store) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, nil
}
func (*workTurn1Store) DeleteTodo(context.Context, string) error { return nil }
func (*workTurn1Store) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", nil
}
func (*workTurn1Store) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return nil
}
func (*workTurn1Store) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, nil
}
func (m *workTurn1Store) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	row := db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, Title: title, Cwd: cwd,
		Agent: agent, StartError: startError, Source: source, Via: via, LinkedAt: linkedAt,
	}
	m.mu.Lock()
	m.agents = append(m.agents, row)
	m.mu.Unlock()
	select {
	case m.linkCh <- row:
	default:
	}
	return nil, nil
}
func (m *workTurn1Store) LinkTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	return m.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
}
func (*workTurn1Store) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, nil
}
func (m *workTurn1Store) ReleaseTodoAgent(_ context.Context, todoID, machineID, sessionID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.agents {
		if m.agents[i].TodoID == todoID && m.agents[i].MachineID == machineID && m.agents[i].SessionID == sessionID && m.agents[i].ReleasedAt == nil {
			t := at
			m.agents[i].ReleasedAt = &t
		}
	}
	return nil
}
func (*workTurn1Store) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (*workTurn1Store) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (m *workTurn1Store) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(m.sups))
	for _, r := range m.sups {
		out = append(out, r)
	}
	return out, nil
}
func (m *workTurn1Store) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	m.mu.Lock()
	m.sups[r.TodoID] = r
	m.mu.Unlock()
	return nil
}
func (*workTurn1Store) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (*workTurn1Store) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}
func (*workTurn1Store) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (*workTurn1Store) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, nil
}
func (*workTurn1Store) CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	return nil, nil, nil
}
func (*workTurn1Store) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error) {
	return nil, time.Time{}, nil
}
func (*workTurn1Store) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (*workTurn1Store) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return nil
}
func (*workTurn1Store) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (*workTurn1Store) SetTodoExternalRun(context.Context, string, w.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (*workTurn1Store) SetTodoSource(context.Context, string, db.TodoSource) error { return nil }
func (*workTurn1Store) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (*workTurn1Store) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, nil
}
func (*workTurn1Store) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, nil
}
func (*workTurn1Store) ReleaseTodoSourceReport(context.Context, string) error     { return nil }
func (*workTurn1Store) ClearTodoSourcePlan(context.Context, string) (bool, error) { return false, nil }

func (m *workTurn1Store) feedsSnapshot() []db.FeedRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.feeds)
}

func (m *workTurn1Store) agentsSnapshot(todoID string) []db.TodoAgentRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.TodoAgentRow
	for _, a := range m.agents {
		if a.TodoID == todoID {
			out = append(out, a)
		}
	}
	return out
}

func (m *workTurn1Store) workSnapshot(machine, sid string) (db.SessionWork, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.works[[2]string{machine, sid}]
	return e, ok
}

func (m *workTurn1Store) custodySnapshot(machine, sid string) (db.CustodyRow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.custody[[2]string{machine, sid}]
	return c, ok
}

func seedWorkTurn1TierProfile(t *testing.T, st *workTurn1Store, tiers map[string]models.ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := models.ModelProfiles{
		Revision: 1,
		Profiles: []models.ModelProfile{
			{ID: "economy", Name: "Economy", Tiers: tiers},
		},
	}
	if err := st.PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatalf("put model profiles: %v", err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "economy"}); err != nil {
		t.Fatalf("put model profile state: %v", err)
	}
}

func seedWorkTurn1PlanTask(t *testing.T, st *workTurn1Store, todoID, planID, machine, oldSID string, pt assistant.PlanTask) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Add(-2 * time.Minute)
	pt.TodoID = todoID
	if pt.Title == "" {
		pt.Title = "Fix bug"
	}
	if pt.Prompt == "" {
		pt.Prompt = "Implement the fix"
	}
	if pt.Machine == "" {
		pt.Machine = machine
	}
	if pt.Cwd == "" {
		pt.Cwd = "/repo"
	}
	raw, err := json.Marshal([]assistant.PlanTask{pt})
	if err != nil {
		t.Fatalf("marshal plan tasks: %v", err)
	}
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID:        todoID,
		Title:     pt.Title,
		Origin:    "conv-main",
		PlanID:    planID,
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create todo: %v", err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, todoID, machine, oldSID, pt.Title, pt.Cwd, "claude", "", "plan", "", now); err != nil {
		t.Fatalf("link todo agent: %v", err)
	}
	if err := st.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID:           planID,
		Conversation: "conv-main",
		State:        "started",
		Tasks:        raw,
		CreatedAt:    now,
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("create task plan: %v", err)
	}
}

func newWorkTurn1Service(t *testing.T, hub *workTurn1Hub, st *workTurn1Store) *assistant.Service {
	t.Helper()
	tOn := true
	_ = st.PutSetting(context.Background(), "agents.triage", assistant.TriageSwitches{TransientRetry: &tOn})
	var mu sync.Mutex
	closed := false
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return st },
		Logf: func(format string, args ...any) {
			mu.Lock()
			c := closed
			mu.Unlock()
			if !c {
				t.Logf(format, args...)
			}
		},
	})
	t.Cleanup(func() {
		svc.Close()
		mu.Lock()
		closed = true
		mu.Unlock()
	})
	return svc
}

func seedAgentNewFallbacks(t *testing.T, st *workTurn1Store, primary w.ModelBinding, fallbacks ...w.PurposeFallbackBinding) {
	t.Helper()
	if err := st.PutSetting(context.Background(), models.ModelRecordKey("agent.new"), models.ModelRecord{
		Revision:  1,
		Binding:   primary,
		Fallbacks: &fallbacks,
	}); err != nil {
		t.Fatalf("seed agent.new fallbacks: %v", err)
	}
}

func loadPlanTask(t *testing.T, st *workTurn1Store, planID string) assistant.PlanTask {
	t.Helper()
	row, err := st.TaskPlan(context.Background(), planID)
	if err != nil || row == nil {
		t.Fatalf("TaskPlan(%s): %v", planID, err)
	}
	var tasks []assistant.PlanTask
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) == 0 {
		t.Fatalf("unmarshal plan tasks: %v", err)
	}
	return tasks[0]
}

func turn1Session(machine, sid, launcher, model, reqModel, errText, errKind, errCode string, afterWork bool, turnAt time.Time) proto.Session {
	var rm *string
	if reqModel != "" {
		v := reqModel
		rm = &v
	}
	return proto.Session{
		MachineID:          machine,
		SessionID:          sid,
		Title:              "Fix bug",
		Cwd:                "/repo",
		Launcher:           launcher,
		Agent:              "claude",
		Model:              model,
		RequestedModel:     rm,
		Status:             proto.StatusDone,
		State:              proto.StateUnread,
		PaneID:             "pane-" + sid,
		TurnError:          errText,
		TurnErrorKind:      errKind,
		TurnErrorCode:      errCode,
		TurnErrorAfterWork: afterWork,
		UpdatedAt:          turnAt,
	}
}

func waitForWorkTurn1(t *testing.T, desc string, chs ...func() bool) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		ok := true
		for _, fn := range chs {
			if !fn() {
				ok = false
				break
			}
		}
		if ok {
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func hasInterruptedFeed(feeds []db.FeedRow, todoID string) bool {
	for _, f := range feeds {
		if f.Ref != todoID || (f.Kind != "receipt" && f.Kind != "report") {
			continue
		}
		var b struct {
			Kind  string `json:"kind"`
			State string `json:"state"`
		}
		if json.Unmarshal(f.Body, &b) == nil && (b.State == "interrupted" || b.Kind == "interrupted") {
			return true
		}
	}
	return false
}

func hasSwitchNoticeFeed(feeds []db.FeedRow, todoID, fromSub, toSub string) bool {
	for _, f := range feeds {
		if f.Ref != todoID || f.Kind != "notice" {
			continue
		}
		var b struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(f.Body, &b) == nil && strings.Contains(b.Text, fromSub) && strings.Contains(b.Text, toSub) {
			return true
		}
	}
	return false
}

func TestWorkTurn1Failover503SameLauncherCrossEngineAndMax1xAcrossRestart(t *testing.T) {
	t.Parallel()

	t.Run("503 no_account with empty Model and RequestedModel switches same-launcher sibling without premature interrupted receipt, then enforces Max 1x across restart", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-1", "plan-1", "box", "old-1", assistant.PlanTask{
			Tier: "high",
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})

		t0 := time.Now().UTC().Truncate(time.Second)
		oldSess := turn1Session("box", "old-1", "gateway-a", "", "vendor/claude-opus-5-5",
			"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
		hub.setSessions("box", oldSess)
		hub.setItems("old-1", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Implement the fix"},
			{ID: "e1", Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 no eligible upstream account is currently available", IsError: true},
		}, false)

		svc := newWorkTurn1Service(t, hub, st)
		ctx := context.Background()
		// Arm TurnStarted + TurnEnded so settleTurnReporting races (1ms DoneDelayMS) against triageTurn (1s SettleSeconds),
		// verifying workTurn1FailoverPending prevents any premature interrupted receipt!
		svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-1"})
		svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-1"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			wSnap, wOK := st.workSnapshot("box", "old-1")
			t.Fatalf("timed out waiting for Turn-1 failover replacement launch (stops=%v, feeds=%+v, itemsCalls=%d, workOK=%v work=%+v)", hub.stopCalls(), st.feedsSnapshot(), len(hub.itemsCh), wOK, wSnap)
		}

		if repl.Machine != "box" || repl.Params["launcher"] != "gateway-a" || repl.Params["model"] != "vendor/claude-sonnet-5-5" {
			t.Fatalf("replacement launch = (%s, %v), want (box, gateway-a, vendor/claude-sonnet-5-5)", repl.Machine, repl.Params)
		}

		waitForWorkTurn1(t, "replacement linked and notice recorded", func() bool {
			agents := st.agentsSnapshot("todo-1")
			return len(agents) == 2 && agents[0].ReleasedAt != nil && agents[1].SessionID == repl.Session.SessionID &&
				hasSwitchNoticeFeed(st.feedsSnapshot(), "todo-1", "gateway-a/vendor/claude-opus-5-5", "gateway-a/vendor/claude-sonnet-5-5")
		})

		if !hub.sawStrictRead("old-1") {
			t.Fatal("VerifyWorkTurn1Transcript did not pass strict_read=true to session.items")
		}
		if stops := hub.stopCalls(); !slices.Contains(stops, "box/old-1") {
			t.Fatalf("old session not stopped: stops=%v", stops)
		}
		if hasInterruptedFeed(st.feedsSnapshot(), "todo-1") {
			t.Fatalf("premature interrupted receipt emitted despite Turn-1 failover: %+v", st.feedsSnapshot())
		}
		pt := loadPlanTask(t, st, "plan-1")
		if pt.Turn1Failover == nil || pt.Turn1Failover.FromSession != "old-1" || pt.Turn1Failover.ToSession != repl.Session.SessionID ||
			pt.Turn1Failover.FromModel != "vendor/claude-opus-5-5" || pt.Turn1Failover.ToModel != "vendor/claude-sonnet-5-5" ||
			pt.Turn1Failover.Reason != "no_account" {
			t.Fatalf("PlanTask.Turn1Failover = %+v", pt.Turn1Failover)
		}
		if !strings.Contains(pt.Why, "gateway-a/vendor/claude-sonnet-5-5") {
			t.Fatalf("PlanTask.Why missing failover note: %q", pt.Why)
		}
		if oldWork, ok := st.workSnapshot("box", "old-1"); !ok || !oldWork.Turn1FailoverDone {
			t.Fatalf("old session Turn1FailoverDone not persisted: ok=%v work=%+v", ok, oldWork)
		}
		if newWork, ok := st.workSnapshot("box", repl.Session.SessionID); !ok || !newWork.Turn1FailoverDone {
			t.Fatalf("replacement session Turn1FailoverDone not persisted: ok=%v work=%+v", ok, newWork)
		}

		// Max 1x across hub restart: close svc, open fresh Service on same persistent store,
		// fail the replacement session on Turn 1 with 503 no_account -> MUST NOT failover a second time
		// and MUST emit the interrupted receipt!
		svc.Close()
		t1 := t0.Add(30 * time.Second)
		failedRepl := turn1Session("box", repl.Session.SessionID, "gateway-a", "vendor/claude-sonnet-5-5", "",
			"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t1)
		hub.setSessions("box", failedRepl)
		hub.setItems(repl.Session.SessionID, []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Implement the fix"},
		}, false)

		svc2 := newWorkTurn1Service(t, hub, st)
		svc2.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: repl.Session.SessionID})
		svc2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: repl.Session.SessionID})
		waitForWorkTurn1(t, "second 503 triaged and settled as interrupted without second failover", func() bool {
			e, ok := st.workSnapshot("box", repl.Session.SessionID)
			return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t1) && hasInterruptedFeed(st.feedsSnapshot(), "todo-1")
		})
		if got := len(hub.startCalls()); got != 1 {
			t.Fatalf("second Turn-1 503 after restart triggered another failover: starts=%d", got)
		}
	})

	t.Run("pt.Tier empty with Resolved.Preset set still fails over within preset tier", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-auto-preset", "plan-auto-preset", "box", "old-ap", assistant.PlanTask{
			Tier: "", // e.g. auto-balanced or default collaboration role where Preset lives on Resolved
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "old-ap", "gateway-a", "", "vendor/claude-opus-5-5",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("old-ap", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do balanced role task"},
		}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-ap"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for Resolved.Preset failover launch")
		}
		if repl.Params["launcher"] != "gateway-a" || repl.Params["model"] != "vendor/claude-sonnet-5-5" {
			t.Fatalf("Resolved.Preset replacement = %v, want gateway-a / vendor/claude-sonnet-5-5", repl.Params)
		}
	})

	t.Run("503 no_account switches cross-launcher cross-engine (claude -> codex) and honors ExcludeFamilies", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-xf", "plan-xf", "box", "old-xf", assistant.PlanTask{
			Tier:            "high",
			ExcludeFamilies: []string{"claude"},
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "old-xf", "gateway-a", "", "vendor/claude-opus-5-5",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("old-xf", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Build feature"},
		}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-xf"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for cross-engine failover launch")
		}
		if repl.Params["launcher"] != "gateway-b" || repl.Params["model"] != "gpt-5" {
			t.Fatalf("cross-engine ExcludeFamilies launch = %v, want gateway-b / gpt-5", repl.Params)
		}
	})

	t.Run("529 overloaded triggers Turn-1 failover and reuses prepared worktree without duplicating it", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-529", "plan-529", "box", "old-529", assistant.PlanTask{
			Tier: "high",
			Cwd:  "/wt/1",
			Workspace: &assistant.TaskWorkspace{
				Mode: "new",
			},
			WorkspaceResolved: &assistant.TaskWorkspaceResolved{
				Machine: "box", Path: "/wt/1", Branch: "feat/x", WorkspaceID: "ws-1", Created: true,
			},
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		sess := turn1Session("box", "old-529", "gateway-a", "vendor/claude-opus-5-5", "",
			"API Error: 529 overloaded_error", proto.TurnErrorTransient, "", false, t0)
		sess.Cwd = "/wt/1"
		hub.setSessions("box", sess)
		hub.setItems("old-529", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Refactor"},
		}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-529"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for 529 failover launch")
		}
		if repl.Params["launcher"] != "gateway-b" || repl.Params["cwd"] != "/wt/1" || repl.Params["reopen_worktree_workspace"] != true {
			t.Fatalf("529 worktree reuse launch = %v", repl.Params)
		}
		if hub.worktreeCalls() != 0 {
			t.Fatalf("worktree.create called %d times, want 0 (must reuse prepared worktree)", hub.worktreeCalls())
		}
		waitForWorkTurn1(t, "529 PlanTask.Turn1Failover saved", func() bool {
			pt := loadPlanTask(t, st, "plan-529")
			return pt.Turn1Failover != nil && pt.Turn1Failover.Reason == "overloaded" && pt.Turn1Failover.ToSession == repl.Session.SessionID
		})
	})
}

func TestWorkTurn1FailoverAgentStartAndManualFailClosed(t *testing.T) {
	t.Parallel()

	t.Run("agent_start with custody ResolvedLaunchWire fails over once and enforces Max 1x across restart", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		svc := newWorkTurn1Service(t, hub, st)
		seedAgentNewFallbacks(t, st,
			w.ModelBinding{Provider: "launcher.gateway-a", Model: "vendor/claude-opus-5-5"},
			w.PurposeFallbackBinding{Provider: "launcher.gateway-a", Model: "vendor/claude-sonnet-5-5"},
			w.PurposeFallbackBinding{Provider: "launcher.gateway-b", Model: "gpt-5"},
		)

		ctx := context.Background()
		t0 := time.Now().UTC().Truncate(time.Second)
		_ = st.CreateTodo(ctx, db.TodoRow{
			ID: "todo-as", Title: "Investigate prod", Origin: "conv-main",
			ItemType: db.ItemTypeTask, CreatedAt: t0.Add(-time.Minute), UpdatedAt: t0.Add(-time.Minute),
		})
		_, _ = st.LinkTodoAgentWithSource(ctx, "todo-as", "box", "as-1", "Investigate prod", "/repo", "claude", "", "manual", "", t0.Add(-time.Minute))
		rawWire, _ := json.Marshal(w.ResolvedLaunchWire{
			Machine: "box", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
			Model: "vendor/claude-opus-5-5", Workdir: "/repo", Capability: "full", Outbound: "denied", Todo: "todo-as",
			DelegatedReadScopes: &w.DelegatedReadScopes{
				ChatScope: w.ChatReadScope{ExcludeDirectChats: true},
			},
			Sources: w.LaunchSourcesWire{Runtime: "config_default", Channel: "config_default", Model: "config_default"},
		})
		_ = st.PutCustody(ctx, db.CustodyRow{
			ChildMachine: "box", ChildSession: "as-1", ParentKind: db.CustodyParentConversation,
			ParentSession: "conv-main", Origin: "assistant_start", TodoID: "todo-as", ResolvedLaunch: rawWire,
		})

		hub.setSessions("box", turn1Session("box", "as-1", "gateway-a", "", "vendor/claude-opus-5-5",
			"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("as-1", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Inspect the error logs"},
		}, false)

		svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "as-1"})
		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for agent_start Turn-1 failover launch")
		}
		if repl.Params["launcher"] != "gateway-a" || repl.Params["model"] != "vendor/claude-sonnet-5-5" || repl.Params["prompt"] != "Inspect the error logs" {
			t.Fatalf("agent_start replacement = %v", repl.Params)
		}
		waitForWorkTurn1(t, "agent_start replacement linked, custody preserved, and noticed", func() bool {
			agents := st.agentsSnapshot("todo-as")
			_, hasCustody := st.custodySnapshot("box", repl.Session.SessionID)
			return len(agents) == 2 && agents[0].ReleasedAt != nil && agents[1].SessionID == repl.Session.SessionID &&
				hasCustody &&
				hasSwitchNoticeFeed(st.feedsSnapshot(), "todo-as", "gateway-a/vendor/claude-opus-5-5", "gateway-a/vendor/claude-sonnet-5-5")
		})
		replCustody, _ := st.custodySnapshot("box", repl.Session.SessionID)
		var replWire w.ResolvedLaunchWire
		if err := json.Unmarshal(replCustody.ResolvedLaunch, &replWire); err != nil || replWire.Outbound != "denied" || replWire.DelegatedReadScopes == nil || !replWire.DelegatedReadScopes.ChatScope.ExcludeDirectChats {
			t.Fatalf("agent_start replacement lost Outbound=denied or DelegatedReadScopes: err=%v wire=%+v", err, replWire)
		}

		// Restart service and fail replacement on Turn 1 with 503 -> MUST NOT failover a second time!
		svc.Close()
		t1 := t0.Add(20 * time.Second)
		hub.setSessions("box", turn1Session("box", repl.Session.SessionID, "gateway-a", "vendor/claude-sonnet-5-5", "",
			"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t1))
		hub.setItems(repl.Session.SessionID, []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Inspect the error logs"},
		}, false)

		svc2 := newWorkTurn1Service(t, hub, st)
		svc2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: repl.Session.SessionID})
		waitForWorkTurn1(t, "agent_start second 503 triaged without second failover", func() bool {
			e, ok := st.workSnapshot("box", repl.Session.SessionID)
			return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t1)
		})
		if got := len(hub.startCalls()); got != 1 {
			t.Fatalf("agent_start second 503 after restart triggered another failover: starts=%d", got)
		}
	})

	t.Run("spawned subagent custody and clipped Turn-1 prompt fail closed on agent_start", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			origin   string
			fullSize int
		}{
			{"spawned custody origin rejected", proto.SubagentOriginSpawned, 0},
			{"clipped Turn-1 user prompt rejected", "assistant_start", 4096},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				hub := newWorkTurn1Hub()
				st := newWorkTurn1Store()
				svc := newWorkTurn1Service(t, hub, st)
				seedAgentNewFallbacks(t, st,
					w.ModelBinding{Provider: "launcher.gateway-a", Model: "vendor/claude-opus-5-5"},
					w.PurposeFallbackBinding{Provider: "launcher.gateway-b", Model: "gpt-5"},
				)
				ctx := context.Background()
				t0 := time.Now().UTC().Truncate(time.Second)
				_ = st.CreateTodo(ctx, db.TodoRow{
					ID: "todo-fc", Title: "Subtask", Origin: "conv-main",
					ItemType: db.ItemTypeTask, CreatedAt: t0.Add(-time.Minute), UpdatedAt: t0.Add(-time.Minute),
				})
				_, _ = st.LinkTodoAgentWithSource(ctx, "todo-fc", "box", "fc-1", "Subtask", "/repo", "claude", "", "manual", "", t0.Add(-time.Minute))
				rawWire, _ := json.Marshal(w.ResolvedLaunchWire{
					Machine: "box", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Workdir: "/repo", Capability: "full", Todo: "todo-fc",
					Sources: w.LaunchSourcesWire{Runtime: "config_default", Channel: "config_default", Model: "config_default"},
				})
				_ = st.PutCustody(ctx, db.CustodyRow{
					ChildMachine: "box", ChildSession: "fc-1", ParentKind: db.CustodyParentConversation,
					ParentSession: "conv-main", Origin: tc.origin, TodoID: "todo-fc", ResolvedLaunch: rawWire,
				})
				hub.setSessions("box", turn1Session("box", "fc-1", "gateway-a", "vendor/claude-opus-5-5", "",
					"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
				hub.setItems("fc-1", []proto.Item{
					{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt...", FullSize: tc.fullSize},
				}, false)

				svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "fc-1"})
				svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "fc-1"})
				waitForWorkTurn1(t, tc.name+" triaged and settled as interrupted", func() bool {
					e, ok := st.workSnapshot("box", "fc-1")
					return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0) && hasInterruptedFeed(st.feedsSnapshot(), "todo-fc")
				})
				if len(hub.startCalls()) != 0 || len(hub.stopCalls()) != 0 {
					t.Fatalf("%s unexpectedly switched: starts=%+v stops=%v", tc.name, hub.startCalls(), hub.stopCalls())
				}
			})
		}
	})

	t.Run("manual un-owned session without Todo fails closed", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		svc := newWorkTurn1Service(t, hub, st)
		seedAgentNewFallbacks(t, st,
			w.ModelBinding{Provider: "launcher.gateway-a", Model: "vendor/claude-opus-5-5"},
			w.PurposeFallbackBinding{Provider: "launcher.gateway-b", Model: "gpt-5"},
		)

		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "manual-1", "gateway-a", "vendor/claude-opus-5-5", "",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("manual-1", []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Hello"},
		}, false)

		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "manual-1"})
		waitForWorkTurn1(t, "manual session triaged without failover", func() bool {
			e, ok := st.workSnapshot("box", "manual-1")
			return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
		})
		if len(hub.startCalls()) != 0 || len(hub.stopCalls()) != 0 {
			t.Fatalf("manual session triggered failover: starts=%d stops=%v", len(hub.startCalls()), hub.stopCalls())
		}
	})
}

func TestWorkTurn1FailoverConstraintsReadonlyAndMachinePolicy(t *testing.T) {
	t.Parallel()

	t.Run("Readonly skips non-readonly agy and preserves enforce_readonly on readonly-compatible backup", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"ro": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "agy", Model: "gemini-4-neon-high"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-ro", "plan-ro", "box", "old-ro", assistant.PlanTask{
			Tier:       "ro",
			Readonly:   true,
			Capability: "readonly",
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "ro", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5", Capability: "readonly",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "old-ro", "gateway-a", "vendor/claude-opus-5-5", "",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("old-ro", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Audit code"}}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-ro"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for readonly failover")
		}
		if repl.Params["launcher"] != "gateway-b" || repl.Params["enforce_readonly"] != true {
			t.Fatalf("readonly failover = %v, want gateway-b with enforce_readonly=true", repl.Params)
		}
	})

	t.Run("machineFixed never detours cross-machine when original machine has no backup", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		hub.launchers["box"] = []proto.Launcher{
			{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
		}
		hub.agentModels["box"] = map[string][]proto.AgentModel{
			"gateway-a": {{ID: "vendor/claude-opus-5-5", Default: true}},
		}
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-fix", "plan-fix", "box", "old-fix", assistant.PlanTask{
			Tier:          "high",
			MachinePolicy: "fixed",
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "old-fix", "gateway-a", "vendor/claude-opus-5-5", "",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("old-fix", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Work"}}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-fix"})
		waitForWorkTurn1(t, "machineFixed triaged without detour", func() bool {
			e, ok := st.workSnapshot("box", "old-fix")
			return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
		})
		if len(hub.startCalls()) != 0 {
			t.Fatalf("machineFixed detoured cross-machine: %+v", hub.startCalls())
		}
	})

	t.Run("machineFlexible detours cross-machine when original machine has no backup", func(t *testing.T) {
		t.Parallel()
		hub := newWorkTurn1Hub()
		hub.launchers["box"] = []proto.Launcher{
			{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
		}
		hub.agentModels["box"] = map[string][]proto.AgentModel{
			"gateway-a": {{ID: "vendor/claude-opus-5-5", Default: true}},
		}
		st := newWorkTurn1Store()
		seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
			"high": {
				Candidates: []models.TierCandidate{
					{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
					{Launcher: "gateway-b", Model: "gpt-5"},
				},
				CandidatePolicy: models.CandidatePolicyOrdered,
			},
		})
		seedWorkTurn1PlanTask(t, st, "todo-flex", "plan-flex", "box", "old-flex", assistant.PlanTask{
			Tier:          "high",
			MachinePolicy: "flexible",
			Resolved: &w.ResolvedLaunchWire{
				Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
				LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
				Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
			},
		})
		t0 := time.Now().UTC().Truncate(time.Second)
		hub.setSessions("box", turn1Session("box", "old-flex", "gateway-a", "vendor/claude-opus-5-5", "",
			"503 no_account", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
		hub.setItems("old-flex", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Work"}}, false)

		svc := newWorkTurn1Service(t, hub, st)
		svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-flex"})

		var repl workTurn1StartCall
		select {
		case repl = <-hub.startCh:
		case <-time.After(6 * time.Second):
			t.Fatal("timed out waiting for machineFlexible cross-machine detour")
		}
		if repl.Machine != "box-b" {
			t.Fatalf("machineFlexible detour landed on %q, want box-b", repl.Machine)
		}
	})
}

func TestWorkTurn1FailoverSafetyGuardsNeverSwitch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		plan           assistant.PlanTask
		sessFn         func(t0 time.Time) proto.Session
		items          []proto.Item
		hasMore        bool
		itemsErr       error
		waitFeed       bool
		expectInterr   bool
		skipWorkAssert bool
	}{
		{
			name: "tool call on Turn 1 forbids switch",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Run tests"},
				{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"},
			},
			expectInterr: true,
		},
		{
			name: "Turn 2+ with TurnErrorAfterWork=false forbids switch",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "First prompt"},
				{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Second prompt"},
			},
			expectInterr: true,
		},
		{
			name: "StateIdle Turn 2+ does not deadlock settleTurnReporting and emits interrupted receipt",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				s := turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
				s.State = proto.StateIdle
				return s
			},
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "First prompt"},
				{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Second prompt"},
			},
			expectInterr:   true,
			skipWorkAssert: true,
		},
		{
			name: "substantive assistant text on Turn 1 forbids switch",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Explain"},
				{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Overloaded upstream workers caused the 529 errors during the spike."},
			},
			expectInterr: true,
		},
		{
			name: "empty transcript fails closed and emits interrupted receipt",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items:        []proto.Item{},
			expectInterr: true,
		},
		{
			name: "transcript RPC error fails closed",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			itemsErr:     errors.New("rpc timeout"),
			expectInterr: true,
		},
		{
			name: "transcript has_more=true fails closed",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			hasMore:      true,
			expectInterr: true,
		},
		{
			name: "429 rate_limit never triggers Turn-1 failover",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 429 rate_limit_error", proto.TurnErrorTransient, proto.TurnErrorRateLimited, false, t0)
			},
			items: []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
		},
		{
			name: "TurnErrorUsageLimit never triggers Turn-1 failover",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "You have hit your usage limit", proto.TurnErrorUsageLimit, "", false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			waitFeed:     true,
			expectInterr: true,
		},
		{
			name: "PermanentClientError never triggers Turn-1 failover",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "HTTP 400 invalid_request_error: bad schema", proto.TurnErrorUser, "", false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			waitFeed:     true,
			expectInterr: true,
		},
		{
			name: "explicit Sources.Model forbids switch",
			plan: assistant.PlanTask{
				Tier:  "high",
				Model: "vendor/claude-opus-5-5",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "explicit"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			expectInterr: true,
		},
		{
			name: "explicit Sources.Channel combined with Tier forbids switch",
			plan: assistant.PlanTask{
				Tier:    "high",
				Channel: "gateway-a",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "explicit", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			expectInterr: true,
		},
		{
			name: "explicit ModelPick on session forbids switch",
			plan: assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				s := turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
				s.ModelPick = &proto.ModelPick{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"}
				return s
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			expectInterr: true,
		},
		{
			name: "explicit single-channel lock without Tier forbids switch",
			plan: assistant.PlanTask{
				Launcher: "gateway-a",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "", Runtime: "claude", Channel: "gateway-a", LegacyLauncher: "gateway-a",
					Model: "vendor/claude-opus-5-5", Sources: w.LaunchSourcesWire{Runtime: "explicit", Channel: "explicit", Model: "launcher_default"},
				},
			},
			sessFn: func(t0 time.Time) proto.Session {
				return turn1Session("box", "s1", "gateway-a", "vendor/claude-opus-5-5", "", "API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			},
			items:        []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Prompt"}},
			expectInterr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub := newWorkTurn1Hub()
			st := newWorkTurn1Store()
			seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
				"high": {
					Candidates: []models.TierCandidate{
						{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
						{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
						{Launcher: "gateway-b", Model: "gpt-5"},
					},
					CandidatePolicy: models.CandidatePolicyOrdered,
				},
			})
			seedWorkTurn1PlanTask(t, st, "todo-g", "plan-g", "box", "s1", tc.plan)
			t0 := time.Now().UTC().Truncate(time.Second)
			hub.setSessions("box", tc.sessFn(t0))
			if tc.itemsErr != nil {
				hub.setItemsErr("s1", tc.itemsErr)
			} else {
				hub.setItems("s1", tc.items, tc.hasMore)
			}

			svc := newWorkTurn1Service(t, hub, st)
			if tc.plan.Tier == "" {
				seedAgentNewFallbacks(t, st,
					w.ModelBinding{Provider: "launcher.gateway-a", Model: "vendor/claude-opus-5-5"},
					w.PurposeFallbackBinding{Provider: "launcher.gateway-b", Model: "gpt-5"},
				)
			}
			if tc.waitFeed || tc.expectInterr {
				svc.TurnStarted(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
			}
			svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
			if tc.waitFeed || tc.skipWorkAssert {
				waitForWorkTurn1(t, "declined turn settled via interrupted feed", func() bool {
					return hasInterruptedFeed(st.feedsSnapshot(), "todo-g")
				})
			} else if tc.expectInterr {
				waitForWorkTurn1(t, "declined turn triaged and settled as interrupted", func() bool {
					e, ok := st.workSnapshot("box", "s1")
					return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0) && hasInterruptedFeed(st.feedsSnapshot(), "todo-g")
				})
			} else {
				waitForWorkTurn1(t, "declined turn triaged normally", func() bool {
					e, ok := st.workSnapshot("box", "s1")
					return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
				})
			}
			if len(hub.startCalls()) != 0 || len(hub.stopCalls()) != 0 {
				t.Fatalf("guard %q unexpectedly switched: starts=%+v stops=%v", tc.name, hub.startCalls(), hub.stopCalls())
			}
		})
	}
}

func TestWorkTurn1FailoverLaunchErrorSurfacesCleanlyWithoutRetryLoop(t *testing.T) {
	t.Parallel()
	hub := newWorkTurn1Hub()
	hub.startErr = errors.New("node start boom")
	st := newWorkTurn1Store()
	seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
		"high": {
			Candidates: []models.TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
				{Launcher: "gateway-b", Model: "gpt-5"},
			},
			CandidatePolicy: models.CandidatePolicyOrdered,
		},
	})
	seedWorkTurn1PlanTask(t, st, "todo-err", "plan-err", "box", "old-err", assistant.PlanTask{
		Tier: "high",
		Resolved: &w.ResolvedLaunchWire{
			Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
			LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
			Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
		},
	})
	t0 := time.Now().UTC().Truncate(time.Second)
	hub.setSessions("box", turn1Session("box", "old-err", "gateway-a", "vendor/claude-opus-5-5", "",
		"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0))
	hub.setItems("old-err", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do task"}}, false)

	svc := newWorkTurn1Service(t, hub, st)
	ctx := context.Background()
	svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-err"})

	waitForWorkTurn1(t, "replacement launch failure recorded", func() bool {
		pt := loadPlanTask(t, st, "plan-err")
		return pt.Turn1Failover != nil && strings.Contains(pt.Error, "node start boom")
	})
	if oldWork, ok := st.workSnapshot("box", "old-err"); !ok || !oldWork.Turn1FailoverDone {
		t.Fatalf("1x guard not persisted on launch failure: ok=%v work=%+v", ok, oldWork)
	}
	if got := hub.startAttemptCount(); got != 1 {
		t.Fatalf("startAttemptCount after first failure = %d, want 1", got)
	}
	// A subsequent TurnEnded on a fresh Service must NOT trigger a second start attempt;
	// wait deterministically for the 2nd triage pass to record WorkBlocked before asserting!
	svc.Close()
	t1 := t0.Add(10 * time.Second)
	hub.setSessions("box", turn1Session("box", "old-err", "gateway-a", "vendor/claude-opus-5-5", "",
		"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t1))
	svc2 := newWorkTurn1Service(t, hub, st)
	svc2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-err"})
	waitForWorkTurn1(t, "second TurnEnded triaged without second failover", func() bool {
		e, ok := st.workSnapshot("box", "old-err")
		return ok && e.TurnAt.Equal(t1) && e.Work.Phase == proto.WorkBlocked
	})
	if got := hub.startAttemptCount(); got != 1 || len(hub.startCalls()) != 0 {
		t.Fatalf("duplicate TurnEnded retried replacement launch: attempts=%d starts=%+v", got, hub.startCalls())
	}
}

func TestWorkTurn1FailoverOwnerQueuedInputBlocksBeforeTranscript(t *testing.T) {
	t.Parallel()
	hub := newWorkTurn1Hub()
	st := newWorkTurn1Store()
	seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
		"high": {
			Candidates: []models.TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
				{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
			},
			CandidatePolicy: models.CandidatePolicyOrdered,
		},
	})
	seedWorkTurn1PlanTask(t, st, "todo-q", "plan-q", "box", "old-q", assistant.PlanTask{
		Tier: "high",
		Resolved: &w.ResolvedLaunchWire{
			Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
			LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
			Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
		},
	})
	t0 := time.Now().UTC().Truncate(time.Second)
	sess := turn1Session("box", "old-q", "gateway-a", "vendor/claude-opus-5-5", "",
		"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
	sess.Queued = []string{"hold on, check pkg/a first"}
	hub.setSessions("box", sess)
	hub.setItems("old-q", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do task"}}, false)

	svc := newWorkTurn1Service(t, hub, st)
	ctx := context.Background()
	svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-q"})
	svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-q"})

	waitForWorkTurn1(t, "queued session triaged normally without failover", func() bool {
		e, ok := st.workSnapshot("box", "old-q")
		return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0) && !e.Turn1FailoverDone
	})
	if len(hub.itemsCh) != 0 {
		t.Fatalf("queued owner input should block before session.items RPC, got %d items calls", len(hub.itemsCh))
	}
	if len(hub.stopCalls()) != 0 || len(hub.startCalls()) != 0 {
		t.Fatalf("queued owner input triggered failover: stops=%v starts=%+v", hub.stopCalls(), hub.startCalls())
	}
	if pt := loadPlanTask(t, st, "plan-q"); pt.Turn1Failover != nil {
		t.Fatalf("PlanTask.Turn1Failover unexpectedly set: %+v", pt.Turn1Failover)
	}
}

func TestWorkTurn1FailoverOwnerActivityAfterTranscriptAbortsBeforeRetire(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		atCommit  bool
		mutate    func(s *proto.Session, t0 time.Time)
		waitCheck func(st *workTurn1Store, hub *workTurn1Hub, t0 time.Time, listsAtInject, getsAtInject int) bool
	}{
		{
			name: "owner queues input during transcript RPC",
			mutate: func(s *proto.Session, _ time.Time) {
				s.Queued = []string{"wait, handle edge case B instead"}
			},
			waitCheck: func(st *workTurn1Store, _ *workTurn1Hub, t0 time.Time, _, _ int) bool {
				e, ok := st.workSnapshot("box", "old-race")
				return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
			},
		},
		{
			name: "owner sends hub-held undelivered input during transcript RPC",
			mutate: func(s *proto.Session, _ time.Time) {
				held := []proto.UndeliveredMessage{{ID: "u-race", Text: "wait, hold on", State: proto.UndeliveredWaiting}}
				s.Undelivered = &held
			},
			waitCheck: func(st *workTurn1Store, _ *workTurn1Hub, t0 time.Time, _, _ int) bool {
				e, ok := st.workSnapshot("box", "old-race")
				return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
			},
		},
		{
			name: "owner starts newer turn during transcript RPC",
			mutate: func(s *proto.Session, t0 time.Time) {
				s.Status = proto.StatusWorking
				s.State = proto.StateWorking
				s.UpdatedAt = t0.Add(5 * time.Second)
			},
			waitCheck: func(_ *workTurn1Store, hub *workTurn1Hub, _ time.Time, listsAtInject, getsAtInject int) bool {
				// Wait deterministically until post-transcript ownerGuard (DeviceSessionsList) AND
				// post-failover triageTurn stale-turn check (DeviceSessionGet) have both executed.
				return hub.listCallCount() > listsAtInject && hub.getCallCount() > getsAtInject
			},
		},
		{
			name: "pending interaction opens during transcript RPC",
			mutate: func(s *proto.Session, _ time.Time) {
				s.PendingInteractions = 1
			},
			waitCheck: func(st *workTurn1Store, _ *workTurn1Hub, t0 time.Time, _, _ int) bool {
				e, ok := st.workSnapshot("box", "old-race")
				return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0)
			},
		},
		{
			name:     "owner queues input during DB plan commit right before retire",
			atCommit: true,
			mutate: func(s *proto.Session, _ time.Time) {
				s.Queued = []string{"stop, let me look first"}
			},
			waitCheck: func(st *workTurn1Store, _ *workTurn1Hub, t0 time.Time, _, _ int) bool {
				e, ok := st.workSnapshot("box", "old-race")
				return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0) && !e.Turn1FailoverDone
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub := newWorkTurn1Hub()
			st := newWorkTurn1Store()
			seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
				"high": {
					Candidates: []models.TierCandidate{
						{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
						{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
					},
					CandidatePolicy: models.CandidatePolicyOrdered,
				},
			})
			seedWorkTurn1PlanTask(t, st, "todo-race", "plan-race", "box", "old-race", assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
					LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
					Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			})
			t0 := time.Now().UTC().Truncate(time.Second)
			baseSess := turn1Session("box", "old-race", "gateway-a", "vendor/claude-opus-5-5", "",
				"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			hub.setSessions("box", baseSess)
			hub.setItems("old-race", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do task"}}, false)

			injected := make(chan struct{})
			var listsAtInject, getsAtInject int
			var once sync.Once
			triggerMutation := func() {
				once.Do(func() {
					listsAtInject = hub.listCallCount()
					getsAtInject = hub.getCallCount()
					mutated := baseSess
					tc.mutate(&mutated, t0)
					hub.setSessions("box", mutated)
					close(injected)
				})
			}
			if tc.atCommit {
				st.onPlanPatch = func(_ string, tasks json.RawMessage) {
					if strings.Contains(string(tasks), `"turn1_failover"`) {
						triggerMutation()
					}
				}
			} else {
				hub.onItems = func(sid string) {
					if sid == "old-race" {
						triggerMutation()
					}
				}
			}

			svc := newWorkTurn1Service(t, hub, st)
			svc.TurnEnded(context.Background(), assistant.SessionRef{MachineID: "box", SessionID: "old-race"})

			select {
			case <-injected:
			case <-time.After(6 * time.Second):
				t.Fatalf("timed out waiting for %s injection point", tc.name)
			}
			waitForWorkTurn1(t, tc.name+" settled cleanly without retirement", func() bool {
				return tc.waitCheck(st, hub, t0, listsAtInject, getsAtInject) && loadPlanTask(t, st, "plan-race").Turn1Failover == nil
			})
			svc.Close()
			if len(hub.stopCalls()) != 0 || len(hub.startCalls()) != 0 {
				t.Fatalf("%s interrupted active owner session: stops=%v starts=%+v", tc.name, hub.stopCalls(), hub.startCalls())
			}
			if pt := loadPlanTask(t, st, "plan-race"); pt.Turn1Failover != nil {
				t.Fatalf("%s left PlanTask.Turn1Failover burned: %+v", tc.name, pt.Turn1Failover)
			}
			if oldWork, ok := st.workSnapshot("box", "old-race"); ok && oldWork.Turn1FailoverDone {
				t.Fatalf("%s left SessionWork.Turn1FailoverDone burned: %+v", tc.name, oldWork)
			}
		})
	}
}

func TestWorkTurn1FailoverHubPendingInteractionBlocksBeforeTranscript(t *testing.T) {
	t.Parallel()
	hub := newWorkTurn1Hub()
	st := newWorkTurn1Store()
	seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
		"high": {
			Candidates: []models.TierCandidate{
				{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
				{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
			},
			CandidatePolicy: models.CandidatePolicyOrdered,
		},
	})
	seedWorkTurn1PlanTask(t, st, "todo-hub-ix", "plan-hub-ix", "box", "old-hub-ix", assistant.PlanTask{
		Tier: "high",
		Resolved: &w.ResolvedLaunchWire{
			Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
			LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
			Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
		},
	})
	t0 := time.Now().UTC().Truncate(time.Second)
	endedAt := t0
	findingsCount, blockingCount := 1, 1
	reviewBook := struct {
		Revision int64                  `json:"revision"`
		Reviews  []sessionreview.Review `json:"reviews"`
	}{
		Revision: 1,
		Reviews: []sessionreview.Review{{
			ID:            "rev-hub-pending-1",
			MachineID:     "box",
			SessionID:     "old-hub-ix",
			ReviewerID:    "reviewer-1",
			State:         sessionreview.Pending,
			Findings:      "Blocking issue waiting on owner approval.",
			FindingsCount: &findingsCount,
			BlockingCount: &blockingCount,
			StartedAt:     t0,
			EndedAt:       &endedAt,
		}},
	}
	if err := st.PutSetting(context.Background(), sessionreview.BookSettingKey, reviewBook); err != nil {
		t.Fatalf("seed hub pending review card: %v", err)
	}
	// Node reports PendingInteractions == 0; only hub-side pendingInteractionsForSession sees the card.
	sess := turn1Session("box", "old-hub-ix", "gateway-a", "vendor/claude-opus-5-5", "",
		"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
	sess.PendingInteractions = 0
	hub.setSessions("box", sess)
	hub.setItems("old-hub-ix", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do task"}}, false)

	svc := newWorkTurn1Service(t, hub, st)
	ctx := context.Background()
	svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-hub-ix"})
	svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: "old-hub-ix"})

	waitForWorkTurn1(t, "hub pending interaction blocks failover cleanly", func() bool {
		e, ok := st.workSnapshot("box", "old-hub-ix")
		return ok && e.Work.Phase == proto.WorkBlocked && e.TurnAt.Equal(t0) && !e.Turn1FailoverDone
	})
	svc.Close()
	if hub.sawStrictRead("old-hub-ix") {
		t.Fatalf("hub pending interaction must block before VerifyWorkTurn1Transcript strict_read RPC")
	}
	if len(hub.stopCalls()) != 0 || len(hub.startCalls()) != 0 {
		t.Fatalf("hub pending interaction triggered failover: stops=%v starts=%+v", hub.stopCalls(), hub.startCalls())
	}
	if pt := loadPlanTask(t, st, "plan-hub-ix"); pt.Turn1Failover != nil {
		t.Fatalf("PlanTask.Turn1Failover unexpectedly set: %+v", pt.Turn1Failover)
	}
}

func TestWorkTurn1FailoverWorkWakeRechecksOwnerGuardBeforeContinue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(s *proto.Session)
	}{
		{
			name: "owner queues input during workWake failover transcript RPC",
			mutate: func(s *proto.Session) {
				s.Queued = []string{"hold on, do not continue"}
			},
		},
		{
			name: "owner sends hub-held undelivered input during workWake failover transcript RPC",
			mutate: func(s *proto.Session) {
				held := []proto.UndeliveredMessage{{ID: "u-wake", Text: "hold on, wait for me", State: proto.UndeliveredWaiting}}
				s.Undelivered = &held
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub := newWorkTurn1Hub()
			st := newWorkTurn1Store()
			seedWorkTurn1TierProfile(t, st, map[string]models.ModelTier{
				"high": {
					Candidates: []models.TierCandidate{
						{Launcher: "gateway-a", Model: "vendor/claude-opus-5-5"},
						{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
					},
					CandidatePolicy: models.CandidatePolicyOrdered,
				},
			})
			seedWorkTurn1PlanTask(t, st, "todo-wake", "plan-wake", "box", "old-wake", assistant.PlanTask{
				Tier: "high",
				Resolved: &w.ResolvedLaunchWire{
					Machine: "box", Preset: "high", Runtime: "claude", Channel: "gateway-a",
					LegacyLauncher: "gateway-a", Model: "vendor/claude-opus-5-5",
					Sources: w.LaunchSourcesWire{Runtime: "preset", Channel: "preset", Model: "preset"},
				},
			})
			t0 := time.Now().UTC().Truncate(time.Second)
			dueAt := t0.Add(-5 * time.Second)
			if err := st.PutSessionWork(context.Background(), db.SessionWork{
				MachineID: "box",
				SessionID: "old-wake",
				TurnAt:    t0,
				WakeAt:    &dueAt,
				Retries:   0,
				Work: proto.WorkState{
					Phase:  proto.WorkBlocked,
					On:     proto.WaitTransient,
					TurnAt: t0,
					WakeAt: dueAt,
				},
			}); err != nil {
				t.Fatalf("seed due SessionWork: %v", err)
			}
			baseSess := turn1Session("box", "old-wake", "gateway-a", "vendor/claude-opus-5-5", "",
				"API Error: 503 no eligible upstream account is currently available", proto.TurnErrorTransient, proto.TurnErrorUpstreamUnavailable, false, t0)
			hub.setSessions("box", baseSess)
			hub.setItems("old-wake", []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do task"}}, false)

			injected := make(chan struct{})
			var once sync.Once
			hub.onItems = func(sid string) {
				if sid != "old-wake" {
					return
				}
				once.Do(func() {
					mutated := baseSess
					tc.mutate(&mutated)
					hub.setSessions("box", mutated)
					close(injected)
				})
			}

			svc := newWorkTurn1Service(t, hub, st)
			runCtx, runCancel := context.WithCancel(context.Background())
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() {
				runCancel()
				<-runDone
			})

			select {
			case <-injected:
			case <-time.After(6 * time.Second):
				t.Fatalf("timed out waiting for workWake -> tryWorkTurn1Failover session.items RPC")
			}
			waitForWorkTurn1(t, tc.name+" clears wake without sending Continue", func() bool {
				e, ok := st.workSnapshot("box", "old-wake")
				return ok && e.WakeAt == nil && !e.Turn1FailoverDone
			})
			runCancel()
			<-runDone
			if len(hub.sendCalls()) != 0 {
				t.Fatalf("%s injected Continue despite owner activity: sends=%v", tc.name, hub.sendCalls())
			}
			if len(hub.stopCalls()) != 0 || len(hub.startCalls()) != 0 {
				t.Fatalf("%s interrupted session with failover: stops=%v starts=%+v", tc.name, hub.stopCalls(), hub.startCalls())
			}
			if pt := loadPlanTask(t, st, "plan-wake"); pt.Turn1Failover != nil {
				t.Fatalf("%s left PlanTask.Turn1Failover burned: %+v", tc.name, pt.Turn1Failover)
			}
		})
	}
}
