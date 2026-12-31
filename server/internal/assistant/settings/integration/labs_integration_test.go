package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingscatalog"
)

func TestLabsSharedChoices(t *testing.T) {
	for _, id := range settings.UILabIDs() {
		t.Run(id, func(t *testing.T) { testSharedUILab(t, id) })
	}
}

func TestExtensionConversationResetFollowsChannel(t *testing.T) {
	s, _, _ := newLabsService(t, false)
	for _, step := range []struct {
		body, raw string
		on        bool
	}{
		{"", "null", false},
		{`{"feature_channel":"beta"}`, "null", true},
		{`{"extension_conversation":false,"expected_ui_labs":{"extension_conversation":null}}`, "false", false},
		{`{"feature_channel":"dev"}`, "false", false},
		{`{"extension_conversation":null,"expected_ui_labs":{"extension_conversation":false}}`, "null", true},
		{`{"feature_channel":"stable"}`, "null", false},
	} {
		if step.body != "" {
			w := labsProfileRequest(t, s, http.MethodPut, assistantwire.AssistantID, "full", step.body)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", step.body, w.Code, w.Body)
			}
		}
		w := labsProfileRequest(t, s, http.MethodGet, assistantwire.AssistantID, "full", "")
		var view struct {
			assistantwire.FeatureChannels
			Raw json.RawMessage `json:"extension_conversation"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		idx := slices.IndexFunc(view.Features, func(d assistantwire.FeatureDecision) bool { return d.Feature == "extension_conversation" })
		if string(view.Raw) != step.raw || idx < 0 || view.Features[idx].Effective != step.on {
			t.Fatalf("after %q: want stored %s, effective %t, got %s", step.body, step.raw, step.on, w.Body)
		}
	}
}

func TestLegacyHealthMainChatProfile(t *testing.T) {
	testSharedUILab(t, "health_main_chat")
}

func TestLabsProfileOptionalValuesAndConflict(t *testing.T) {
	s, hub, _ := newLabsService(t, false)
	request := func(method, role, manager, body string, status int) map[string]json.RawMessage {
		t.Helper()
		w := labsProfileRequest(t, s, method, manager, role, body)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, body, w.Code, status, w.Body)
		}
		var view map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	manager := assistantwire.AssistantID
	view := request(http.MethodGet, "full", manager, "", http.StatusOK)
	for _, id := range settings.UILabIDs() {
		if string(view[id]) != "null" {
			t.Fatalf("fresh %s must advertise support without a saved choice, got %s", id, view[id])
		}
		on := fmt.Sprintf(`{%q:true,"expected_ui_labs":{%q:null}}`, id, id)
		off := fmt.Sprintf(`{%q:false,"expected_ui_labs":{%q:true}}`, id, id)
		if got := request(http.MethodPut, "full", manager, on, http.StatusOK)[id]; string(got) != "true" {
			t.Fatalf("%s was not saved: %s", id, got)
		}
		request(http.MethodPut, "full", manager, on, http.StatusConflict)
		if got := request(http.MethodPut, "full", manager, off, http.StatusOK)[id]; string(got) != "false" {
			t.Fatalf("%s must retain explicit false: %s", id, got)
		}
		reset := fmt.Sprintf(`{%q:null,"expected_ui_labs":{%q:false}}`, id, id)
		if got := request(http.MethodPut, "full", manager, reset, http.StatusOK)[id]; string(got) != "null" {
			t.Fatalf("%s must reset to unset: %s", id, got)
		}
	}
	if string(view["auto_approve_reversible_settings"]) != "false" || view["terminal_renderer"] != nil {
		t.Fatalf("unexpected default autonomy or terminal renderer on hub")
	}
	request(http.MethodPut, "read", manager, `{"auto_approve_reversible_settings":true}`, http.StatusForbidden)
	request(http.MethodPut, "full", "", `{"auto_approve_reversible_settings":true}`, http.StatusBadRequest)
	view = request(http.MethodPut, "full", manager, `{"auto_approve_reversible_settings":true,"conversation_topics_context":true}`, http.StatusOK)
	for _, key := range []string{"auto_approve_reversible_settings", "conversation_topics_context"} {
		if got := view[key]; string(got) != "true" {
			t.Fatalf("%s was not saved: %s", key, got)
		}
	}
	if !slices.Contains(hub.settingsEvents(), string(assistantwire.SettingsChangedEventType)) {
		t.Fatal("settings changes were not broadcast")
	}
}

func TestSwitchReferenceHandoffSettings(t *testing.T) {
	s, hub, _ := newLabsService(t, false)
	const field = "switch_reference_handoff"
	const key = "assistant." + field
	check := func(method, body, want string) {
		t.Helper()
		w := labsProfileRequest(t, s, method, assistantwire.AssistantID, "full", body)
		var view map[string]json.RawMessage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || string(view[field]) != want {
			t.Fatalf("%s %s: expected %s, got %d %s", method, body, want, w.Code, w.Body)
		}
	}
	check(http.MethodGet, "", "false")
	const on = `{"switch_reference_handoff":true,"expected_switch_reference_handoff":false}`
	if w := labsProfileRequest(t, s, http.MethodPut, "", "full", on); w.Code != http.StatusBadRequest {
		t.Fatalf("missing manager: %d", w.Code)
	}
	if w := labsProfileRequest(t, s, http.MethodPut, assistantwire.AssistantID, "full", `{"switch_reference_handoff":null}`); w.Code != http.StatusBadRequest {
		t.Fatalf("null setting: %d", w.Code)
	}
	check(http.MethodPut, on, "true")
	if !slices.Contains(hub.settingsEvents(), string(assistantwire.SettingsChangedEventType)) {
		t.Fatal("missing settings notification")
	}
	w := labsProfileRequest(t, s, http.MethodPut, assistantwire.AssistantID, "full", `{"switch_reference_handoff":false,"expected_switch_reference_handoff":false}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "configuration_conflict") {
		t.Fatalf("stale write: %d %s", w.Code, w.Body)
	}
	check(http.MethodGet, "", "true")
	if got := callLabSetting(t.Context(), s, "get", key, "null"); got.IsError || labResultText(got) != "true" {
		t.Fatalf("persona_settings get: %s", labResultText(got))
	}
	check(http.MethodPut, `{"switch_reference_handoff":false,"expected_switch_reference_handoff":true}`, "false")
	check(http.MethodGet, "", "false")
	requireLabApproval(t, s, hub, key, "true", true)
	check(http.MethodGet, "", "true")
}

func TestLabsToolCatalogAndReversibleRestore(t *testing.T) {
	s, hub, st := newLabsService(t, false)
	seedGuidedOwner(t, st, "conv1")
	ctx := t.Context()
	if w := labsProfileRequest(t, s, http.MethodPut, assistantwire.AssistantID, "full", `{"auto_approve_reversible_settings":true}`); w.Code != http.StatusOK {
		t.Fatalf("enable reversible settings: %s", w.Body)
	}
	list := callSettingsTool(ctx, s, "conv1", map[string]string{"action": "list", "category": "labs"})
	catalog := labResultText(list)
	all := append(settings.UILabIDs(), "timeline_highlights", "agents_highlights", "visual_answers_density",
		"intelligent_ui_v1", "visual_answers_lane2b", "workspace_checkpoint_rewind",
		"collaboration_roles", "worktree_build_cache", "readable_work_rows", "covered_by_task", "health_strength_atlas")
	if list.IsError || strings.Count(catalog, "- labs.") != min(len(all), settingscatalog.MaxEntries) ||
		strings.Contains(catalog, "terminal_renderer") || strings.Contains(catalog, settings.AutoApproveReversibleSettingsKey) {
		t.Fatalf("Labs catalog: %s", catalog)
	}
	const retired = "labs.health_main_chat"
	match := callSettingsTool(ctx, s, "conv1", map[string]string{"action": "list", "category": "labs", "query": retired})
	if match.IsError || strings.Contains(catalog, "- "+retired+" ") || strings.Contains(labResultText(match), "- "+retired+" ") {
		t.Fatalf("retired Health preference in Labs catalog: %s", labResultText(match))
	}
	for _, action := range []string{"get", "set"} {
		// The fake hub returns an empty result for a key forwarded by the manager.
		if got := callLabSetting(ctx, s, action, retired, "true"); got.IsError || len(got.Content) != 0 {
			t.Fatalf("manager handled the retired Health preference %s: %s", action, labResultText(got))
		}
	}
	for _, id := range all {
		key := "labs." + id
		// The category now exceeds one bounded list. Look up any remaining entries by key.
		if !strings.Contains(catalog, "- "+key+" ") {
			match := callSettingsTool(ctx, s, "conv1", map[string]string{"action": "list", "category": "labs", "query": key})
			if match.IsError || strings.Count(labResultText(match), "- labs.") != 1 {
				t.Fatalf("Labs search for %s: %s", key, labResultText(match))
			}
			catalog += "\n" + labResultText(match)
		}
		if settings.InternalFleetAutoApproved(key) {
			t.Fatalf("%s must not inherit approval from the fleet switch", key)
		}
		value, before, effective, tier, reversible := "true", "null", "false", 1, true
		switch id {
		case "visual_answers_density":
			value, before, effective = `"compact"`, `""`, `"auto"`
		case "visual_answers_lane2b", "workspace_checkpoint_rewind", "collaboration_roles", "worktree_build_cache":
			tier, reversible = 2, false
		case "sidebar_derived_click_popover":
			// Unset keeps the historical click-to-popover behavior, so the effective default is on.
			effective = "true"
		}
		want := fmt.Sprintf("Current: %s. Default: %s. Tier: %d. Reversible: %t.", effective, effective, tier, reversible)
		line := slices.IndexFunc(strings.Split(catalog, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "- "+key+" ")
		})
		if line < 0 || !strings.Contains(strings.Split(catalog, "\n")[line], want) {
			t.Fatalf("%s: missing %s in %s", key, want, catalog)
		}
		get := callLabSetting(ctx, s, "get", key, "null")
		if get.IsError || labResultText(get) != want {
			t.Fatalf("%s get: %s", key, labResultText(get))
		}
		if !reversible {
			continue
		}
		priorEvents := len(hub.settingsEvents())
		priorRecords := len(st.auditRecords())
		requireAutomaticLabSet(t, s, hub, key, value)
		records := st.auditRecords()
		if len(records) != priorRecords+1 || !slices.Contains(hub.settingsEvents()[priorEvents:], string(assistantwire.SettingsChangedEventType)) {
			t.Fatalf("%s did not publish after its audited save", key)
		}
		record := records[len(records)-1]
		restore := requireReversibleRestore(t, record)
		requireReversibleOutcome(t, record, "saved")
		if restore.Arguments.Key != key || string(restore.Arguments.Value) != before ||
			!strings.Contains(string(record.Interaction.ToolInput), `"card_skipped":true`) ||
			record.Resolution.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("%s: wrong audit or restore value: %s", key, record.Interaction.ToolInput)
		}
		requireAutomaticLabSet(t, s, hub, key, string(restore.Arguments.Value))
		get = callLabSetting(ctx, s, "get", key, "null")
		if get.IsError || labResultText(get) != want {
			t.Fatalf("%s after restore: %s", key, labResultText(get))
		}
	}
}

func TestLabsToolConfirmationBoundaries(t *testing.T) {
	s, hub, st := newLabsService(t, false)
	requireLabApproval(t, s, hub, "labs.verify_drawer", "true", false)
	requireLabApproval(t, s, hub, settings.AutoApproveReversibleSettingsKey, "true", false)
	if got := callLabSetting(t.Context(), s, "get", settings.AutoApproveReversibleSettingsKey, "null"); got.IsError || labResultText(got) != "false" {
		t.Fatal("denied card enabled automatic settings changes")
	}
	for _, key := range []string{settings.AutoApproveReversibleSettingsKey, "labs.visual_answers_lane2b", "labs.workspace_checkpoint_rewind"} {
		card := requireLabApproval(t, s, hub, key, "true", true)
		if card.DecisionClass != proto.DecisionInPerson {
			t.Fatalf("%s confirmation class = %s", key, card.DecisionClass)
		}
	}
	requireLabApproval(t, s, hub, settings.AutoApproveReversibleSettingsKey, "false", true)
	requireLabApproval(t, s, hub, "labs.verify_drawer", "true", true)
	if len(st.auditRecords()) != 0 {
		t.Fatal("a user-confirmed settings change was recorded as automatic")
	}
}

func TestLabsAutomaticSaveRejectsConcurrentChanges(t *testing.T) {
	for _, patch := range []string{`{"verify_drawer":false}`, `{"auto_approve_reversible_settings":false}`} {
		t.Run(patch, func(t *testing.T) {
			s, _, st := newLabsService(t, true)
			seedGuidedOwner(t, st, "conv1")
			st.resolvedInsertGate = make(chan struct{})
			st.resolvedInsertStarted = make(chan struct{})
			result := make(chan proto.ToolResult, 1)
			go func() { result <- callLabSetting(t.Context(), s, "set", "labs.verify_drawer", "true") }()
			select {
			case <-st.resolvedInsertStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("automatic history write did not start")
			}
			response := labsProfileRequest(t, s, http.MethodPut, assistantwire.AssistantID, "full", patch)
			close(st.resolvedInsertGate)
			if response.Code != http.StatusOK {
				t.Fatalf("concurrent profile write: %s", response.Body)
			}
			select {
			case r := <-result:
				if !r.IsError || !strings.Contains(labResultText(r), "stale") {
					t.Fatalf("expected stale save: %s", labResultText(r))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("automatic settings write did not finish")
			}
			var profile assistantwire.UILabs
			view := labsProfileRequest(t, s, http.MethodGet, assistantwire.AssistantID, "full", "")
			if err := json.Unmarshal(view.Body.Bytes(), &profile); view.Code != http.StatusOK || err != nil {
				t.Fatalf("read profile: %s (%v)", view.Body, err)
			}
			if profile.VerifyDrawer == assistantwire.LabOn {
				t.Fatal("stale write enabled the lab")
			}
			records := st.auditRecords()
			if len(records) != 1 {
				t.Fatalf("history records = %d, want one", len(records))
			}
			requireReversibleOutcome(t, records[0], "not_saved")
		})
	}
}

type reversibleRestoreCall struct {
	Tool        string `json:"tool"`
	WhileSwitch string `json:"while_switch_enabled"`
	Arguments   struct {
		Action string          `json:"action"`
		Key    string          `json:"key"`
		Value  json.RawMessage `json:"value"`
	} `json:"arguments"`
}

func requireReversibleRestore(t *testing.T, rec db.InteractionRecord) reversibleRestoreCall {
	t.Helper()
	var audit struct {
		Restore json.RawMessage `json:"restore"`
	}
	if err := json.Unmarshal(rec.Interaction.ToolInput, &audit); err != nil {
		t.Fatal(err)
	}
	var restore reversibleRestoreCall
	if err := json.Unmarshal(audit.Restore, &restore); err != nil {
		t.Fatal(err)
	}
	if restore.Tool != "persona_settings" || restore.WhileSwitch != settings.AutoApproveReversibleSettingsKey || restore.Arguments.Action != "set" {
		t.Fatalf("restore call = %+v", restore)
	}
	return restore
}

func requireReversibleOutcome(t *testing.T, rec db.InteractionRecord, want string) {
	t.Helper()
	var audit struct {
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(rec.Interaction.ToolInput, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Outcome != want {
		t.Fatalf("history outcome = %q, want %q; record = %+v", audit.Outcome, want, rec)
	}
}

func labResultText(r proto.ToolResult) string {
	var out []string
	for _, part := range r.Content {
		out = append(out, part.Text)
	}
	return strings.Join(out, "\n")
}

type labsTestHub struct {
	*batchTestHub
	events []string
}

func (h *labsTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == "session.items" {
		var p struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(call.Params, &p) == nil && p.SessionID == "conv1" {
			return json.RawMessage(`{"items":[{"role":"user","kind":"text","text":"Toggle this lab setting"}]}`), nil
		}
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func (h *labsTestHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var event struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b.Message, &event) == nil {
		h.mu.Lock()
		h.events = append(h.events, event.Type)
		h.mu.Unlock()
	}
}

func (h *labsTestHub) settingsEvents() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

type labsTestStore struct {
	*durableBatchMemStore
	auditMu                                   sync.Mutex
	records                                   []db.InteractionRecord
	resolvedInsertStarted, resolvedInsertGate chan struct{}
}

func (*labsTestStore) AlwaysAllowed(context.Context, string, []string) (bool, error) {
	return false, nil
}

func (st *labsTestStore) InsertResolvedInteraction(ctx context.Context, ix proto.Interaction, resolution *proto.Resolution) error {
	if st.resolvedInsertGate != nil {
		close(st.resolvedInsertStarted)
		select {
		case <-st.resolvedInsertGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	st.records = append(st.records, db.InteractionRecord{Interaction: ix, Resolution: resolution})
	return nil
}

func (st *labsTestStore) MarkResolvedInteractionOutcome(_ context.Context, id string, _ time.Time, outcome string, _ time.Time) error {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	for i := range st.records {
		record := &st.records[i]
		if record.Interaction.ID != id {
			continue
		}
		var input map[string]json.RawMessage
		if err := json.Unmarshal(record.Interaction.ToolInput, &input); err != nil {
			return err
		}
		input["outcome"], _ = json.Marshal(outcome)
		record.Interaction.ToolInput, _ = json.Marshal(input)
		return nil
	}
	return fmt.Errorf("interaction %s missing from history", id)
}

func (st *labsTestStore) auditRecords() []db.InteractionRecord {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	return slices.Clone(st.records)
}

func newLabsService(t *testing.T, autoApprove bool) (*assistant.Service, *labsTestHub, *labsTestStore) {
	t.Helper()
	hub := &labsTestHub{batchTestHub: newBatchTestHub("en", autoApprove,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true})}
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
	store := &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)})
	return s, hub, store
}

func labsProfileRequest(t *testing.T, s *assistant.Service, method, manager, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(body))
	if manager != "" {
		r.Header.Set(assistantwire.ManagerHeader, manager)
	}
	r.Header.Set(assistant.RoleHeader, role)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func callLabSetting(ctx context.Context, s *assistant.Service, action, key, value string) proto.ToolResult {
	return callSettingsTool(ctx, s, "conv1", map[string]any{"action": action, "key": key, "value": json.RawMessage(value)})
}

func requireAutomaticLabSet(t *testing.T, s *assistant.Service, hub *labsTestHub, key, value string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if got := callLabSetting(ctx, s, "set", key, value); got.IsError || hub.pendingCardCount() != 0 {
		t.Fatalf("automatic set %s: %s, %d cards", key, labResultText(got), hub.pendingCardCount())
	}
}

func requireLabApproval(t *testing.T, s *assistant.Service, hub *labsTestHub, key, value string, allow bool) proto.Interaction {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callLabSetting(ctx, s, "set", key, value) }()
	card := awaitBatchCard(t, hub.batchTestHub)
	answerCard(t, ctx, s, card.ID, allow)
	select {
	case got := <-done:
		if got.IsError {
			t.Fatalf("set %s after owner response: %s", key, labResultText(got))
		}
	case <-ctx.Done():
		t.Fatalf("set %s did not finish: %v", key, ctx.Err())
	}
	if card.Kind != proto.IxPermission || card.ToolName != "persona_settings" || card.SessionID != "conv1" {
		t.Fatalf("approval card: %+v", card)
	}
	return card
}
