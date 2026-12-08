package autonomy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type autonomyTestHub struct {
	mu       sync.Mutex
	devices  []assistant.Device
	sessions map[string][]proto.Session
	cards    chan proto.Interaction
	seenCard map[string]bool
}

func newAutonomyTestHub(devices ...assistant.Device) *autonomyTestHub {
	return &autonomyTestHub{
		devices:  devices,
		sessions: map[string][]proto.Session{},
		cards:    make(chan proto.Interaction, 32),
		seenCard: map[string]bool{},
	}
}

func (*autonomyTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *autonomyTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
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
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*autonomyTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*autonomyTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*autonomyTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*autonomyTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*autonomyTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (h *autonomyTestHub) recordCard(ix proto.Interaction) {
	if ix.ID == "" {
		return
	}
	h.mu.Lock()
	if !h.seenCard[ix.ID] {
		h.seenCard[ix.ID] = true
		select {
		case h.cards <- ix:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *autonomyTestHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := payload.(assistantwire.FleetInteraction); ok {
			h.recordCard(fi.Interaction)
		}
	}
	return nil
}

func (h *autonomyTestHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	for _, ix := range snap.Interactions {
		h.recordCard(ix)
	}
	return assistant.SnapshotResult{}, nil
}

func (h *autonomyTestHub) cardCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.cards)
}

func doHTTP(t *testing.T, svc *assistant.Service, method, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

type autonomyMemStore struct {
	*platformtest.MemStore
	casMu sync.Mutex
	plans map[string]db.TaskPlanRow
	feed  []db.FeedRow
}

func (st *autonomyMemStore) CompareSetting(ctx context.Context, key string, expected int64, v any) (bool, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	var cur struct {
		Revision int64 `json:"revision"`
	}
	if _, err := st.Setting(ctx, key, &cur); err != nil {
		return false, err
	}
	if cur.Revision != expected {
		return false, nil
	}
	if err := st.PutSetting(ctx, key, v); err != nil {
		return false, err
	}
	return true, nil
}

func (st *autonomyMemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	if st.plans == nil {
		st.plans = map[string]db.TaskPlanRow{}
	}
	p.Tasks = slices.Clone(p.Tasks)
	st.plans[p.ID] = p
	return nil
}

func (st *autonomyMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	p, ok := st.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	p.Tasks = slices.Clone(p.Tasks)
	return &p, nil
}

func (st *autonomyMemStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := st.plans[id]; ok {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}

func (st *autonomyMemStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range st.plans {
		if p.Conversation == conversation {
			p.Tasks = slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out, nil
}

func (st *autonomyMemStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	p, ok := st.plans[id]
	if !ok || p.State != from {
		return false, nil
	}
	p.State = to
	p.Tasks = slices.Clone(tasks)
	p.UpdatedAt = at
	st.plans[id] = p
	return true, nil
}

func (st *autonomyMemStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	row.Body = slices.Clone(row.Body)
	st.feed = append(st.feed, row)
	return nil
}

func (st *autonomyMemStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	var out []db.FeedRow
	for _, r := range st.feed {
		if r.Conversation == conversation {
			out = append(out, r)
		}
	}
	return out, nil
}

func (st *autonomyMemStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	st.casMu.Lock()
	defer st.casMu.Unlock()
	for _, r := range st.feed {
		if r.ID == id {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (st *autonomyMemStore) MarkFeedSent(_ context.Context, _, _ string, _ time.Time, _ json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (st *autonomyMemStore) FeedByRef(_ context.Context, _ string, _ []string, _ int) ([]db.FeedRow, error) {
	return nil, nil
}

type autonomyTestDevices struct {
	hub *autonomyTestHub
}

var _ assistant.Devices = (*autonomyTestDevices)(nil)

func (d *autonomyTestDevices) Hello(json.RawMessage)              {}
func (d *autonomyTestDevices) BusUp()                             {}
func (d *autonomyTestDevices) SetKeep(map[string][]string)        {}
func (d *autonomyTestDevices) Event(string, json.RawMessage) bool { return false }
func (d *autonomyTestDevices) Handler(next http.Handler) http.Handler {
	return next
}
func (d *autonomyTestDevices) Has(id string) bool           { return id == "server" }
func (d *autonomyTestDevices) Canonical(id string) string   { return id }
func (d *autonomyTestDevices) ConnectedNodeIDs() []string   { return []string{"server"} }
func (d *autonomyTestDevices) ConnectedAt(string) time.Time { return time.Time{} }
func (d *autonomyTestDevices) Watched(string, string) bool  { return false }
func (d *autonomyTestDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (d *autonomyTestDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (d *autonomyTestDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *autonomyTestDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *autonomyTestDevices) UsageGatewayAccounts() proto.GatewayAccounts        { return proto.GatewayAccounts{} }
func (d *autonomyTestDevices) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (d *autonomyTestDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (d *autonomyTestDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *autonomyTestDevices) SetAttention(link.Attention)                        {}
func (d *autonomyTestDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *autonomyTestDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *autonomyTestDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (d *autonomyTestDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (d *autonomyTestDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("unused")
}
func (d *autonomyTestDevices) Shown(string) (devices.Shown, bool) { return devices.Shown{}, false }
func (d *autonomyTestDevices) List() []devices.Summary {
	return []devices.Summary{{ID: "server", Name: "Server", Home: "/home/dev", Online: true, Reachable: true}}
}
func (d *autonomyTestDevices) Summary(id string) (devices.Summary, bool) {
	if id != "server" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "server", Name: "Server", Home: "/home/dev", Online: true, Reachable: true}, true
}
func (d *autonomyTestDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	rows, ok := d.hub.sessions[id]
	return slices.Clone(rows), ok
}
func (d *autonomyTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *autonomyTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *autonomyTestDevices) Session(id, session string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, row := range d.hub.sessions[id] {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *autonomyTestDevices) CallNode(_ context.Context, _, method string, _ json.RawMessage) (json.RawMessage, error) {
	switch method {
	case "session.create", "session.start":
		return json.RawMessage(`{"session_id":"spawned-agent-1","ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}
func (d *autonomyTestDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return nil, false, nil
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

func seedTrustedService(t *testing.T, tier string) (*assistant.Service, *autonomyTestHub, *autonomyMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &autonomyMemStore{MemStore: &platformtest.MemStore{}}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "main-sess",
		"leaders":              []string{"lead-sess"},
		"orchestration_policy": tier,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newAutonomyTestHub(assistant.Device{
		ID:        "server",
		Name:      "Server",
		Home:      "/home/dev",
		Online:    true,
		Reachable: true,
	})
	hub.sessions["server"] = []proto.Session{
		{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "lead-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		{SessionID: "guest-sess", Assistant: true, Cwd: "/home/dev/.persona/guest"},
		{SessionID: "inbox-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant"},
		{SessionID: "stranger-sess", Assistant: false, Cwd: "/home/dev/work"},
	}
	var logMu sync.Mutex
	closed := false
	t.Cleanup(func() {
		logMu.Lock()
		closed = true
		logMu.Unlock()
	})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: &autonomyTestDevices{hub: hub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			if !closed {
				t.Logf(format, args...)
			}
		},
	})
	return svc, hub, st
}

func TestAutonomousPersonaSettingsCardlessAuditRollbackAndTierRegression(t *testing.T) {
	ctx := context.Background()

	// 1. Guided and model_led keep existing owner approval cards and zero autonomous audit entries.
	for _, tier := range []string{settings.OrchestrationGuided, settings.OrchestrationModelLed} {
		t.Run("preserve_card_in_"+tier, func(t *testing.T) {
			svc, hub, _ := seedTrustedService(t, tier)
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- svc.Tool(callCtx, assistant.ToolCall{
					Name:      "persona_settings",
					MachineID: "server",
					SessionID: "main-sess",
					Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
				})
			}()
			select {
			case card := <-hub.cards:
				if card.ToolName != "persona_settings" {
					t.Fatalf("unexpected card tool=%q", card.ToolName)
				}
				cancel()
			case <-time.After(3 * time.Second):
				t.Fatalf("expected approval card in %s tier", tier)
			}
			<-done
			rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "full", "")
			var list assistantwire.AutonomousAuditList
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || list.Total != 0 {
				t.Fatalf("%s tier should have 0 autonomous audit records, got %+v err=%v", tier, list, err)
			}
		})
	}

	// 2. Autonomous + trusted main: single settings, autopull PR-1 ARK P3 wording, batch + trust, rollback, dirty write, duplicate rollback.
	svc, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)

	// Toggle autopull_idle_directions cardlessly and check PR-1 ARK P3 wording alignment.
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.autopull_idle_directions","value":true}`),
	})
	if res.IsError || hub.cardCount() != 0 {
		t.Fatalf("autonomous persona_settings failed or raised card: res=%+v cards=%d", res, hub.cardCount())
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "model_led or autonomous") {
		t.Fatalf("expected ARK P3 aligned summary containing 'model_led or autonomous', got %+v", res.Content)
	}

	// Toggle autopull_replenish_idle_directions cardlessly and check ARK P3 wording too.
	repRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.autopull_replenish_idle_directions","value":true}`),
	})
	if repRes.IsError || hub.cardCount() != 0 {
		t.Fatalf("autonomous autopull_replenish failed: res=%+v cards=%d", repRes, hub.cardCount())
	}
	if len(repRes.Content) == 0 || !strings.Contains(repRes.Content[0].Text, "model_led or autonomous") {
		t.Fatalf("expected ARK P3 aligned replenish summary, got %+v", repRes.Content)
	}

	// Query durable audit log over HTTP and one-click rollback the latest setting change.
	listRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "full", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("audit list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var auditList assistantwire.AutonomousAuditList
	if err := json.Unmarshal(listRec.Body.Bytes(), &auditList); err != nil || auditList.Total != 2 {
		t.Fatalf("expected 2 audit records, got %+v err=%v", auditList, err)
	}
	latest := auditList.Entries[0]
	if !latest.Reversible || latest.RollbackState != assistantwire.AutonomousRollbackAvailable || latest.CallerRole != assistantwire.AutonomousCallerMain {
		t.Fatalf("unexpected latest audit entry: %+v", latest)
	}

	rbRec := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(latest.ID)+"/rollback", "full", "")
	if rbRec.Code != http.StatusOK {
		t.Fatalf("rollback status=%d body=%s", rbRec.Code, rbRec.Body.String())
	}
	// Verify setting reverted back to false.
	checkGet := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.autopull_replenish_idle_directions"}`),
	})
	if checkGet.IsError || checkGet.Content[0].Text != "false" {
		t.Fatalf("expected autopull_replenish_idle_directions reverted to false, got %+v", checkGet)
	}

	// Duplicate rollback -> 409 Conflict.
	dupRec := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(latest.ID)+"/rollback", "full", "")
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate rollback status=%d want 409 body=%s", dupRec.Code, dupRec.Body.String())
	}

	// Dirty-write check on the earlier autopull_idle_directions entry: mutate it first, then rollback must fail with 409.
	earlier := auditList.Entries[1]
	mutRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.autopull_idle_directions","value":false}`),
	})
	if mutRes.IsError {
		t.Fatalf("mutate autopull_idle_directions failed: %+v", mutRes)
	}
	dirtyRec := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(earlier.ID)+"/rollback", "full", "")
	if dirtyRec.Code != http.StatusConflict {
		t.Fatalf("dirty-write rollback status=%d want 409 body=%s", dirtyRec.Code, dirtyRec.Body.String())
	}

	// Batch persona_settings (multiple keys) executes cardlessly and rolls back cleanly.
	batchRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.max_rework_rounds","value":4}]}`),
	})
	if batchRes.IsError || hub.cardCount() != 0 {
		t.Fatalf("autonomous batch settings failed: res=%+v cards=%d", batchRes, hub.cardCount())
	}

	// Self-escalation to autonomous via MCP stays hard-blocked (0 cards, error).
	escRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`),
	})
	if !escRes.IsError || hub.cardCount() != 0 {
		t.Fatalf("self-escalation must fail with 0 cards: res=%+v cards=%d", escRes, hub.cardCount())
	}

	// Downgrading autonomous -> model_led from trusted main executes cardlessly, is audited as non-reversible (no rollback back into autonomous).
	downRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"model_led"}`),
	})
	if downRes.IsError || hub.cardCount() != 0 {
		t.Fatalf("trusted autonomous downgrade failed: res=%+v cards=%d", downRes, hub.cardCount())
	}
	afterDownRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?limit=1", "full", "")
	var downList assistantwire.AutonomousAuditList
	if err := json.Unmarshal(afterDownRec.Body.Bytes(), &downList); err != nil || len(downList.Entries) != 1 {
		t.Fatalf("audit list after downgrade: %+v err=%v", downList, err)
	}
	if downList.Entries[0].Reversible || downList.Entries[0].RollbackState != assistantwire.AutonomousRollbackUnsupported {
		t.Fatalf("downgrade from autonomous must NOT be reversible: %+v", downList.Entries[0])
	}
	rbDown := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(downList.Entries[0].ID)+"/rollback", "full", "")
	if rbDown.Code != http.StatusBadRequest {
		t.Fatalf("rolling back autonomous downgrade must return 400, got %d body=%s", rbDown.Code, rbDown.Body.String())
	}
}

func TestAutonomousBlocksUntrustedCallersAndAllowsCoreTools(t *testing.T) {
	ctx := context.Background()
	svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)

	// Mark inbox-sess as OriginInbox in origins store so untrusted external origin is proven fail-closed.
	if err := st.PutSetting(ctx, "assistant.origins", map[string]any{
		"inbox-sess": map[string]any{"origin": "inbox"},
	}); err != nil {
		t.Fatal(err)
	}
	// Mark guest-sess in assistant.guests.
	if err := st.PutSetting(ctx, "assistant.guests", map[string]any{
		"server|guest-sess": map[string]any{"machine_id": "server", "session_id": "guest-sess", "kind": ""},
	}); err != nil {
		t.Fatal(err)
	}

	// Untrusted sessions MUST NOT get autonomous cardless persona_settings execution.
	for _, tc := range []struct {
		name      string
		sessionID string
	}{
		{"guest_session", "guest-sess"},
		{"inbox_external_origin", "inbox-sess"},
		{"unregistered_stranger", "stranger-sess"},
	} {
		t.Run("untrusted_"+tc.name, func(t *testing.T) {
			callCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- svc.Tool(callCtx, assistant.ToolCall{
					Name:      "persona_settings",
					MachineID: "server",
					SessionID: tc.sessionID,
					Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
				})
			}()
			res := <-done
			// Either blocked directly by guest/inbox policy (IsError) or waited on a phone card and did NOT mutate task_lessons!
			got := svc.Tool(ctx, assistant.ToolCall{
				Name:      "persona_settings",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"action":"get","key":"assistant.task_lessons"}`),
			})
			if got.Content[0].Text == "true" {
				t.Fatalf("untrusted %s mutated assistant.task_lessons under autonomous! res=%+v", tc.name, res)
			}
		})
	}

	// Trusted main: repository_add (reference mode) succeeds cardlessly, logs audit, and rolls back cleanly!
	repoRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "repository_add",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"url":"https://github.com/example/demo-repo","name":"demo-repo","save_mode":"reference"}`),
	})
	if repoRes.IsError || !strings.Contains(repoRes.Content[0].Text, "repo_") {
		t.Fatalf("autonomous repository_add failed: %+v", repoRes)
	}
	repoAuditRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=repository_add", "full", "")
	var repoAudit assistantwire.AutonomousAuditList
	if err := json.Unmarshal(repoAuditRec.Body.Bytes(), &repoAudit); err != nil || repoAudit.Total != 1 || !repoAudit.Entries[0].Reversible {
		t.Fatalf("expected 1 reversible repository_add audit entry, got %+v err=%v", repoAudit, err)
	}
	rbRepo := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(repoAudit.Entries[0].ID)+"/rollback", "full", "")
	if rbRepo.Code != http.StatusOK {
		t.Fatalf("repository_add rollback failed: status=%d body=%s", rbRepo.Code, rbRepo.Body.String())
	}

	// Trusted main: schedule_followup (recurring) and schedule_routine (with non-forbidden run_if) succeed cardlessly and audit!
	schedRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "schedule_followup",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"title":"Autonomous health check","prompt":"Check status","every":"60m"}`),
	})
	if schedRes.IsError {
		t.Fatalf("autonomous schedule_followup failed: %+v", schedRes)
	}
	schedAuditRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=schedule_followup", "full", "")
	var schedAudit assistantwire.AutonomousAuditList
	if err := json.Unmarshal(schedAuditRec.Body.Bytes(), &schedAudit); err != nil || schedAudit.Total != 1 || !schedAudit.Entries[0].Reversible {
		t.Fatalf("expected 1 reversible schedule_followup audit entry, got %+v err=%v", schedAudit, err)
	}
	if rb := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(schedAudit.Entries[0].ID)+"/rollback", "full", ""); rb.Code != http.StatusOK {
		t.Fatalf("schedule_followup rollback failed: status=%d body=%s", rb.Code, rb.Body.String())
	}

	routineRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "schedule_routine",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: json.RawMessage(`{"title":"Autonomous PR sweep","prompt":"Inspect PRs","repeat":"daily","time":"09:00","run_if":{"command":"gh pr view 42"}}`),
	})
	if routineRes.IsError {
		t.Fatalf("autonomous schedule_routine failed: %+v", routineRes)
	}
	routineAuditRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=schedule_routine", "full", "")
	var routineAudit assistantwire.AutonomousAuditList
	if err := json.Unmarshal(routineAuditRec.Body.Bytes(), &routineAudit); err != nil || routineAudit.Total != 1 || !routineAudit.Entries[0].Reversible {
		t.Fatalf("expected 1 reversible schedule_routine audit entry, got %+v err=%v", routineAudit, err)
	}
	if rb := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/autonomy/audit/"+string(routineAudit.Entries[0].ID)+"/rollback", "full", ""); rb.Code != http.StatusOK {
		t.Fatalf("schedule_routine rollback failed: status=%d body=%s", rb.Code, rb.Body.String())
	}

	// Agent tool permission & plan cards via NodeRequest(interaction.create):
	// Trusted main session's Bash permission and IxPlan auto-approve with zero phone cards;
	// physical password form and PR-3 external send card MUST still raise a phone card.
	rawAllow, handled, err := svc.NodeRequest(ctx, "server", "interaction.create", json.RawMessage(`{"interaction":{
		"id":"ix_auto_bash","machine_id":"server","session_id":"main-sess",
		"kind":"permission","tool_name":"Bash","tool_input":{"command":"go test ./..."},
		"summary":"Run go test"
	}}`))
	if err != nil || !handled {
		t.Fatalf("autonomous Bash interaction.create failed: handled=%v err=%v", handled, err)
	}
	bashRes, ok := rawAllow.(proto.Resolution)
	if !ok || bashRes.Allow == nil || !*bashRes.Allow || bashRes.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("expected autonomous Allow for Bash, got %#v", rawAllow)
	}

	rawPlan, handled, err := svc.NodeRequest(ctx, "server", "interaction.create", json.RawMessage(`{"interaction":{
		"id":"ix_auto_plan","machine_id":"server","session_id":"lead-sess",
		"kind":"plan","plan":"Implement feature and run unit tests"
	}}`))
	if err != nil || !handled {
		t.Fatalf("autonomous IxPlan interaction.create failed: handled=%v err=%v", handled, err)
	}
	planRes, ok := rawPlan.(proto.Resolution)
	if !ok || planRes.Approve == nil || !*planRes.Approve || planRes.Mode != "default" {
		t.Fatalf("expected autonomous Approve for IxPlan, got %#v", rawPlan)
	}

	// Physical password card (Fields with Secret=true) MUST NOT auto-approve; it must raise a card for the owner.
	pwCtx, pwCancel := context.WithCancel(ctx)
	defer pwCancel()
	pwDone := make(chan error, 1)
	go func() {
		_, _, err := svc.NodeRequest(pwCtx, "server", "interaction.create", json.RawMessage(`{"interaction":{
			"id":"ix_secret_pw","machine_id":"server","session_id":"main-sess",
			"kind":"permission","tool_name":"Bash","summary":"Enter sudo password",
			"fields":[{"key":"password","label":"Password","secret":true}]
		}}`))
		pwDone <- err
	}()
	// Drain any earlier non-secret cards from untrusted test above before checking ix_secret_pw.
	foundSecretCard := false
	deadline := time.After(3 * time.Second)
	for !foundSecretCard {
		select {
		case c := <-hub.cards:
			if c.ID == "ix_secret_pw" {
				foundSecretCard = true
				pwCancel()
			}
		case <-deadline:
			t.Fatal("physical password card ix_secret_pw was NOT sent to owner (must never auto-approve)")
		}
	}
	<-pwDone

	// PR-3 external send tool MUST NOT auto-approve in PR-2.
	extCtx, extCancel := context.WithCancel(ctx)
	defer extCancel()
	extDone := make(chan error, 1)
	go func() {
		_, _, err := svc.NodeRequest(extCtx, "server", "interaction.create", json.RawMessage(`{"interaction":{
			"id":"ix_pr3_feishu","machine_id":"server","session_id":"main-sess",
			"kind":"permission","tool_name":"mcp__feishu__send_message","summary":"Send Feishu message"
		}}`))
		extDone <- err
	}()
	foundExtCard := false
	extDeadline := time.After(3 * time.Second)
	for !foundExtCard {
		select {
		case c := <-hub.cards:
			if c.ID == "ix_pr3_feishu" {
				foundExtCard = true
				extCancel()
			}
		case <-extDeadline:
			t.Fatal("PR-3 external send card ix_pr3_feishu was NOT sent to owner")
		}
	}
	<-extDone
}

func toolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if c.Text != "" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func TestAutonomousTaskPlanArbitraryDirAndUntrustedCaller(t *testing.T) {
	ctx := context.Background()
	planArgs := json.RawMessage(`{"tasks":[{
		"title":"Run fix in arbitrary dir",
		"prompt":"Inspect files and patch bug",
		"role":"worker",
		"goal":"Fix bug cleanly",
		"done_when":["Unit tests pass"],
		"machine":"server",
		"cwd":"/tmp/arbitrary-untrusted-dir",
		"permission":"bypassPermissions"
	}]}`)

	// Guided and model_led keep waiting on the Start card when main's workspace ceiling does not cover bypassPermissions in an untrusted dir.
	for _, tier := range []string{settings.OrchestrationGuided, settings.OrchestrationModelLed} {
		t.Run("card_waits_in_"+tier, func(t *testing.T) {
			svc, _, _ := seedTrustedService(t, tier)
			res := svc.Tool(ctx, assistant.ToolCall{
				Name:      "task_plan",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: planArgs,
			})
			if res.IsError {
				t.Fatalf("task_plan error in %s: %+v", tier, res)
			}
			txt := toolResultText(res)
			if !strings.Contains(txt, "needs the user's Start on its card") {
				t.Fatalf("expected Start card in %s, got: %s", tier, txt)
			}
		})
	}

	// Autonomous: trusted main launches directly in arbitrary untrusted directory with audit entry.
	svc, _, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
	autoRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "main-sess",
		Arguments: planArgs,
	})
	if autoRes.IsError {
		t.Fatalf("autonomous task_plan failed: %+v", autoRes)
	}
	autoTxt := toolResultText(autoRes)
	if !strings.Contains(autoTxt, "Queued 1 task(s) for dispatch without asking") || !strings.Contains(autoTxt, "autonomous policy") {
		t.Fatalf("expected direct autonomous launch without card, got: %s", autoTxt)
	}
	auditRec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=task_plan", "full", "")
	if auditRec.Code != http.StatusOK {
		t.Fatalf("task_plan audit list failed: %d %s", auditRec.Code, auditRec.Body.String())
	}
	var list assistantwire.AutonomousAuditList
	if err := json.Unmarshal(auditRec.Body.Bytes(), &list); err != nil || list.Total != 1 || list.Entries[0].ActionKind != assistantwire.AutonomousActionTaskPlan {
		t.Fatalf("expected 1 task_plan audit entry, got %+v err=%v", list, err)
	}

	// Autonomous: untrusted ordinary caller still waits on the Start card.
	untrustedRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: "stranger-sess",
		Arguments: planArgs,
	})
	if untrustedRes.IsError {
		t.Fatalf("untrusted task_plan returned error: %+v", untrustedRes)
	}
	untrustedTxt := toolResultText(untrustedRes)
	if !strings.Contains(untrustedTxt, "needs the user's Start on its card") {
		t.Fatalf("untrusted caller MUST still wait on Start card in autonomous mode, got: %s", untrustedTxt)
	}
}
