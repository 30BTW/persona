package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func assistantHTTPRequest(t *testing.T, svc *assistant.Service, method, path, manager, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if manager != "" {
		req.Header.Set(assistantwire.ManagerHeader, manager)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func readPolicyHTTP(t *testing.T, svc *assistant.Service, manager string) string {
	t.Helper()
	rec := assistantHTTPRequest(t, svc, http.MethodGet, "/api/v1/assistant", manager, "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		OrchestrationPolicy string `json:"orchestration_policy"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.OrchestrationPolicy
}

func TestOrchestrationPolicyThreeTierHTTPGuardrailsAndDowngrade(t *testing.T) {
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newBundleIntegrationStore()
	svc := newBundleIntegrationService(t, hub, store, "")

	// Default is conservative guided.
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("default policy = %q, want guided", got)
	}

	// Escalating to autonomous without confirm_autonomous or with confirm_autonomous=false must fail with 400 + stable code.
	for _, body := range []string{
		`{"orchestration_policy":"autonomous"}`,
		`{"orchestration_policy":"autonomous","confirm_autonomous":false}`,
		`{"orchestration_policy":"autonomous","confirm_autonomous":null}`,
	} {
		rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s: status=%d want 400 body=%s", body, rec.Code, rec.Body.String())
		}
		var errBody struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatal(err)
		}
		if errBody.Code != settings.CodeAutonomousConfirmRequired || strings.TrimSpace(errBody.Error) == "" {
			t.Fatalf("body=%s: unexpected error payload %+v", body, errBody)
		}
		if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
			t.Fatalf("policy mutated on rejected request: %q", got)
		}
	}

	// Non-boolean confirm_autonomous fails with 400.
	rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":"true"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-bool confirm_autonomous: status=%d want 400", rec.Code)
	}

	// Non-full roles and missing/wrong manager headers are blocked even with confirm_autonomous=true.
	for _, tc := range []struct {
		name, path, manager, role string
		wantStatus                int
	}{
		{"missing manager", "/api/v1/assistant", "", "full", http.StatusBadRequest},
		{"wrong manager", "/api/v1/assistant", "other", "full", http.StatusForbidden},
		{"answer role", "/api/v1/assistant", "assistant", "answer", http.StatusForbidden},
		{"extension role", "/api/v1/assistant", "assistant", "extension", http.StatusForbidden},
		{"read role", "/api/v1/assistant", "assistant", "read", http.StatusForbidden},
	} {
		rec := assistantHTTPRequest(t, svc, http.MethodPut, tc.path, tc.manager, tc.role,
			`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}

	// Explicit owner confirmation via PUT succeeds and persists across service restart.
	rec = assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirmed autonomous PUT: status=%d body=%s", rec.Code, rec.Body.String())
	}
	svc = newBundleIntegrationService(t, hub, store, "")
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("reloaded policy = %q, want autonomous", got)
	}

	// Unrelated settings edits while in autonomous do not require confirm_autonomous and preserve autonomous.
	rec = assistantHTTPRequest(t, svc, http.MethodPatch, "/api/v1/assistant", "assistant", "full",
		`{"notes":"still autonomous"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unrelated PATCH while autonomous: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("policy drifted after unrelated PATCH: %q", got)
	}

	// One-click downgrade to model_led and guided succeeds WITHOUT confirm_autonomous.
	for _, target := range []string{settings.OrchestrationModelLed, settings.OrchestrationGuided} {
		// Re-enable autonomous before testing each downgrade path directly from autonomous.
		rec = assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("re-enable autonomous: status=%d", rec.Code)
		}
		rec = assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"orchestration_policy":"`+target+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("downgrade autonomous -> %s: status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		if got := readPolicyHTTP(t, svc, "assistant"); got != target {
			t.Fatalf("after downgrade: policy = %q, want %q", got, target)
		}
	}
}

func TestOrchestrationPolicyMCPToolCannotEscalateToAutonomous(t *testing.T) {
	ctx := context.Background()
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	store := newBundleIntegrationStore()
	svc := newBundleIntegrationService(t, hub, store, "")

	callTool := func(args map[string]any) proto.ToolResult {
		raw, _ := json.Marshal(args)
		return svc.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "main-session",
			Arguments: raw,
		})
	}

	// 1. From guided: single set to autonomous must fail with zero cards.
	_, refusalErr := settings.ValidateOrchestrationPolicyToolWrite(json.RawMessage(`"autonomous"`))
	wantZh := i18n.Localize(refusalErr, i18n.ZhHans)
	wantEn := i18n.Localize(refusalErr, i18n.En)
	res := callTool(map[string]any{
		"action": "set",
		"key":    settings.OrchestrationPolicyKey,
		"value":  settings.OrchestrationAutonomous,
	})
	if !res.IsError || len(res.Content) == 0 || (!strings.Contains(res.Content[0].Text, wantZh) && !strings.Contains(res.Content[0].Text, wantEn)) {
		t.Fatalf("guided -> autonomous via MCP must fail clearly with %q or %q, got %+v", wantZh, wantEn, res)
	}
	if got := hub.pendingCardCount(); got != 0 {
		t.Fatalf("expected 0 cards on refused autonomous escalation, got %d", got)
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationGuided {
		t.Fatalf("policy changed after refused MCP escalation: %q", got)
	}

	// 2. Batch escalation containing autonomous + valid companion change must fail atomically with zero partial writes and zero cards.
	batchRes := callTool(map[string]any{
		"action": "batch",
		"changes": []map[string]any{
			{"action": "set", "key": "assistant.task_lessons", "value": true},
			{"action": "set", "key": settings.OrchestrationPolicyKey, "value": settings.OrchestrationAutonomous},
		},
	})
	if !batchRes.IsError {
		t.Fatalf("batch autonomous escalation must fail, got %+v", batchRes)
	}
	if got := hub.pendingCardCount(); got != 0 {
		t.Fatalf("expected 0 cards on refused batch autonomous escalation, got %d", got)
	}
	if tl := callTool(map[string]any{"action": "get", "key": "assistant.task_lessons"}); tl.Content[0].Text != "false" {
		t.Fatalf("partial write leaked task_lessons=%q", tl.Content[0].Text)
	}

	// 3. Even when the owner has already enabled autonomous via REST, an assistant in autonomous mode
	// still cannot set autonomous via MCP and PR-1 preserves normal owner approval cards for settings changes.
	rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner enable autonomous: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := callTool(map[string]any{"action": "get", "key": settings.OrchestrationPolicyKey}); got.IsError || got.Content[0].Text != settings.OrchestrationAutonomous {
		t.Fatalf("get while autonomous = %+v, want autonomous", got)
	}
	selfRes := callTool(map[string]any{
		"action": "set",
		"key":    settings.OrchestrationPolicyKey,
		"value":  settings.OrchestrationAutonomous,
	})
	if !selfRes.IsError || hub.pendingCardCount() != 0 {
		t.Fatalf("autonomous assistant self-setting autonomous must fail without cards, got res=%+v cards=%d", selfRes, hub.pendingCardCount())
	}

	// 4. Downgrading autonomous -> model_led via persona_settings still goes through explicit owner approval card (no unaudited card bypass in PR-1).
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callTool(map[string]any{
			"action": "set",
			"key":    settings.OrchestrationPolicyKey,
			"value":  settings.OrchestrationModelLed,
		})
	}()
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-time.After(5 * time.Second):
		t.Fatal("expected owner approval card when downgrading via persona_settings in PR-1")
	}
	if !strings.Contains(card.Summary, settings.OrchestrationAutonomous) || !strings.Contains(card.Summary, settings.OrchestrationModelLed) {
		t.Fatalf("unexpected downgrade card summary: %q", card.Summary)
	}
	yes := true
	ansRaw, _ := json.Marshal(proto.Resolution{Allow: &yes})
	if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: ansRaw}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.IsError {
			t.Fatalf("approved downgrade via persona_settings failed: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("persona_settings downgrade did not return after approval")
	}
	if got := readPolicyHTTP(t, svc, "assistant"); got != settings.OrchestrationModelLed {
		t.Fatalf("after approved downgrade: policy = %q, want model_led", got)
	}
}

func TestOrchestrationPolicyIndependentManagersAndBundleNeverEscalates(t *testing.T) {
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	storeA := newBundleIntegrationStore()
	storeB := newBundleIntegrationStore()
	svcA := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Store: func() assistant.Store { return storeA }, Modules: []modapi.Module{}, Logf: t.Logf})
	svcB := assistant.New(assistant.Options{ID: "work", Hub: hub, Store: func() assistant.Store { return storeB }, Modules: []modapi.Module{}, Logf: t.Logf})

	rec := assistantHTTPRequest(t, svcA, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"orchestration_policy":"autonomous","confirm_autonomous":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable autonomous on assistant: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := readPolicyHTTP(t, svcA, "assistant"); got != settings.OrchestrationAutonomous {
		t.Fatalf("assistant policy = %q, want autonomous", got)
	}
	if got := readPolicyHTTP(t, svcB, "work"); got != settings.OrchestrationGuided {
		t.Fatalf("work policy = %q, want guided", got)
	}

	// model_led_bundle preview on autonomous manager reports autonomous current_policy and model_led target_policy.
	previewRec := assistantHTTPRequest(t, svcA, http.MethodGet, "/api/v1/assistant/settings/model-led-bundle", "assistant", "full", "")
	if previewRec.Code != http.StatusOK {
		t.Fatalf("GET bundle status=%d body=%s", previewRec.Code, previewRec.Body.String())
	}
	var preview assistantwire.ModelLedBundlePreview
	if err := json.Unmarshal(previewRec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.CurrentPolicy != settings.OrchestrationAutonomous || preview.TargetPolicy != settings.ModelLedTargetPolicy || preview.PolicyAlreadyMet {
		t.Fatalf("unexpected bundle preview under autonomous: %+v", preview)
	}

	// Applying model_led_bundle on a guided manager switches only to model_led, never autonomous.
	applyRec := assistantHTTPRequest(t, svcB, http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", "work", "full", `{}`)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("POST bundle status=%d body=%s", applyRec.Code, applyRec.Body.String())
	}
	if got := readPolicyHTTP(t, svcB, "work"); got != settings.OrchestrationModelLed {
		t.Fatalf("work policy after bundle apply = %q, want model_led", got)
	}
}
