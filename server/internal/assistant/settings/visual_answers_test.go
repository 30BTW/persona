package settings_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/visualanswers"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

type visualAnswersTestHub struct {
	assistant.Hub
	mu     sync.Mutex
	events []string
}

func (h *visualAnswersTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en"}, nil
}

func (h *visualAnswersTestHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *visualAnswersTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *visualAnswersTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *visualAnswersTestHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var header struct {
		Type string `json:"type"`
	}
	if len(b.Message) > 0 && json.Unmarshal(b.Message, &header) == nil && header.Type != "" {
		h.events = append(h.events, header.Type)
	}
}

func (h *visualAnswersTestHub) Tell(string, any) error { return nil }

func (h *visualAnswersTestHub) recordedEvents() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.events...)
}

func TestVisualAnswersAndIntelligentUISettingsLifecycle(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := &visualAnswersTestHub{}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	type profileState struct {
		VisualAnswersDensity string `json:"visual_answers_density"`
		IntelligentUIV1      bool   `json:"intelligent_ui_v1"`
		VisualAnswersLane2B  bool   `json:"visual_answers_lane2b"`
	}
	req := func(method, manager, role, body string) (*httptest.ResponseRecorder, profileState) {
		t.Helper()
		url := "/api/v1/assistant"
		if manager != "" {
			url += "?manager=" + manager
		}
		r := httptest.NewRequest(method, url, strings.NewReader(body)).WithContext(t.Context())
		if role != "" {
			r.Header.Set(assistant.RoleHeader, role)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var state profileState
		_ = json.Unmarshal(w.Body.Bytes(), &state)
		return w, state
	}
	put := func(manager, role, body string, status int) string {
		t.Helper()
		w, _ := req(http.MethodPut, manager, role, body)
		if w.Code != status {
			t.Fatalf("PUT %s (manager=%q role=%q): got %d, want %d: %s", body, manager, role, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}

	// Verify defaults: density is "auto", Labs flags default off (false).
	w, state := req(http.MethodGet, "assistant", "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET default: code=%d", w.Code)
	}
	if state.VisualAnswersDensity != settings.VisualAnswersDensityAuto || state.IntelligentUIV1 || state.VisualAnswersLane2B {
		t.Fatalf("unexpected defaults: density=%q intelligent_ui_v1=%t lane2b=%t",
			state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}

	// Access control: cross-manager, missing manager, read-only role, and invalid density are rejected.
	put("another", "full", `{"intelligent_ui_v1":true}`, http.StatusForbidden)
	put("", "full", `{"visual_answers_density":"compact"}`, http.StatusBadRequest)
	put("assistant", "read", `{"visual_answers_lane2b":true}`, http.StatusForbidden)
	put("assistant", "full", `{"visual_answers_density":"verbose"}`, http.StatusBadRequest)

	// Update all three with matching optimistic locks.
	put("assistant", "full", `{
		"visual_answers_density": "compact",
		"expected_visual_answers_density": "auto",
		"intelligent_ui_v1": true,
		"expected_intelligent_ui_v1": false,
		"visual_answers_lane2b": true,
		"expected_visual_answers_lane2b": false
	}`, http.StatusOK)
	w, state = req(http.MethodGet, "assistant", "full", "")
	if w.Code != http.StatusOK || state.VisualAnswersDensity != settings.VisualAnswersDensityCompact || !state.IntelligentUIV1 || !state.VisualAnswersLane2B {
		t.Fatalf("GET after update: code=%d density=%q intelligent_ui_v1=%t lane2b=%t",
			w.Code, state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}
	if evs := hub.recordedEvents(); !slices.Contains(evs, string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("expected %s broadcast, got %+v", assistantwire.SettingsChangedEventType, evs)
	}

	// Stale expected_* returns 409 configuration_conflict.
	for _, body := range []string{
		`{"visual_answers_density":"text_only","expected_visual_answers_density":"auto"}`,
		`{"intelligent_ui_v1":false,"expected_intelligent_ui_v1":false}`,
		`{"visual_answers_lane2b":false,"expected_visual_answers_lane2b":false}`,
	} {
		conflictBody := put("assistant", "full", body, http.StatusConflict)
		var errResp struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(conflictBody), &errResp); err != nil || errResp.Code != "configuration_conflict" {
			t.Fatalf("expected configuration_conflict for %s, got %s", body, conflictBody)
		}
	}

	// Switch density to text_only and roll Labs flags back off.
	put("assistant", "full", `{
		"visual_answers_density": "text_only",
		"expected_visual_answers_density": "compact",
		"intelligent_ui_v1": false,
		"expected_intelligent_ui_v1": true,
		"visual_answers_lane2b": false,
		"expected_visual_answers_lane2b": true
	}`, http.StatusOK)
	w, state = req(http.MethodGet, "assistant", "full", "")
	if w.Code != http.StatusOK || state.VisualAnswersDensity != settings.VisualAnswersDensityTextOnly || state.IntelligentUIV1 || state.VisualAnswersLane2B {
		t.Fatalf("GET after rollback: code=%d density=%q intelligent_ui_v1=%t lane2b=%t",
			w.Code, state.VisualAnswersDensity, state.IntelligentUIV1, state.VisualAnswersLane2B)
	}
}

func TestAssistantClaudeMDVisualAnswersDensity(t *testing.T) {
	// Default (unset -> auto) and explicit "auto" render identical proactive UI v14 guidance.
	defaultMD := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
		VisualAnswersDensity: settings.VisualAnswersDensityMode(""),
	})
	autoMD := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
		VisualAnswersDensity: settings.VisualAnswersDensityAuto,
	})
	if autoMD != defaultMD {
		t.Fatalf("explicit auto density diverged from unset default")
	}
	for _, want := range []string{
		"原理/算法/架构",
		"计算器/权衡",
		"公式/内存/空间布局",
		"主动读 `persona-views`",
		"UI v14 `persona-view`",
		"1–2句简单问答保持纯文本",
	} {
		if !strings.Contains(autoMD, want) {
			t.Errorf("auto AGENTS.md missing %q", want)
		}
	}

	// Compact mode requests concise cards / compact expandable summaries.
	compactMD := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
		VisualAnswersDensity: settings.VisualAnswersDensityCompact,
	})
	for _, want := range []string{"`compact`", "UI v14 `persona-view`", "短卡或可展开摘要", "persona-views"} {
		if !strings.Contains(compactMD, want) {
			t.Errorf("compact AGENTS.md missing %q", want)
		}
	}
	if strings.Contains(autoMD, "短卡或可展开摘要") {
		t.Errorf("auto AGENTS.md includes the compact density rule")
	}

	// Text-only mode enforces plain text and omits persona-view/html card instructions.
	textOnlyMD := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
		VisualAnswersDensity: settings.VisualAnswersDensityTextOnly,
	})
	for _, want := range []string{"`text_only`", "仅用纯文本", "不用卡片、`view_show`/`view_update` 或 `context_view`", "ask_user"} {
		if !strings.Contains(textOnlyMD, want) {
			t.Errorf("text_only AGENTS.md missing %q", want)
		}
	}
	if strings.Contains(textOnlyMD, "persona-views") {
		t.Errorf("text_only AGENTS.md must not instruct reading persona-views")
	}

	// FullViewGuide also respects text_only (never emits card examples).
	fullTextOnly := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
		FullViewGuide:        true,
		VisualAnswersDensity: settings.VisualAnswersDensityTextOnly,
	})
	if blocks := wire.AssistantViewBlocks(fullTextOnly); len(blocks) != 0 {
		t.Fatalf("FullViewGuide with text_only still emitted %d persona-view blocks", len(blocks))
	}
	if !strings.Contains(fullTextOnly, "`text_only`") {
		t.Errorf("FullViewGuide with text_only missing text_only rule")
	}

	// English and Japanese branches follow visual_answers_density as well.
	for _, tc := range []struct {
		lang    string
		density string
		want    []string
	}{
		{"English", settings.VisualAnswersDensityAuto, []string{"Read `persona-views`", "UI v14 `persona-view` proactively", "1–2 sentence Q&A as plain text"}},
		{"English", settings.VisualAnswersDensityCompact, []string{"`compact`", "a concise card or expandable summary", "persona-views"}},
		{"English", settings.VisualAnswersDensityTextOnly, []string{"`text_only`", "plain text without cards", "`view_show`, `view_update`, or `context_view`", "Use `ask_user`"}},
		{"日本語", settings.VisualAnswersDensityAuto, []string{"`persona-views` を読み", "UI v14 `persona-view`", "1〜2 文の簡単な問答はプレーンテキスト"}},
		{"日本語", settings.VisualAnswersDensityCompact, []string{"`compact`", "簡潔なカードか折りたたみ要約", "persona-views"}},
		{"日本語", settings.VisualAnswersDensityTextOnly, []string{"`text_only`", "プレーンテキストのみ", "カード・`view_show` / `view_update`・`context_view` は使わず", "`ask_user`"}},
	} {
		got := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{
			Language:             tc.lang,
			VisualAnswersDensity: tc.density,
		})
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("lang=%q density=%q missing %q", tc.lang, tc.density, want)
			}
		}
	}
}

func TestMergeActionValueFieldsV14Bindings(t *testing.T) {
	raw := []byte(`{
		"fallback": "Batch size explorer",
		"model": {"batch": 32},
		"sections": [{
			"items": [
				{"type": "control_bar", "kind": "pills", "bind": "batch", "options": [{"label": "32", "value": 32}, {"label": "256", "value": 256}]},
				{"type": "button", "title": "Reset", "action": {"id": "reset", "set": {"batch": 32}}},
				{"type": "button", "title": "Apply", "action": {"id": "apply", "reply": "Use batch size", "values": {"selected_batch": {"$expr": ["fmt", "{}", ["get", "batch"]]}, "mode": "fast"}}}
			]
		}]
	}`)
	v, err := wire.ParseAssistantView(raw)
	if err != nil {
		t.Fatalf("ParseAssistantView: %v", err)
	}
	resetAct := v.Sections[0].Items[1].Action
	if resetAct == nil || resetAct.Reply != "" || resetAct.Set == nil {
		t.Fatalf("expected local set action, got %+v", resetAct)
	}
	applyAct := v.Sections[0].Items[2].Action
	if applyAct == nil {
		t.Fatal("missing apply action")
	}
	fields := map[string]wire.Component{}
	visualanswers.MergeActionValueFields(fields, applyAct)
	if _, ok := fields["selected_batch"]; !ok {
		t.Fatalf("expected bound value key selected_batch in fields, got %+v", fields)
	}
	if _, ok := fields["mode"]; !ok {
		t.Fatalf("expected literal value key mode in fields, got %+v", fields)
	}
	if _, ok := fields["extra"]; ok {
		t.Fatalf("unexpected undeclared key in fields: %+v", fields)
	}
}
