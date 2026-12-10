package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

type bundleIntegrationStore struct {
	*durableBatchMemStore
	board workspaceboard.State
}

func newBundleIntegrationStore(cards ...workspaceboard.Card) *bundleIntegrationStore {
	return &bundleIntegrationStore{
		durableBatchMemStore: newDurableBatchMemStore(),
		board:                workspaceboard.State{Cards: cards},
	}
}

func (st *bundleIntegrationStore) WorkspaceBoard(context.Context) (workspaceboard.State, error) {
	return st.board, nil
}
func (st *bundleIntegrationStore) SaveWorkspaceBoard(_ context.Context, _ int64, state workspaceboard.State) (workspaceboard.State, error) {
	st.board = state
	return state, nil
}
func (st *bundleIntegrationStore) ListWorkspaceSnapshots(context.Context) ([]db.WorkspaceSnapshotRow, error) {
	return nil, nil
}
func (st *bundleIntegrationStore) SaveWorkspaceSnapshot(context.Context, string, json.RawMessage) error {
	return nil
}

type bundleKBHub struct {
	*batchTestHub
}

func (h *bundleKBHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.batchTestHub.Hello(ctx)
	hello.KB = &assistant.KBSettings{}
	return hello, err
}

func writeKBProject(t *testing.T, kbDir, slug, name, status string, dirs []string) {
	t.Helper()
	st, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&kb.Project{
		Slug:   slug,
		Name:   name,
		Status: status,
		Dirs:   dirs,
	}); err != nil {
		t.Fatal(err)
	}
}

func newBundleIntegrationService(t *testing.T, hub *batchTestHub, store assistant.Store, kbDir string) *assistant.Service {
	t.Helper()
	opts := assistant.Options{
		Hub:     &bundleKBHub{batchTestHub: hub},
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	}
	if kbDir != "" {
		opts.KB = &knowledge.Options{Dir: kbDir}
	}
	return assistant.New(opts)
}

func TestModelLedBundleToolPreviewAndSingleBatchApprovalCard(t *testing.T) {
	ctx := context.Background()
	kbDir := t.TempDir()
	writeKBProject(t, kbDir, "persona", "Persona", "active", []string{
		"box-online:~/code/persona",
		"box-online:/home/dev/already-trusted",
		"box-offline:/srv/offline-repo",
	})
	writeKBProject(t, kbDir, "archived-proj", "Archived", "done", []string{
		"box-online:/home/dev/done-repo",
	})

	hub := newBatchTestHub("en", true, // AutoApproveReversibleSettings=true must NEVER bypass the card
		assistant.Device{ID: "box-online", Name: "Workstation", Home: "/home/dev", Online: true},
		assistant.Device{ID: "box-offline", Name: "BackupBox", Home: "/home/dev", Online: false},
	)
	store := newBundleIntegrationStore(
		workspaceboard.Card{ID: "c1", MachineID: "box-online", Title: "BoardApp", Cwd: "/home/dev/board-app"},
		workspaceboard.Card{ID: "c2", MachineID: "box-online", Title: "OldCard", Cwd: "/home/dev/old-card", Archived: true},
	)
	if err := store.PutSetting(ctx, "tasks.trust", []string{"box-online|/home/dev/already-trusted|edit"}); err != nil {
		t.Fatal(err)
	}
	// Pre-set task_lessons=true so preview automatically marks it already_met.
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"task_lessons":          true,
		"auto_supervision_mode": "outcomes",
	}); err != nil {
		t.Fatal(err)
	}

	svc := newBundleIntegrationService(t, hub, store, kbDir)

	// 1. Direct write to read-only assistant.model_led_bundle must fail without issuing a card.
	deniedSet := callSettingsTool(ctx, svc, "c_main", map[string]any{
		"action": "set",
		"key":    settings.ModelLedBundleKey,
		"value":  true,
	})
	if !deniedSet.IsError {
		t.Fatalf("expected error on set %s, got %+v", settings.ModelLedBundleKey, deniedSet)
	}

	// 2. Read-only preview returns pending settings, bound directories, and ready-to-submit batch changes.
	res := callSettingsTool(ctx, svc, "c_main", map[string]any{
		"action": "get",
		"key":    settings.ModelLedBundleKey,
	})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("get %s failed: %+v", settings.ModelLedBundleKey, res)
	}
	var preview struct {
		CurrentPolicy       string                                      `json:"current_policy"`
		PolicyAlreadyMet    bool                                        `json:"policy_already_met"`
		PendingSettings     []assistantwire.ModelLedBundleSettingItem   `json:"pending_settings"`
		AlreadyMetSettings  []string                                    `json:"already_met_settings"`
		TrustDirectories    []assistantwire.ModelLedBundleDirectoryItem `json:"trust_directories"`
		AlreadyTrustedCount int                                         `json:"already_trusted_count"`
		RecommendedChanges  []json.RawMessage                           `json:"recommended_changes"`
		ApprovalCardReq     bool                                        `json:"approval_card_required"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &preview); err != nil {
		t.Fatalf("decode preview: %v\nraw=%s", err, res.Content[0].Text)
	}
	if preview.CurrentPolicy != "guided" || preview.PolicyAlreadyMet || !preview.ApprovalCardReq {
		t.Fatalf("unexpected preview header: %+v", preview)
	}
	if !slices.Equal(preview.AlreadyMetSettings, []string{"assistant.task_lessons"}) {
		t.Fatalf("AlreadyMetSettings = %+v, want [assistant.task_lessons]", preview.AlreadyMetSettings)
	}
	if len(preview.PendingSettings) != 4 {
		t.Fatalf("expected 4 pending settings, got %d: %+v", len(preview.PendingSettings), preview.PendingSettings)
	}
	if preview.AlreadyTrustedCount != 1 {
		t.Fatalf("AlreadyTrustedCount = %d, want 1", preview.AlreadyTrustedCount)
	}
	// Expect 3 directories: 2 online (board-app, persona) + 1 offline (offline-repo); done-repo and old-card excluded.
	if len(preview.TrustDirectories) != 3 {
		t.Fatalf("expected 3 trust directories, got %d: %+v", len(preview.TrustDirectories), preview.TrustDirectories)
	}
	if !preview.TrustDirectories[0].Online || !preview.TrustDirectories[1].Online || preview.TrustDirectories[2].Online {
		t.Fatalf("expected online dirs first and offline last: %+v", preview.TrustDirectories)
	}
	// RecommendedChanges = 1 policy + 4 pending settings + 2 default-checked online dirs = 7 items.
	if len(preview.RecommendedChanges) != 7 {
		t.Fatalf("expected 7 recommended changes, got %d: %s", len(preview.RecommendedChanges), res.Content[0].Text)
	}

	// 3. Submit recommended_changes through persona_settings batch -> single unified approval card (never auto-approved).
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, svc, "c_main", map[string]any{
			"action":  "batch",
			"changes": preview.RecommendedChanges,
		})
	}()
	card := awaitBatchCard(t, hub)
	if card.ToolName != "persona_settings" || !strings.Contains(card.Summary, "model_led") || !strings.Contains(card.Summary, "/home/dev/code/persona") {
		t.Fatalf("unexpected batch card summary: %+v", card)
	}
	answerCard(t, ctx, svc, card.ID, true)
	select {
	case out := <-done:
		if out.IsError {
			t.Fatalf("batch apply failed: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for batch result")
	}

	// 4. Verify all settings and tasks.trust applied atomically.
	for _, tc := range []struct {
		key  string
		want string
	}{
		{"assistant.orchestration_policy", "model_led"},
		{"assistant.agent_card_supervision", "supervised"},
		{"assistant.task_lessons", "true"},
		{"assistant.auto_supervision_mode", "all"},
		{"assistant.autopull_idle_directions", "true"},
		{"assistant.supervision_batch_minutes", "15"},
	} {
		got := callSettingsTool(ctx, svc, "c_main", map[string]any{"action": "get", "key": tc.key})
		if got.IsError || got.Content[0].Text != tc.want {
			t.Fatalf("get %s = %+v, want %q", tc.key, got, tc.want)
		}
	}
	var trusted []string
	if _, err := store.Setting(ctx, "tasks.trust", &trusted); err != nil {
		t.Fatal(err)
	}
	for _, wantKey := range []string{
		"box-online|/home/dev/already-trusted|edit",
		"box-online|/home/dev/board-app|edit",
		"box-online|/home/dev/code/persona|edit",
	} {
		if !slices.Contains(trusted, wantKey) {
			t.Fatalf("missing trust key %q in %+v", wantKey, trusted)
		}
	}
	// Offline dir was unchecked by default so must not have been added.
	if slices.Contains(trusted, "box-offline|/srv/offline-repo|edit") {
		t.Fatalf("offline dir should not be auto-added when not selected: %+v", trusted)
	}
}

func TestModelLedBundleHTTPEndToEnd(t *testing.T) {
	ctx := context.Background()
	kbDir := t.TempDir()
	writeKBProject(t, kbDir, "alpha", "Alpha", "active", []string{
		"m1:~/work/alpha",
		"m-off:/srv/beta",
	})
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "m1", Name: "Primary", Home: "/home/dev", Online: true},
		assistant.Device{ID: "m-off", Name: "Offline", Home: "/home/dev", Online: false},
	)
	store := newBundleIntegrationStore()
	svc := newBundleIntegrationService(t, hub, store, kbDir)

	// Preview via HTTP
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/settings/model-led-bundle", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bundle status=%d body=%s", rec.Code, rec.Body.String())
	}
	var preview assistantwire.ModelLedBundlePreview
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.CurrentPolicy != "guided" || len(preview.Directories) != 2 {
		t.Fatalf("unexpected HTTP preview: %+v", preview)
	}

	// Apply subset: agent_card_supervision + supervision_batch_minutes + online directory only
	body, _ := json.Marshal(assistantwire.ModelLedBundleApplyRequest{
		SettingKeys: []assistantwire.ModelLedBundleSettingKey{
			assistantwire.BundleAgentCardSupervision,
			assistantwire.BundleSupervisionBatchMinutes,
		},
		DirectoryKeys: []string{"m1|/home/dev/work/alpha|edit"},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewReader(body))
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST bundle status=%d body=%s", rec.Code, rec.Body.String())
	}
	var result assistantwire.ModelLedBundleApplyResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.OrchestrationPolicy != "model_led" || result.AgentCardSupervision != "supervised" || result.SupervisionBatchMinutes != 15 || result.TaskLessons || result.AutopullIdleDirections {
		t.Fatalf("unexpected HTTP apply result: %+v", result)
	}
	if !slices.Equal(result.AddedTrustKeys, []string{"m1|/home/dev/work/alpha|edit"}) {
		t.Fatalf("unexpected AddedTrustKeys: %+v", result.AddedTrustKeys)
	}

	// Re-preview reflects updated state: policy_already_met=true, already_trusted_count=1, only offline dir remains.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/settings/model-led-bundle", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second GET bundle status=%d", rec.Code)
	}
	var after assistantwire.ModelLedBundlePreview
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if !after.PolicyAlreadyMet || after.AlreadyTrustedCount != 1 || len(after.Directories) != 1 || after.Directories[0].Online {
		t.Fatalf("unexpected post-apply preview: %+v", after)
	}

	// Verify tasks.trust persistence via store
	var trusted []string
	if _, err := store.Setting(ctx, "tasks.trust", &trusted); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(trusted, []string{"m1|/home/dev/work/alpha|edit"}) {
		t.Fatalf("stored tasks.trust = %+v", trusted)
	}
}
