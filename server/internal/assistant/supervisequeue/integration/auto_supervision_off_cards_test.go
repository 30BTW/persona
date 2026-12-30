package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy/cardledger"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

type offCardsStore struct {
	*setupTestStore
	custody   map[[2]string]db.CustodyRow
	resumable []proto.Interaction
	records   map[string]db.InteractionRecord
}

func newOffCardsStore() *offCardsStore {
	return &offCardsStore{
		setupTestStore: newSetupTestStore(),
		custody:        map[[2]string]db.CustodyRow{},
		records:        map[string]db.InteractionRecord{},
	}
}

func (s *offCardsStore) PutCustody(_ context.Context, r db.CustodyRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.custody[[2]string{r.ChildMachine, r.ChildSession}] = r
	return nil
}

func (s *offCardsStore) PutSettings(_ context.Context, values map[string]any) error {
	for k, v := range values {
		if err := s.PutSetting(context.Background(), k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *offCardsStore) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.custody[[2]string{machine, session}]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (s *offCardsStore) ExpireStaleInteractions(context.Context) ([]proto.Interaction, []proto.Interaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.resumable), nil, nil
}

func (s *offCardsStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

type offCardsHub struct {
	mu           sync.Mutex
	sessions     map[string][]proto.Session
	sessionItems map[string][]proto.Item
	screens      map[string]string
	sends        []recordedSend
	shown        map[string]proto.Interaction
	shownHistory []proto.Interaction
	pushes       []assistant.NotifyRequest
}

func newOffCardsHub(serverSessions, macSessions []proto.Session) *offCardsHub {
	return &offCardsHub{
		sessions: map[string][]proto.Session{
			"server": serverSessions,
			"mac":    macSessions,
		},
		sessionItems: map[string][]proto.Item{},
		screens:      map[string]string{},
		shown:        map[string]proto.Interaction{},
	}
}

func (h *offCardsHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Owner:     "owner",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *offCardsHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(h.sessions[call.Device])})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		return json.Marshal(map[string]any{"items": slices.Clone(h.sessionItems[in.SessionID])})
	case "session.screen":
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		return json.Marshal(map[string]any{"text": h.screens[in.SessionID], "dialog_rev": "rev1"})
	case assistant.DeviceSessionSend, assistantwire.DeviceAssistantSend:
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.sends = append(h.sends, recordedSend{SessionID: in.SessionID, Text: in.Text})
		return json.Marshal(map[string]any{"ok": true})
	}
	return json.RawMessage(`{}`), nil
}

func (*offCardsHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }

func (h *offCardsHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	switch {
	case call.Method == "devices.list":
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{
				{ID: "server", Name: "hub", Online: true, Reachable: true},
				{ID: "mac", Name: "workstation", Online: true, Reachable: true},
			},
		})
	case call.AppID == assistant.AppInteractions && call.Method == assistantwire.InteractionsGet:
		var in struct {
			InteractionID string `json:"interaction_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		ix, ok := h.shown[in.InteractionID]
		h.mu.Unlock()
		if ok {
			return json.Marshal(map[string]any{"ok": true, "interaction": ix})
		}
		return json.Marshal(map[string]any{"ok": false})
	}
	return json.RawMessage(`{}`), nil
}

func (h *offCardsHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.pushes = append(h.pushes, req)
	h.mu.Unlock()
	devices := 1
	return assistant.NotifyResult{OK: true, Devices: &devices}, nil
}

func (*offCardsHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*offCardsHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*offCardsHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (h *offCardsHub) Tell(event string, payload any) error {
	switch event {
	case assistantwire.EventFleetInteraction:
		fi := payload.(assistantwire.FleetInteraction)
		h.mu.Lock()
		h.shown[fi.Interaction.ID] = fi.Interaction
		h.shownHistory = append(h.shownHistory, fi.Interaction)
		h.mu.Unlock()
	case assistantwire.EventFleetInteractions:
		fi := payload.(assistantwire.FleetInteractions)
		h.mu.Lock()
		for _, ix := range fi.Interactions {
			if ix.ID != "" {
				h.shown[ix.ID] = ix
			}
		}
		h.mu.Unlock()
	}
	return nil
}

func (h *offCardsHub) card(id string) (proto.Interaction, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ix, ok := h.shown[id]
	return ix, ok
}

func (h *offCardsHub) cardMatching(match func(proto.Interaction) bool) (proto.Interaction, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ix := range h.shown {
		if match(ix) {
			return ix, true
		}
	}
	return proto.Interaction{}, false
}

func (h *offCardsHub) pushCount(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.pushes {
		if p.Notification.CardID == id || (p.Notification.Interaction != nil && p.Notification.Interaction.ID == id) {
			n++
		}
	}
	return n
}

func (h *offCardsHub) hasSend(to, needle string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sends {
		if s.SessionID == to && strings.Contains(s.Text, needle) {
			return true
		}
	}
	return false
}

func (h *offCardsHub) sendsTo(to string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, s := range h.sends {
		if s.SessionID == to {
			out = append(out, s.Text)
		}
	}
	return out
}

func ledgerCounts(t *testing.T, st *offCardsStore) (bySource map[string]int, catZero int) {
	t.Helper()
	var days map[string][]cardpolicy.LedgerCount
	ok, err := st.Setting(t.Context(), cardledger.DaysKey, &days)
	if err != nil {
		t.Fatalf("read card ledger: %v", err)
	}
	bySource = map[string]int{}
	if !ok {
		return bySource, 0
	}
	for _, rows := range days {
		for _, r := range rows {
			bySource[r.Source] += r.N
			if r.Category == cardpolicy.LedgerCatNone {
				catZero += r.N
			}
		}
	}
	return bySource, catZero
}

type offCardsDevices struct {
	ports.Devices
	hub *offCardsHub
}

func newOffCardsDevices(hub *offCardsHub) *offCardsDevices {
	return &offCardsDevices{Devices: devices.New(devices.Options{}), hub: hub}
}

func (d *offCardsDevices) Has(id string) bool         { return id == "server" || id == "mac" }
func (d *offCardsDevices) Canonical(id string) string { return id }
func (d *offCardsDevices) ConnectedNodeIDs() []string { return []string{"server", "mac"} }
func (d *offCardsDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "hub", Online: true, Reachable: true},
		{ID: "mac", Name: "workstation", Online: true, Reachable: true},
	}
}
func (d *offCardsDevices) Summary(id string) (devices.Summary, bool) {
	for _, s := range d.List() {
		if s.ID == id {
			return s, true
		}
	}
	return devices.Summary{}, false
}
func (d *offCardsDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}
func (d *offCardsDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	rows, ok := d.hub.sessions[id]
	return slices.Clone(rows), ok
}
func (d *offCardsDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *offCardsDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range rows {
		row := rows[i]
		if keep(&row) {
			out = append(out, row)
		}
	}
	return out, true
}
func (d *offCardsDevices) Session(id, session string) (proto.Session, bool) {
	rows, _ := d.Sessions(id)
	for _, row := range rows {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}

func newOffCardsEnv(t *testing.T, autoMode, cardScope string) (*assistant.Service, *offCardsStore, *offCardsHub) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	st := newOffCardsStore()
	st.seedSetting("assistant", map[string]any{
		"machine_id":                       "server",
		"main":                             "main-conv",
		"main_machine_id":                  "server",
		"leaders":                          []string{"lead1"},
		"background_supervisor":            "bg1",
		"background_supervisor_machine_id": "server",
		"background_supervisor_at":         now,
		"main_tasks_quiet":                 false,
		"auto_supervision_mode":            autoMode,
		"agent_card_supervision":           cardScope,
	})
	st.todos = []db.TodoRow{
		{ID: "todo_lead", Title: "Lead task", Origin: "lead1", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_main", Title: "Main task", Origin: "main-conv", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_sched", Title: "Scheduled task", Origin: "main-conv", CreatedAt: now, UpdatedAt: now},
	}
	st.supervision = []db.TodoSupervisionRow{
		{TodoID: "todo_lead", Supervisor: "lead1", State: "working", UpdatedAt: now},
		{TodoID: "todo_main", Supervisor: "main-conv", State: "working", UpdatedAt: now},
		{TodoID: "todo_sched", Supervisor: "main-conv", State: "working", UpdatedAt: now},
	}
	st.agents = []db.TodoAgentRow{
		{TodoID: "todo_lead", MachineID: "mac", SessionID: "worker-1", Title: "Worker 1", Cwd: "/code/app", Agent: "claude", LinkedAt: now},
		{TodoID: "todo_main", MachineID: "mac", SessionID: "worker-2", Title: "Worker 2", Cwd: "/code/app", Agent: "claude", LinkedAt: now},
		{TodoID: "todo_lead", MachineID: "mac", SessionID: "worker-3", Title: "Worker 3", Cwd: "/code/app", Agent: "claude", LinkedAt: now},
		{TodoID: "todo_lead", MachineID: "mac", SessionID: "worker-4", Title: "Worker 4", Cwd: "/code/app", Agent: "claude", LinkedAt: now},
		{TodoID: "todo_main", MachineID: "mac", SessionID: "worker-5", Title: "Worker 5", Cwd: "/code/app", Agent: "claude", LinkedAt: now},
		{TodoID: "todo_sched", MachineID: "server", SessionID: "sched-conv", Title: "Scheduled Assistant", Cwd: "/code/sched", Agent: "claude", LinkedAt: now},
	}
	for _, pair := range [][3]string{
		{"worker-1", "lead1", "todo_lead"},
		{"worker-2", "main-conv", "todo_main"},
		{"worker-3", "lead1", "todo_lead"},
		{"worker-4", "lead1", "todo_lead"},
		{"worker-5", "main-conv", "todo_main"},
	} {
		st.custody[[2]string{"mac", pair[0]}] = db.CustodyRow{
			ChildMachine: "mac", ChildSession: pair[0],
			ParentKind: db.CustodyParentConversation, ParentMachine: "server", ParentSession: pair[1],
			Origin: "todo", TodoID: pair[2],
		}
	}
	st.seedSetting("assistant.origins", map[string]any{
		"sched-conv": map[string]any{"machine_id": "server", "origin": "task", "by": "task_scheduled"},
	})
	bgTurn := []proto.Item{{
		Role: "user", Kind: proto.KindText, Text: "Scheduled patrol check",
		Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		TS:     now,
	}}
	hub := newOffCardsHub(
		[]proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
			{MachineID: "server", SessionID: "lead1", Assistant: true, Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
			{MachineID: "server", SessionID: "bg1", Assistant: true, Agent: "claude", Title: "Background", Status: proto.StatusIdle, UpdatedAt: now},
			{MachineID: "server", SessionID: "sched-conv", Assistant: true, Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
		},
		[]proto.Session{
			{MachineID: "mac", SessionID: "worker-1", Title: "Worker 1", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
			{MachineID: "mac", SessionID: "worker-2", Title: "Worker 2", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
			{MachineID: "mac", SessionID: "worker-3", Title: "Worker 3", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
			{MachineID: "mac", SessionID: "worker-4", Title: "Worker 4", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
			{MachineID: "mac", SessionID: "worker-5", Title: "Worker 5", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
			{MachineID: "mac", SessionID: "standalone-1", Title: "Manual Agent", Cwd: "/code/spike", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
		},
	)
	hub.sessionItems["main-conv"] = bgTurn
	hub.sessionItems["lead1"] = bgTurn
	hub.sessionItems["sched-conv"] = bgTurn

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: newOffCardsDevices(hub),
		Store:   func() assistant.Store { return st },
	})
	t.Cleanup(svc.Close)
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions["server"]})
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "mac", Sessions: hub.sessions["mac"]})
	return svc, st, hub
}

func raiseCardAsync(t *testing.T, ctx context.Context, svc *assistant.Service, ix proto.Interaction) <-chan proto.Resolution {
	t.Helper()
	out := make(chan proto.Resolution, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{"interaction": ix})
		res, _, _ := svc.NodeRequest(ctx, ix.MachineID, "interaction.create", raw)
		var r proto.Resolution
		if b, err := json.Marshal(res); err == nil {
			_ = json.Unmarshal(b, &r)
		}
		out <- r
	}()
	return out
}

func raiseNativeCodexChildAsync(t *testing.T, ctx context.Context, svc *assistant.Service, ix proto.Interaction, parentSession string) <-chan proto.Resolution {
	t.Helper()
	out := make(chan proto.Resolution, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{
			"interaction":             ix,
			"codex_parent_session_id": parentSession,
		})
		res, _, _ := svc.NodeRequest(ctx, ix.MachineID, "interaction.create", raw)
		var r proto.Resolution
		if b, err := json.Marshal(res); err == nil {
			_ = json.Unmarshal(b, &r)
		}
		out <- r
	}()
	return out
}

func getAssistantJSON(t *testing.T, svc *assistant.Service) map[string]any {
	t.Helper()
	rec := serveJSONRequest(t, svc, http.MethodGet, "/api/v1/assistant", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant: %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	return out
}

func putAssistantJSON(t *testing.T, svc *assistant.Service, body string) map[string]any {
	t.Helper()
	rec := serveJSONRequest(t, svc, http.MethodPut, "/api/v1/assistant", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	return out
}

func TestAutoSupervisionOffRoutesOrdinaryDispatchedAgentCardsToOwner(t *testing.T) {
	defer assistant.SetSuperviseTimings(20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)()
	for _, scope := range []string{cardpolicy.SupervisionMainOnly, cardpolicy.SupervisionAll} {
		t.Run("scope="+scope, func(t *testing.T) {
			svc, st, hub := newOffCardsEnv(t, "off", scope)
			now := time.Now().UTC()

			// Stored settings remain untouched while auto_supervision_mode is off.
			view := getAssistantJSON(t, svc)
			if view["auto_supervision_mode"] != "off" || view["auto_supervision_messages"] != false {
				t.Fatalf("unexpected auto_supervision view: mode=%v messages=%v", view["auto_supervision_mode"], view["auto_supervision_messages"])
			}
			if view["agent_card_supervision"] != scope || view["agent_cards_to_owner"] != false {
				t.Fatalf("stored card supervision setting mutated: scope=%v toOwner=%v", view["agent_card_supervision"], view["agent_cards_to_owner"])
			}
			for key, want := range map[string]string{
				"assistant.agent_card_supervision": scope,
				"assistant.agent_cards_to_owner":   "false",
			} {
				res := svc.Tool(t.Context(), assistant.ToolCall{
					Name: "persona_settings", MachineID: "server", SessionID: "main-conv",
					Arguments: json.RawMessage(`{"action":"get","key":"` + key + `"}`),
				})
				if res.IsError || len(res.Content) == 0 || res.Content[0].Text != want {
					t.Fatalf("persona_settings get %s = %+v, want %q", key, res, want)
				}
			}

			// 1. Dispatched worker ordinary permission, plan, question, native child permission, and standalone agent permission.
			perm := proto.Interaction{
				ID: "ix_off_perm", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "go test ./...", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			plan := proto.Interaction{
				ID: "ix_off_plan", MachineID: "mac", SessionID: "worker-2", Kind: proto.IxPlan,
				ToolName: "ExitPlanMode", Plan: "1. Update route\n2. Run tests", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			question := proto.Interaction{
				ID: "ix_off_q", MachineID: "mac", SessionID: "worker-3", Kind: proto.IxQuestion,
				ToolName: "AskUserQuestion", Questions: []proto.Question{{Question: "Use table-driven tests?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			screenCard := proto.Interaction{
				ID: "ix_off_screen", MachineID: "mac", SessionID: "worker-4", Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Do you want to proceed?", Command: "go test ./...", Rev: "r1",
					Options: []screen.Option{{Key: "1", Label: "Yes", Keys: []string{"1"}}, {Key: "2", Label: "No", Keys: []string{"2"}}},
				},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			child := proto.Interaction{
				ID: "codex-off-child", MachineID: "mac", SessionID: "codex-unlisted-child", Kind: proto.IxPermission,
				Agent: "codex", ToolName: "Bash", Summary: "git diff", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			standalone := proto.Interaction{
				ID: "ix_off_standalone", MachineID: "mac", SessionID: "standalone-1", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "ls -la", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			sixClass := proto.Interaction{
				ID: "ix_off_outbound", MachineID: "mac", SessionID: "worker-5", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "Publish announcement", OutwardWrite: true,
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}

			cardCtx, cancelCards := context.WithCancel(t.Context())
			defer cancelCards()
			_ = raiseCardAsync(t, cardCtx, svc, perm)
			_ = raiseCardAsync(t, cardCtx, svc, plan)
			_ = raiseCardAsync(t, cardCtx, svc, question)
			_ = raiseCardAsync(t, cardCtx, svc, screenCard)
			_ = raiseNativeCodexChildAsync(t, cardCtx, svc, child, "worker-1")
			_ = raiseCardAsync(t, cardCtx, svc, standalone)
			_ = raiseCardAsync(t, cardCtx, svc, sixClass)

			ordinaryIDs := []string{perm.ID, plan.ID, question.ID, screenCard.ID, child.ID, standalone.ID}
			for _, id := range append(slices.Clone(ordinaryIDs), sixClass.ID) {
				waitUntil(t, "card "+id+" shown directly to owner", func() bool {
					ix, ok := hub.card(id)
					return ok && !ix.Delegating && hub.pushCount(id) > 0
				})
			}

			// Verify ledger: ordinary cards recorded under agent_cards_to_owner, six-class under outbound_write, 0 cat-0 bugs.
			waitUntil(t, "card ledger recorded owner-routed cards", func() bool {
				bySrc, _ := ledgerCounts(t, st)
				return bySrc["agent_cards_to_owner"] >= len(ordinaryIDs) && bySrc["outbound_write"] == 1
			})
			bySrc, catZero := ledgerCounts(t, st)
			if catZero != 0 {
				t.Fatalf("unexpected category-0 ledger bugs while auto_supervision_mode=off: catZero=%d bySrc=%+v", catZero, bySrc)
			}

			// Zero supervisor messages sent to lead1 or main-conv.
			if got := append(hub.sendsTo("lead1"), hub.sendsTo("main-conv")...); len(got) != 0 {
				t.Fatalf("supervisors received unexpected messages while auto_supervision_mode=off: %q", got)
			}

			// Supervisors have no route to answer owner-routed approvals while auto_supervision_mode=off.
			for _, pair := range [][2]string{
				{"worker-1", perm.ID},
				{"codex-unlisted-child", child.ID},
			} {
				refused := svc.Tool(t.Context(), assistant.ToolCall{
					Name: "interaction_answer", MachineID: "server", SessionID: "lead1",
					Arguments: json.RawMessage(`{"machine":"mac","session_id":"` + pair[0] + `","interaction_id":"` + pair[1] + `","allow":true,"reason":"should not hold route"}`),
				})
				if !refused.IsError {
					t.Fatalf("supervisor answered owner-routed card %s while auto_supervision_mode=off: %+v", pair[1], refused)
				}
			}

			// Cancel the initial cards cleanly before checking re-enabling.
			cancelCards()

			// Turning auto_supervision_mode back to "all" resumes the untouched stored agent_card_supervision scope.
			putAssistantJSON(t, svc, `{"auto_supervision_mode":"all"}`)
			afterOn := proto.Interaction{
				ID: "ix_after_re_enable", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "go test ./...", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
			}
			_ = raiseCardAsync(t, t.Context(), svc, afterOn)
			waitUntil(t, "re-enabled supervision holds worker card again", func() bool {
				ix, ok := hub.card(afterOn.ID)
				return ok && ix.Delegating && hub.hasSend("lead1", "interaction_id="+afterOn.ID)
			})
			if hub.pushCount(afterOn.ID) != 0 {
				t.Fatalf("re-enabled supervised card pushed to owner: %d", hub.pushCount(afterOn.ID))
			}
		})
	}
}

func TestSwitchingAutoSupervisionOffReleasesHeldOrdinaryAgentCards(t *testing.T) {
	defer assistant.SetSuperviseTimings(20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)()
	for _, tc := range []struct {
		name      string
		cardScope string
		putBody   string
	}{
		{"main_only_via_mode", cardpolicy.SupervisionMainOnly, `{"auto_supervision_mode":"off"}`},
		{"all_via_legacy_switch", cardpolicy.SupervisionAll, `{"auto_supervision_messages":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, hub := newOffCardsEnv(t, "all", tc.cardScope)
			now := time.Now().UTC()

			workerPerm := proto.Interaction{
				ID: "ix_held_worker_p", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "go test ./...", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			workerQ := proto.Interaction{
				ID: "ix_held_worker_q", MachineID: "mac", SessionID: "worker-2", Kind: proto.IxQuestion,
				ToolName: "AskUserQuestion", Questions: []proto.Question{{Question: "Keep cache?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			workerScreen := proto.Interaction{
				ID: "ix_held_worker_scr", MachineID: "mac", SessionID: "worker-3", Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Do you want to proceed?", Command: "go test ./...", Rev: "r1",
					Options: []screen.Option{{Key: "1", Label: "Yes", Keys: []string{"1"}}, {Key: "2", Label: "No", Keys: []string{"2"}}},
				},
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			childPerm := proto.Interaction{
				ID: "codex-held-child", MachineID: "mac", SessionID: "codex-child-held", Kind: proto.IxPermission,
				Agent: "codex", ToolName: "Bash", Summary: "git status", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			leadInternal := proto.Interaction{
				ID: "ix_held_lead_internal", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}
			schedInternal := proto.Interaction{
				ID: "ix_held_sched_internal", MachineID: "server", SessionID: "sched-conv", Kind: proto.IxPermission,
				ToolName: "Bash", Summary: "ls /var/tmp", ToolInput: json.RawMessage(`{"command":"ls /var/tmp"}`),
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			}

			_ = raiseCardAsync(t, t.Context(), svc, workerPerm)
			_ = raiseCardAsync(t, t.Context(), svc, workerQ)
			_ = raiseCardAsync(t, t.Context(), svc, workerScreen)
			_ = raiseNativeCodexChildAsync(t, t.Context(), svc, childPerm, "worker-1")
			leadDone := raiseCardAsync(t, t.Context(), svc, leadInternal)
			schedDone := raiseCardAsync(t, t.Context(), svc, schedInternal)

			heldOrdinary := []string{workerPerm.ID, workerQ.ID, workerScreen.ID, childPerm.ID}
			if tc.cardScope == cardpolicy.SupervisionAll {
				standalone := proto.Interaction{
					ID: "ix_held_standalone", MachineID: "mac", SessionID: "standalone-1", Kind: proto.IxPermission,
					ToolName: "Bash", Summary: "pwd", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
				}
				_ = raiseCardAsync(t, t.Context(), svc, standalone)
				heldOrdinary = append(heldOrdinary, standalone.ID)
			}

			for _, id := range append(slices.Clone(heldOrdinary), leadInternal.ID, schedInternal.ID) {
				waitUntil(t, "card "+id+" held before switch", func() bool {
					ix, ok := hub.card(id)
					return ok && ix.Delegating
				})
				if hub.pushCount(id) != 0 {
					t.Fatalf("held card %s pushed before switch", id)
				}
			}

			// Switch automatic supervision off live.
			view := putAssistantJSON(t, svc, tc.putBody)
			if view["auto_supervision_mode"] != "off" || view["agent_card_supervision"] != tc.cardScope || view["agent_cards_to_owner"] != false {
				t.Fatalf("unexpected view after live switch: mode=%v scope=%v toOwner=%v",
					view["auto_supervision_mode"], view["agent_card_supervision"], view["agent_cards_to_owner"])
			}

			// All ordinary Agent cards are released immediately to the owner (Delegating == false) and each task pushes once.
			for _, id := range heldOrdinary {
				waitUntil(t, "ordinary card "+id+" released to owner", func() bool {
					ix, ok := hub.card(id)
					return ok && !ix.Delegating
				})
			}
			waitUntil(t, "released todo_lead cards pushed as one", func() bool {
				return hub.pushCount(workerPerm.ID)+hub.pushCount(workerScreen.ID)+hub.pushCount(childPerm.ID) == 1
			})
			waitUntil(t, "released todo_main card pushed", func() bool {
				return hub.pushCount(workerQ.ID) == 1
			})
			if tc.cardScope == cardpolicy.SupervisionAll {
				waitUntil(t, "released standalone card pushed", func() bool {
					return hub.pushCount("ix_held_standalone") == 1
				})
			}

			// Native child can no longer be answered by its former supervisor after release.
			childAns := svc.Tool(t.Context(), assistant.ToolCall{
				Name: "interaction_answer", MachineID: "server", SessionID: "lead1",
				Arguments: json.RawMessage(`{"machine":"mac","session_id":"codex-child-held","interaction_id":"` + childPerm.ID + `","allow":true,"reason":"late"}`),
			})
			if !childAns.IsError {
				t.Fatalf("former supervisor answered released native child card: %+v", childAns)
			}

			// Negative boundary: internal safety cards of lead1 and sched-conv MUST stay held by their reviewer (main-conv) and never push to owner.
			for _, id := range []string{leadInternal.ID, schedInternal.ID} {
				ix, ok := hub.card(id)
				if !ok || !ix.Delegating {
					t.Fatalf("internal safety card %s was wrongly released on auto_supervision_mode=off: %+v", id, ix)
				}
				if hub.pushCount(id) != 0 {
					t.Fatalf("internal safety card %s leaked push to owner", id)
				}
			}
			// Reviewer (main-conv) can still approve both internal safety cards.
			for _, pair := range []struct {
				session, id string
				ch          <-chan proto.Resolution
			}{
				{"lead1", leadInternal.ID, leadDone},
				{"sched-conv", schedInternal.ID, schedDone},
			} {
				res := svc.Tool(t.Context(), assistant.ToolCall{
					Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
					Arguments: json.RawMessage(`{"machine":"server","session_id":"` + pair.session + `","interaction_id":"` + pair.id + `","allow":true,"reason":"verified internal"}`),
				})
				if res.IsError {
					t.Fatalf("reviewer failed to answer internal safety card %s: %+v", pair.id, res)
				}
				select {
				case <-pair.ch:
				case <-time.After(4 * time.Second):
					t.Fatalf("internal safety card %s did not settle", pair.id)
				}
			}

			wantPushes := 2 // one coalesced push for todo_lead, one for todo_main
			if tc.cardScope == cardpolicy.SupervisionAll {
				wantPushes = 3 // plus one for standalone-1
			}
			waitUntil(t, "released cards recorded in card ledger", func() bool {
				bySrc, _ := ledgerCounts(t, st)
				return bySrc["agent_cards_to_owner"] >= wantPushes
			})
			bySrc, catZero := ledgerCounts(t, st)
			if catZero != 0 || bySrc["agent_cards_to_owner"] < wantPushes {
				t.Fatalf("unexpected ledger after live release: catZero=%d bySrc=%+v want>=%d", catZero, bySrc, wantPushes)
			}
		})
	}
}

func TestAutoSupervisionOffPreservesInternalSafetyReviewersWithoutDeadlock(t *testing.T) {
	defer assistant.SetSuperviseTimings(20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)()
	svc, _, hub := newOffCardsEnv(t, "off", cardpolicy.SupervisionMainOnly)
	now := time.Now().UTC()

	// 1. supervisorConversation (lead1 -> main-conv) internal permission: delivered via non-superviseTool relay, never deadlocks.
	leadPerm := proto.Interaction{
		ID: "ix_safe_lead", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	leadDone := raiseCardAsync(t, t.Context(), svc, leadPerm)
	waitUntil(t, "lead1 internal permission delivered to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+leadPerm.ID)
	})
	if hub.pushCount(leadPerm.ID) != 0 {
		t.Fatal("lead1 internal permission pushed to owner")
	}
	ans := svc.Tool(t.Context(), assistant.ToolCall{
		Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
		Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + leadPerm.ID + `","allow":true,"reason":"safe read"}`),
	})
	if ans.IsError {
		t.Fatalf("main-conv could not answer lead1 internal permission while off: %+v", ans)
	}
	select {
	case <-leadDone:
	case <-time.After(4 * time.Second):
		t.Fatal("lead1 internal permission did not resolve")
	}

	// 2. supervisorConversation (main-conv -> bg1) internal permission: delivered to bg1, never deadlocks.
	mainPerm := proto.Interaction{
		ID: "ix_safe_main", MachineID: "server", SessionID: "main-conv", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	_ = raiseCardAsync(t, t.Context(), svc, mainPerm)
	waitUntil(t, "main-conv internal permission delivered to bg1", func() bool {
		return hub.hasSend("bg1", "interaction_id="+mainPerm.ID)
	})
	if hub.pushCount(mainPerm.ID) != 0 {
		t.Fatal("main-conv internal permission pushed to owner")
	}

	// 3. unattendedAssistantConversation (sched-conv, even linked to an open to-do!) keeps its reviewer (main-conv).
	schedPerm := proto.Interaction{
		ID: "ix_safe_sched", MachineID: "server", SessionID: "sched-conv", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	_ = raiseCardAsync(t, t.Context(), svc, schedPerm)
	waitUntil(t, "sched-conv unattended permission delivered to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+schedPerm.ID)
	})
	if hub.pushCount(schedPerm.ID) != 0 {
		t.Fatal("sched-conv unattended permission pushed to owner")
	}

	// 4. Internal ask_user from a dispatched worker keeps its reviewer (lead1 -> main/supervisor via handNonOwnerCard).
	askRes := svc.Tool(t.Context(), assistant.ToolCall{
		Name: "ask_user", MachineID: "mac", SessionID: "worker-1",
		Arguments: json.RawMessage(`{"decision_scope":"internal","wait":false,"questions":[{"question":"Which shard?","options":[{"label":"A"},{"label":"B"}]}]}`),
	})
	if askRes.IsError {
		t.Fatalf("internal ask_user failed: %+v", askRes)
	}
	var askCard proto.Interaction
	waitUntil(t, "internal ask_user delivered to reviewer", func() bool {
		ix, ok := hub.cardMatching(func(c proto.Interaction) bool { return c.ToolName == "ask_user" && c.SessionID == "worker-1" })
		if !ok {
			return false
		}
		askCard = ix
		return hub.hasSend("lead1", "interaction_id="+ix.ID) || hub.hasSend("main-conv", "interaction_id="+ix.ID)
	})
	if hub.pushCount(askCard.ID) != 0 {
		t.Fatal("internal ask_user pushed to owner while auto_supervision_mode=off")
	}

	// 5. Internal maintenance extension_approval keeps its reviewer (main-conv).
	extPerm := proto.Interaction{
		ID: "ix_safe_ext", MachineID: "mac", SessionID: "", Kind: proto.IxPermission,
		ToolName: "enkeep_rerun", SessionTitle: "Persona", Summary: "Rerun extraction",
		ToolInput: json.RawMessage(`{"from":"2026-10-27"}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	_ = raiseCardAsync(t, t.Context(), svc, extPerm)
	waitUntil(t, "extension_approval delivered to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+extPerm.ID)
	})
	if hub.pushCount(extPerm.ID) != 0 {
		t.Fatal("internal extension_approval pushed to owner")
	}

	// 6. device_control approval from lead1 keeps its reviewer (main-conv).
	devCtrl := proto.Interaction{
		ID: "ix_safe_devctrl", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
		ToolName: "iphone_do", SessionTitle: "Persona", Summary: "Check calendar",
		ToolInput: json.RawMessage(`{"action":"read"}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	_ = raiseCardAsync(t, t.Context(), svc, devCtrl)
	waitUntil(t, "device_control delivered to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+devCtrl.ID)
	})
	if hub.pushCount(devCtrl.ID) != 0 {
		t.Fatal("internal device_control pushed to owner")
	}

	// 7. Fail-closed boundary: unknown unlisted session (session.get -> ok:false) stays with reviewer and never leaks to owner.
	ghost := proto.Interaction{
		ID: "ix_safe_ghost", MachineID: "mac", SessionID: "ghost-unlisted", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "ls", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	_ = raiseCardAsync(t, t.Context(), svc, ghost)
	waitUntil(t, "unknown unlisted session routed fail-closed to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+ghost.ID)
	})
	if hub.pushCount(ghost.ID) != 0 {
		t.Fatal("unknown unlisted session leaked push to owner")
	}
}

func TestAutoSupervisionOffRestartRecoveryDoesNotRelockOrdinaryAgentCards(t *testing.T) {
	defer assistant.SetSuperviseTimings(20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)()
	now := time.Now().UTC().Truncate(time.Second)
	st := newOffCardsStore()
	st.seedSetting("assistant", map[string]any{
		"machine_id":                       "server",
		"main":                             "main-conv",
		"main_machine_id":                  "server",
		"leaders":                          []string{"lead1"},
		"background_supervisor":            "bg1",
		"background_supervisor_machine_id": "server",
		"main_tasks_quiet":                 false,
		"auto_supervision_mode":            "off",
		"agent_card_supervision":           cardpolicy.SupervisionMainOnly,
	})
	st.todos = []db.TodoRow{{ID: "todo_lead", Title: "Lead task", Origin: "lead1", CreatedAt: now, UpdatedAt: now}}
	st.supervision = []db.TodoSupervisionRow{{TodoID: "todo_lead", Supervisor: "lead1", State: "working", UpdatedAt: now}}
	st.agents = []db.TodoAgentRow{{TodoID: "todo_lead", MachineID: "mac", SessionID: "worker-1", Title: "Worker 1", Cwd: "/code/app", Agent: "claude", LinkedAt: now}}
	st.custody[[2]string{"mac", "worker-1"}] = db.CustodyRow{
		ChildMachine: "mac", ChildSession: "worker-1",
		ParentKind: db.CustodyParentConversation, ParentMachine: "server", ParentSession: "lead1",
		Origin: "todo", TodoID: "todo_lead",
	}

	workerRestored := proto.Interaction{
		ID: "ix_restart_worker", MachineID: "mac", SessionID: "worker-1", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "go test ./...", CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
	}
	leadRestored := proto.Interaction{
		ID: "ix_restart_lead", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
		ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
		CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
	}
	st.resumable = []proto.Interaction{workerRestored, leadRestored}
	st.records[workerRestored.ID] = db.InteractionRecord{Status: "pending", Interaction: workerRestored}
	st.records[leadRestored.ID] = db.InteractionRecord{Status: "pending", Interaction: leadRestored}

	hub := newOffCardsHub(
		[]proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Status: proto.StatusIdle, UpdatedAt: now},
			{MachineID: "server", SessionID: "lead1", Assistant: true, Status: proto.StatusIdle, UpdatedAt: now},
			{MachineID: "server", SessionID: "bg1", Assistant: true, Status: proto.StatusIdle, UpdatedAt: now},
		},
		[]proto.Session{
			{MachineID: "mac", SessionID: "worker-1", Title: "Worker 1", Cwd: "/code/app", Agent: "claude", Status: proto.StatusBlocked, UpdatedAt: now},
		},
	)
	hub.sessionItems["lead1"] = []proto.Item{{
		Role: "user", Kind: proto.KindText, Text: "Supervision round",
		Source: &proto.MessageSource{Kind: proto.SourceSupervision}, TS: now,
	}}

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: newOffCardsDevices(hub),
		Store:   func() assistant.Store { return st },
	})
	defer svc.Close()
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions["server"]})
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "mac", Sessions: hub.sessions["mac"]})
	svc.FleetUp(t.Context())

	// Restored worker card is shown directly to the owner (Delegating == false) and not routed to lead1.
	waitUntil(t, "restored worker card shown unrouted to owner", func() bool {
		ix, ok := hub.card(workerRestored.ID)
		return ok && !ix.Delegating
	})
	if hub.hasSend("lead1", "interaction_id="+workerRestored.ID) {
		t.Fatal("restored ordinary Agent card was routed to supervisor while auto_supervision_mode=off")
	}

	// Restored internal card of lead1 keeps its reviewer (main-conv) via non-superviseTool relay.
	waitUntil(t, "restored lead1 internal card re-routed to main-conv", func() bool {
		return hub.hasSend("main-conv", "interaction_id="+leadRestored.ID)
	})
	if ix, ok := hub.card(leadRestored.ID); !ok || !ix.Delegating {
		t.Fatalf("restored lead1 internal card lost its reviewer route: %+v", ix)
	}
}
