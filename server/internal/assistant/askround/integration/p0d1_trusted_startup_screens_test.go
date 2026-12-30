package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type p0d1ScreenStore struct {
	*platformtest.MemStore
	mu     sync.Mutex
	todos  []db.TodoRow
	sups   []db.TodoSupervisionRow
	agents []db.TodoAgentRow
}

func newP0D1ScreenStore() *p0d1ScreenStore {
	return &p0d1ScreenStore{MemStore: &platformtest.MemStore{}}
}

func (s *p0d1ScreenStore) seedSupervisedWorker(todoID, supervisor, machine, sessionID, cwd, agent string) {
	now := time.Now().UTC().Truncate(time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos = append(s.todos, db.TodoRow{
		ID:        todoID,
		Title:     "Supervised worker task",
		Origin:    supervisor,
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	})
	s.sups = append(s.sups, db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: supervisor,
		State:      "working",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now,
	})
	s.agents = append(s.agents, db.TodoAgentRow{
		TodoID:    todoID,
		MachineID: machine,
		SessionID: sessionID,
		Title:     sessionID,
		Cwd:       cwd,
		Agent:     agent,
		LinkedAt:  now,
	})
}

func (s *p0d1ScreenStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.todos), nil
}

func (s *p0d1ScreenStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.todos {
		if r.ID == id {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *p0d1ScreenStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sups), nil
}

func (s *p0d1ScreenStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *p0d1ScreenStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *p0d1ScreenStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (s *p0d1ScreenStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (s *p0d1ScreenStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *p0d1ScreenStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.sups {
		if s.sups[i].TodoID == row.TodoID {
			s.sups[i] = row
			return nil
		}
	}
	s.sups = append(s.sups, row)
	return nil
}

type p0d1ScreenDevices struct {
	ports.Devices
	mu      sync.Mutex
	rows    []proto.Session
	screens map[string]string
	keys    []json.RawMessage
	notices chan string
}

func (d *p0d1ScreenDevices) setRows(rows ...proto.Session) {
	d.mu.Lock()
	d.rows = slices.Clone(rows)
	d.mu.Unlock()
}

func (d *p0d1ScreenDevices) setScreen(sessionID, text string) {
	d.mu.Lock()
	if d.screens == nil {
		d.screens = map[string]string{}
	}
	d.screens[sessionID] = text
	d.mu.Unlock()
}

func (d *p0d1ScreenDevices) keyCalls() []json.RawMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.keys)
}

func (d *p0d1ScreenDevices) Sessions(string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.rows), true
}

func (d *p0d1ScreenDevices) AppendSessions(dst []proto.Session, _ string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append(dst, d.rows...), true
}

func (d *p0d1ScreenDevices) SessionsWhere(_ string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []proto.Session
	for i := range d.rows {
		row := d.rows[i]
		if keep(&row) {
			out = append(out, row)
		}
	}
	return out, true
}

func (d *p0d1ScreenDevices) Session(_, id string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, row := range d.rows {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}

func (d *p0d1ScreenDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case "session.screen":
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		text := d.screens[in.SessionID]
		d.mu.Unlock()
		return json.Marshal(map[string]string{"text": text, "dialog_rev": "rev1"})
	case "session.keys":
		d.mu.Lock()
		d.keys = append(d.keys, slices.Clone(raw))
		d.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil
	case assistant.DeviceAssistantSend, assistantwire.DeviceSessionSend:
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &in)
		if d.notices != nil {
			select {
			case d.notices <- in.Text:
			default:
			}
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return d.Devices.CallNode(ctx, machine, method, raw)
	}
}

type p0d1ScreenHub struct {
	*grouptest.Node
	devs      *p0d1ScreenDevices
	mu        sync.Mutex
	cardsByID map[string]proto.Interaction
	shown     chan proto.Interaction
	ended     chan assistantwire.FleetResolved
	notices   chan string
}

func newP0D1ScreenHub(node *grouptest.Node, devs *p0d1ScreenDevices) *p0d1ScreenHub {
	return &p0d1ScreenHub{
		Node:      node,
		devs:      devs,
		cardsByID: map[string]proto.Interaction{},
		shown:     make(chan proto.Interaction, 16),
		ended:     make(chan assistantwire.FleetResolved, 16),
		notices:   make(chan string, 16),
	}
}

func (h *p0d1ScreenHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceSessionsList:
		rows, _ := h.devs.Sessions(p.Device)
		return json.Marshal(map[string]any{"sessions": rows})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		if row, ok := h.devs.Session(p.Device, in.SessionID); ok {
			return json.Marshal(map[string]any{"session": row, "ok": true})
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceAssistantSend, assistantwire.DeviceSessionSend:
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
	return h.Node.DeviceCall(ctx, p)
}

func (h *p0d1ScreenHub) AppCall(ctx context.Context, p assistant.AppCall) (json.RawMessage, error) {
	if p.AppID == assistant.AppInteractions && p.Method == assistantwire.InteractionsGet {
		var in struct {
			InteractionID string `json:"interaction_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		ix, ok := h.cardsByID[in.InteractionID]
		h.mu.Unlock()
		if ok {
			return json.Marshal(map[string]any{"ok": true, "interaction": ix})
		}
		return json.RawMessage(`{"ok":false}`), nil
	}
	return h.Node.AppCall(ctx, p)
}

func (h *p0d1ScreenHub) Tell(event string, payload any) error {
	switch event {
	case assistantwire.EventFleetInteraction:
		ix := payload.(assistantwire.FleetInteraction).Interaction
		h.mu.Lock()
		h.cardsByID[ix.ID] = ix
		h.mu.Unlock()
		h.shown <- ix
	case assistantwire.EventFleetResolved:
		h.ended <- payload.(assistantwire.FleetResolved)
	}
	return nil
}

func p0d1NextValue[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for a fleet event")
		var zero T
		return zero
	}
}

func waitP0D1NoticeContaining(t *testing.T, ch <-chan string, substr string) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case msg := <-ch:
			if strings.Contains(msg, substr) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for supervisor notice containing %q", substr)
		}
	}
}

func newP0D1ScreenRig(t *testing.T, trustedDirs []string, worker proto.Session) (*assistant.Service, *p0d1ScreenHub, *p0d1ScreenDevices) {
	t.Helper()
	node := grouptest.Inventory("mac", "conv1")
	notices := make(chan string, 16)
	devs := &p0d1ScreenDevices{Devices: node.Fleet(), notices: notices}
	convRow := proto.Session{
		MachineID: "mac",
		SessionID: "conv1",
		Cwd:       "/home/u/.persona/assistant",
		Title:     "conv1",
		Status:    proto.StatusIdle,
		Assistant: true,
	}
	devs.setRows(convRow, worker)
	hub := newP0D1ScreenHub(node, devs)
	hub.notices = notices
	st := newP0D1ScreenStore()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":             "mac",
		"main":                   "conv1",
		"agent_card_supervision": "all",
	}); err != nil {
		t.Fatal(err)
	}
	if len(trustedDirs) > 0 {
		if err := st.PutSetting(t.Context(), "tasks.trust", trustedDirs); err != nil {
			t.Fatal(err)
		}
	}
	st.seedSupervisedWorker("todo_worker_1", "conv1", "mac", worker.SessionID, worker.Cwd, worker.Agent)
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(svc.Close)
	return svc, hub, devs
}

func p0d1ScreenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestP0D1TrustedStartupScreensAllowSupervisorHandling(t *testing.T) {
	t.Run("bypass session startup screen is not DecisionInPerson", func(t *testing.T) {
		worker := proto.Session{
			MachineID:      "mac",
			SessionID:      "s_bypass",
			Agent:          "claude",
			PaneID:         "pane_bypass",
			Cwd:            "/code/app",
			PermissionMode: proto.ModeBypass,
			Status:         proto.StatusBlocked,
		}
		svc, hub, devs := newP0D1ScreenRig(t, nil, worker)
		devs.setScreen("s_bypass", p0d1ScreenFixture(t, "claude-2.1.322-bypass-confirm-160.txt"))

		svc.NodeEvent("mac", "sessions.changed", json.RawMessage(`{}`))
		card := p0d1NextValue(t, hub.shown)
		if card.DecisionClass != "" {
			t.Fatalf("bypass startup screen stamped DecisionClass = %q, want empty", card.DecisionClass)
		}
		// Routed to supervisor rather than kept owner-only.
		waitP0D1NoticeContaining(t, hub.notices, "interaction_id="+card.ID)
	})

	t.Run("trusted folder startup dialogs route to supervisor and answer cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
		}{
			{
				name: "trust folder",
				screen: "──────────────────────────────────────────────────────────────\n" +
					" Quick safety check: Is this a project you trust?\n\n" +
					" ❯ 1. Yes, I trust this folder\n" +
					"   2. No, exit\n\n" +
					" Enter to confirm · Esc to cancel\n",
			},
			{
				name: "external imports",
				screen: "──────────────────────────────────────────────────────────────\n" +
					" Allow external CLAUDE.md file imports?\n\n" +
					" ❯ 1. Yes, allow external imports\n" +
					"   2. No, continue without external imports\n\n" +
					" Enter to confirm · Esc to cancel\n",
			},
			{
				name: "bypass mode",
				screen: "──────────────────────────────────────────────────────────────\n" +
					" WARNING: Claude Code running in Bypass Permissions mode\n\n" +
					" ❯ 1. Yes, I accept\n" +
					"   2. No, exit\n\n" +
					" Enter to confirm · Esc to cancel\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				worker := proto.Session{
					MachineID: "mac",
					SessionID: "worker-1",
					Agent:     "claude",
					PaneID:    "pane_1",
					Cwd:       "/code/app",
					Status:    proto.StatusBlocked,
				}
				svc, hub, devs := newP0D1ScreenRig(t, []string{"mac|/code/app|edit"}, worker)
				devs.setScreen("worker-1", tc.screen)

				svc.NodeEvent("mac", "sessions.changed", json.RawMessage(`{}`))
				card := p0d1NextValue(t, hub.shown)
				if card.DecisionClass != "" {
					t.Fatalf("%s in trusted dir stamped DecisionClass = %q, want empty", tc.name, card.DecisionClass)
				}
				waitP0D1NoticeContaining(t, hub.notices, "interaction_id="+card.ID)

				rawArgs, _ := json.Marshal(map[string]any{
					"machine":        "mac",
					"session_id":     "worker-1",
					"interaction_id": card.ID,
					"allow":          true,
				})
				res := svc.Tool(t.Context(), assistant.ToolCall{
					Name:      "interaction_answer",
					MachineID: "mac",
					SessionID: "conv1",
					Arguments: rawArgs,
				})
				if res.IsError {
					t.Fatalf("supervisor could not answer trusted startup dialog %s: %+v", tc.name, res)
				}
				resolved := p0d1NextValue(t, hub.ended)
				if string(resolved.ID) != card.ID || resolved.AnsweredBy != proto.AnsweredByAssistant {
					t.Fatalf("unexpected resolution for %s: %+v", tc.name, resolved)
				}
				keyCalls := devs.keyCalls()
				if len(keyCalls) != 1 {
					t.Fatalf("%s sent %d session.keys calls, want 1", tc.name, len(keyCalls))
				}
				var sent struct {
					Option string `json:"option"`
				}
				if err := json.Unmarshal(keyCalls[0], &sent); err != nil || sent.Option != "1" {
					t.Fatalf("%s expected option 1, got %s", tc.name, string(keyCalls[0]))
				}
			})
		}
	})
}

func TestP0D1RedlineTrustedScreensKeepRiskyAndNodeSpoofingBlocked(t *testing.T) {
	// Even in a trusted directory with bypassPermissions, risky screens remain strictly owner-only.
	for _, tc := range []struct {
		name      string
		agent     string
		screen    string
		wantClass proto.DecisionClass
	}{
		{
			name:      "RiskDelete",
			agent:     "claude",
			screen:    p0d1ScreenFixture(t, "claude-2.1.316-danger-rm-120.txt"),
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "Approaching rate limits",
			agent:     "codex",
			screen:    p0d1ScreenFixture(t, "codex-0.175-rate-limit-picker.txt"),
			wantClass: proto.DecisionInPerson,
		},
		{
			name:  "Money prompt",
			agent: "claude",
			screen: "──────────────────────────────────────────────────────────────\n" +
				" 是否购买升级套餐？\n\n" + // i18n-ignore: money risk redline
				" ❯ 1. Yes\n" +
				"   2. No\n\n" +
				" Enter to confirm · Esc to cancel\n",
			wantClass: proto.DecisionMoney,
		},
		{
			name:      "Unparsed raw screen",
			agent:     "claude",
			screen:    "unparsed prompt",
			wantClass: proto.DecisionInPerson,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := proto.Session{
				MachineID:      "mac",
				SessionID:      "worker-1",
				Agent:          tc.agent,
				PaneID:         "pane_1",
				Cwd:            "/code/app",
				PermissionMode: proto.ModeBypass,
				Status:         proto.StatusBlocked,
				UpdatedAt:      time.Now().UTC(),
			}
			svc, hub, devs := newP0D1ScreenRig(t, []string{"mac|/code/app|edit"}, worker)
			devs.setScreen("worker-1", tc.screen)

			svc.NodeEvent("mac", "sessions.changed", json.RawMessage(`{}`))
			card := p0d1NextValue(t, hub.shown)
			if card.DecisionClass != tc.wantClass {
				t.Fatalf("redline screen %s DecisionClass = %q, want %q", tc.name, card.DecisionClass, tc.wantClass)
			}
			rawArgs, _ := json.Marshal(map[string]any{
				"machine":        "mac",
				"session_id":     "worker-1",
				"interaction_id": card.ID,
				"allow":          true,
			})
			res := svc.Tool(t.Context(), assistant.ToolCall{
				Name:      "interaction_answer",
				MachineID: "mac",
				SessionID: "conv1",
				Arguments: rawArgs,
			})
			if !res.IsError {
				t.Fatalf("supervisor answered redline screen %s in trusted/bypass session: %+v", tc.name, res)
			}
			if got := len(devs.keyCalls()); got != 0 {
				t.Fatalf("redline screen %s sent %d session.keys calls, want 0", tc.name, got)
			}
		})
	}

	// Hub-side classification ignores node-reported DecisionClass on both permission and screen paths.
	t.Run("node spoofed permission DecisionClass is ignored", func(t *testing.T) {
		spoofedPerm := proto.Interaction{
			ID:            "ix_spoof_perm",
			MachineID:     "mac",
			SessionID:     "worker-1",
			Kind:          proto.IxPermission,
			ToolName:      "Bash",
			Summary:       "echo ok",
			DecisionClass: proto.DecisionInPerson,
		}
		if got := ownercard.PermissionClass(spoofedPerm); got != "" {
			t.Fatalf("ownercard.PermissionClass trusted node-reported DecisionClass: got %q", got)
		}
		worker := proto.Session{
			MachineID:      "mac",
			SessionID:      "worker-1",
			Agent:          "claude",
			Cwd:            "/code/app",
			PermissionMode: proto.ModeBypass,
			Status:         proto.StatusWorking,
		}
		svc, hub, _ := newP0D1ScreenRig(t, []string{"mac|/code/app|edit"}, worker)
		reqCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rawPerm, _ := json.Marshal(spoofedPerm)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = svc.NodeRequest(reqCtx, "mac", "interaction.create", rawPerm)
		}()
		card := p0d1NextValue(t, hub.shown)
		if card.DecisionClass != "" {
			t.Fatalf("hub preserved node-reported DecisionClass on permission card: got %q", card.DecisionClass)
		}
		cancel()
		<-done
	})

	t.Run("untrusted session trust dialog remains DecisionInPerson", func(t *testing.T) {
		untrusted := proto.Session{
			MachineID: "mac",
			SessionID: "untrusted-1",
			Agent:     "claude",
			PaneID:    "pane_u",
			Cwd:       "/code/untrusted",
			Status:    proto.StatusBlocked,
		}
		svc, hub, devs := newP0D1ScreenRig(t, []string{"mac|/code/app|edit"}, untrusted)
		devs.setScreen("untrusted-1", p0d1ScreenFixture(t, "claude-2.1.312-trust-162.txt"))

		svc.NodeEvent("mac", "sessions.changed", json.RawMessage(`{}`))
		card := p0d1NextValue(t, hub.shown)
		if card.DecisionClass != proto.DecisionInPerson {
			t.Fatalf("untrusted session trust dialog class = %q, want %q", card.DecisionClass, proto.DecisionInPerson)
		}
		rawArgs, _ := json.Marshal(map[string]any{
			"machine":        "mac",
			"session_id":     "untrusted-1",
			"interaction_id": card.ID,
			"allow":          true,
		})
		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name:      "interaction_answer",
			MachineID: "mac",
			SessionID: "conv1",
			Arguments: rawArgs,
		})
		if !res.IsError {
			t.Fatalf("supervisor answered untrusted trust dialog: %+v", res)
		}
	})
}
