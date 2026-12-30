package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeTemplateHost struct {
	values     map[string]bool
	prepareErr map[string]error
}

func (f *fakeTemplateHost) Lang(context.Context) i18n.Lang { return i18n.Default }

func (f *fakeTemplateHost) PrepareTemplateSetting(_ context.Context, key, action string, value json.RawMessage, _ i18n.Lang) (TemplateAction, bool, bool, error) {
	cur, ok := f.values[key]
	if !ok {
		return TemplateAction{}, false, false, nil
	}
	if action == "" {
		return TemplateAction{}, true, false, nil
	}
	if err := f.prepareErr[key]; err != nil {
		return NewTemplateAction("Title "+key, "", nil, nil), true, false, err
	}
	if action != "set" {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("only set is supported")
	}
	var want bool
	if err := json.Unmarshal(value, &want); err != nil {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("value must be a boolean")
	}
	if cur == want {
		return NewTemplateAction("Title "+key, "already set", nil, nil), true, false, nil
	}
	return NewTemplateAction(
		"Title "+key,
		"",
		func(i18n.Lang) string { return "before → after" },
		func(context.Context) (string, error) {
			f.values[key] = want
			return "saved", nil
		},
	), true, false, nil
}

func callTemplateRoute(t *testing.T, h TemplateHost, body, role string) (int, []templateSettingResult) {
	t.Helper()
	mux := http.NewServeMux()
	TemplateRoutes(func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, fn) }, h)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/templates/settings", strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out struct {
		Results []templateSettingResult `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Results
}

func TestTemplateSettingsExcludedKeys(t *testing.T) {
	h := &fakeTemplateHost{values: map[string]bool{
		"assistant.main_tasks_quiet":        true,
		"assistant.standing_authorizations": true,
		"assistant.outbound_identity":       true,
		OutboundUserConfirmKey:              true,
		"assistant.outbound_privacy":        true,
		"assistant.outbound_compose_mode":   true,
		"assistant.outbound_doc_brief_mode": true,
		"assistant.agent_communication":     true,
		"assistant.inbox_automation":        true,
		DeliveryGateKey:                     true,
		DoneNeedsDeliveryKey:                true,
		ParkWatchAutoApproveKey:             true,
		permissions.OrchestrationPolicyKey:  true,
		CrossSpaceBorrowKey:                 true,
		DiscoveredOptInKey:                  true,
		LaunchersHiddenKey:                  true,
		AutoApproveReversibleSettingsKey:    true,
		SpendingCapSettingToolKey:           true,
		WorkflowBudgetSettingToolKey:        true,
		"modules":                           true,
		"assistant.recording_audio_days":    true,
		"assistant.recording_days":          true,
		"assistant.recording_text_days":     true,
		"assistant.minutes_days":            true,
		trustSettingKey:                     true,
	}}
	body := `{"dry_run":true,"settings":[
		{"key":"assistant.standing_authorizations","value":{}},
		{"key":"assistant.outbound_identity","value":"user"},
		{"key":"assistant.outbound_user_confirm","value":false},
		{"key":"assistant.outbound_privacy","value":"off"},
		{"key":"assistant.outbound_compose_mode","value":"off"},
		{"key":"assistant.outbound_doc_brief_mode","value":"off"},
		{"key":"assistant.agent_communication","value":true},
		{"key":"assistant.inbox_automation","value":{}},
		{"key":"assistant.delivery_gate","value":"off"},
		{"key":"assistant.done_needs_delivery","value":false},
		{"key":"assistant.park_watch_auto_approve","value":true},
		{"key":"assistant.orchestration_policy","value":"autonomous"},
		{"key":"assistant.cross_space_borrow_enabled","value":true},
		{"key":"execution.discovered_opt_in","value":[]},
		{"key":"launchers.hidden","action":"add","value":"codex"},
		{"key":"assistant.auto_approve_reversible_settings","value":true},
		{"key":"assistant.spending_cap","value":{"enabled":false}},
		{"key":"assistant.workflow_budget","value":{"mode":"off"}},
		{"key":"assistant.modules","value":{}},
		{"key":"modules","value":{}},
		{"key":"assistant.recording_audio_days","value":1},
		{"key":"assistant.recording_days","value":1},
		{"key":"assistant.recording_text_days","value":1},
		{"key":"assistant.minutes_days","value":1},
		{"key":"tasks.trust","action":"add","value":{"machine":"m","directory":"/tmp/proj"}},
		{"key":"direction.lead-1.prompt","value":"be bold"},
		{"key":"assistant.main_tasks_quiet","value":false}
	]}`
	code, got := callTemplateRoute(t, h, body, "full")
	if code != http.StatusOK || len(got) != 27 {
		t.Fatalf("code=%d got=%+v", code, got)
	}
	for i := range len(got) - 1 {
		if got[i].Status != TemplateStatusNotAllowed {
			t.Errorf("item %d (%s): got %q, want %q", i, got[i].Key, got[i].Status, TemplateStatusNotAllowed)
		}
	}
	if last := got[len(got)-1]; last.Status != TemplateStatusChange {
		t.Errorf("last item (%s): got %q, want %q", last.Key, last.Status, TemplateStatusChange)
	}
}

func TestTemplateExcludedCoversAllTier3HardRedLineKeys(t *testing.T) {
	// Every catalog key that SettingRiskTier marks as Tier3HardRedLine must be rejected by IsTemplateExcluded
	// and explicitly mirrored in templateExcludedKeys so policy_tier.go and templates.go cannot silently drift.
	for _, key := range CatalogKeys() {
		if SettingRiskTier(key, "set", false, true) == Tier3HardRedLine {
			if !IsTemplateExcluded(key) {
				t.Errorf("Tier3HardRedLine catalog key %q is not excluded by IsTemplateExcluded", key)
			}
			canonical := ManagerKey(key)
			if !SensitiveKey(canonical) && !templateExcludedKeys[canonical] && !templateExcludedKeys[BatchConflictGroup(strings.ToLower(canonical))] {
				t.Errorf("Tier3HardRedLine catalog key %q (canonical %q) is missing from templateExcludedKeys", key, canonical)
			}
		}
	}
	// Non-Tier3 ordinary template keys must remain allowed.
	for _, allowed := range []string{"assistant.main_tasks_quiet", "agents.hidden_dirs", "assistant.recent_task_chats"} {
		if IsTemplateExcluded(allowed) {
			t.Errorf("ordinary template key %q should not be excluded", allowed)
		}
	}
	// Empty key is not classified as not_allowed; let the route return unsupported.
	if IsTemplateExcluded("") || IsTemplateExcluded("   ") {
		t.Error("empty key must not be classified as excluded")
	}
	// Case-insensitive and alias variants of Tier3 keys must still be excluded.
	for _, variant := range []string{
		"ASSISTANT.OUTBOUND_COMPOSE_MODE",
		"assistant.outbound_doc_brief_mode",
		"assistant.modules",
		"modules",
		"assistant.recording_days",
		"assistant.done_needs_delivery",
		"mail.accounts",
		"assistant.api_key",
	} {
		if !IsTemplateExcluded(variant) {
			t.Errorf("variant %q should be excluded", variant)
		}
	}
}

type failingProbeStore struct {
	platform.Store
	errs map[string]error
}

func (f failingProbeStore) Setting(_ context.Context, key string, _ any) (bool, error) {
	if err := f.errs[key]; err != nil {
		return false, err
	}
	return false, nil
}

func TestIsTemplatePrepareFailure(t *testing.T) {
	ctx := t.Context()
	unread := errors.New("the assistant's settings could not be read")
	dbReadErr := errors.New("postgres connection reset")
	st := failingProbeStore{errs: map[string]error{"assistant.kb_rewrite_pacing": dbReadErr}}

	for _, tc := range []struct {
		name string
		key  string
		err  error
		want bool
	}{
		{name: "validation error", key: "assistant.main_tasks_quiet", err: errors.New("value must be true or false"), want: false},
		{name: "wrapped store error", key: "assistant.main_tasks_quiet", err: TemplateStoreError(errors.New("disk io")), want: true},
		{name: "context canceled", key: "assistant.main_tasks_quiet", err: context.Canceled, want: true},
		{name: "context deadline", key: "assistant.main_tasks_quiet", err: context.DeadlineExceeded, want: true},
		{name: "profile conflict", key: "assistant.main_tasks_quiet", err: ErrProfileConflict, want: true},
		{name: "unread sentinel", key: "assistant.main_tasks_quiet", err: unread, want: true},
		{name: "no database on hub", key: "assistant.main_tasks_quiet", err: errors.New("no database on this hub"), want: true},
		{name: "no database on manager", key: "assistant.main_tasks_quiet", err: errors.New("no database on this manager"), want: true},
		{name: "persistent settings required", key: "web.fonts.sans", err: errors.New("web font settings need a database"), want: true},
		{name: "probed key store read error", key: "assistant.kb_rewrite_pacing", err: dbReadErr, want: true},
		{name: "unrelated validation error on failing key", key: "assistant.kb_rewrite_pacing", err: errors.New("chat_min_interval must be >= 0"), want: false},
	} {
		if got := IsTemplatePrepareFailure(ctx, st, tc.key, tc.err, unread); got != tc.want {
			t.Errorf("%s: got %v, want %v (err=%v)", tc.name, got, tc.want, tc.err)
		}
	}
}

func TestTemplateSettingsPrepareFailureReportedAsFailed(t *testing.T) {
	h := &fakeTemplateHost{
		values:     map[string]bool{"assistant.main_tasks_quiet": true},
		prepareErr: map[string]error{"assistant.main_tasks_quiet": errors.New("store read timeout")},
	}
	code, got := callTemplateRoute(t, h, `{"dry_run":true,"settings":[{"key":"assistant.main_tasks_quiet","value":false}]}`, "full")
	if code != http.StatusOK || len(got) != 1 {
		t.Fatalf("code=%d got=%+v", code, got)
	}
	if got[0].Status != TemplateStatusFailed || got[0].Title != "Title assistant.main_tasks_quiet" || got[0].Error != "store read timeout" {
		t.Fatalf("got %+v, want status=failed with title and error", got[0])
	}
}
