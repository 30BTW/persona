package setuproutes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type presetRevisionStore struct{ *platformtest.MemStore }

func (s presetRevisionStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revisions, err := s.SettingsWithRevisions(ctx, map[string]any{key: out})
	return revisions[key], revisions[key] != 0, err
}

func conditionalPresetFixture(t *testing.T) (*platformtest.FakeBase, *platformtest.MemStore, *atomic.Int32) {
	t.Helper()
	base := platformtest.NewBase(t)
	store := base.MemStore()
	base.SetStore(presetRevisionStore{store})
	refreshed := new(atomic.Int32)
	Routes(base, assistantwire.AssistantID, func(context.Context) { refreshed.Add(1) })
	return base, store, refreshed
}

func putPresetSetting(t *testing.T, store platform.Store, key string, value any) {
	t.Helper()
	if err := store.PutSetting(t.Context(), key, value); err != nil {
		t.Fatal(err)
	}
}

func presetProfile(t *testing.T, store platform.Store) map[string]json.RawMessage {
	t.Helper()
	var profile map[string]json.RawMessage
	if _, err := store.Setting(t.Context(), settings.ProfileKey, &profile); err != nil {
		t.Fatal(err)
	}
	return profile
}

func callConditionalPreset(t *testing.T, base *platformtest.FakeBase, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	pattern := assistantwire.RouteOnboardPresetConditionalApply
	if method == http.MethodGet {
		pattern = assistantwire.RouteOnboardPresetConditionalProbe
	}
	return serveRoute(t, base.Route(pattern), method, pattern, body, "full")
}

func decodePresetReply[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var reply T
	if response.Code != status {
		t.Fatalf("response = %d %s, want status %d", response.Code, response.Body, status)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

type presetResponse struct {
	Applied bool            `json:"applied"`
	Undo    json.RawMessage `json:"undo"`
}

type presetConflict struct {
	Code      string                                `json:"code"`
	Error     string                                `json:"error"`
	Conflicts []assistantwire.OnboardPresetConflict `json:"conflicts"`
}

const conditionalTwoChanges = `{"changes":[` +
	`{"key":"assistant.readonly_mode","before":{"kind":"unset"},"after":{"kind":"text","text":"prompt"}},` +
	`{"key":"assistant.autopull_idle_directions","before":{"kind":"boolean"},"after":{"kind":"boolean","boolean":true}}]}`

func TestConditionalPresetProbeNeedsSwitchAndRevisions(t *testing.T) {
	base, store, refreshed := conditionalPresetFixture(t)
	checkUnavailable := func() {
		t.Helper()
		before := store.Puts()
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if got := callConditionalPreset(t, base, method, conditionalTwoChanges); got.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s = %d %s, want 503", method, got.Code, got.Body)
			}
		}
		if store.Puts() != before || refreshed.Load() != 0 {
			t.Fatal("unavailable route wrote settings")
		}
	}
	checkUnavailable()
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	before := store.Puts()
	got := callConditionalPreset(t, base, http.MethodGet, "")
	if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != `{"version":2}` || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("probe = %d %s %v", got.Code, got.Body, got.Header())
	}
	if store.Puts() != before || refreshed.Load() != 0 || presetProfile(t, store) != nil {
		t.Fatal("the probe wrote settings")
	}
	base.SetStore(struct{ platform.Store }{store}) // No revision methods.
	checkUnavailable()
	base.SetStore(presetRevisionStore{store})
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, false)
	checkUnavailable()
}

func TestConditionalPresetUndoRestoresUnsetAndFalse(t *testing.T) {
	base, store, refreshed := conditionalPresetFixture(t)
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"readonly_mode":null,"autopull_idle_directions":false,"marker":{"n":[1,true,null]}}`))
	before := store.Puts()
	apply := decodePresetReply[presetResponse](t, callConditionalPreset(t, base, http.MethodPost, conditionalTwoChanges), http.StatusOK)
	const wantUndo = `{"changes":[{"key":"assistant.readonly_mode","before":{"kind":"text","text":"prompt"},"after":{"kind":"unset"}},{"key":"assistant.autopull_idle_directions","before":{"kind":"boolean","boolean":true},"after":{"kind":"boolean"}}]}`
	if !apply.Applied || string(apply.Undo) != wantUndo || store.Puts() != before+1 || refreshed.Load() != 1 {
		t.Fatalf("apply = %+v, undo = %s, writes = %d, refreshes = %d", apply, apply.Undo, store.Puts()-before, refreshed.Load())
	}
	undo := decodePresetReply[presetResponse](t, callConditionalPreset(t, base, http.MethodPost, string(apply.Undo)), http.StatusOK)
	profile := presetProfile(t, store)
	if !undo.Applied || profile["readonly_mode"] != nil || string(profile["autopull_idle_directions"]) != "false" || string(profile["marker"]) != `{"n":[1,true,null]}` || store.Puts() != before+2 || refreshed.Load() != 2 {
		t.Fatalf("undo applied=%v profile=%v writes=%d refreshes=%d", undo.Applied, profile, store.Puts()-before, refreshed.Load())
	}
	conflict := decodePresetReply[presetConflict](t, callConditionalPreset(t, base, http.MethodPost, string(apply.Undo)), http.StatusConflict)
	if conflict.Code != "settings_conflict" || conflict.Error != "Settings changed" || len(conflict.Conflicts) != 2 || store.Puts() != before+2 || refreshed.Load() != 2 {
		t.Fatalf("replayed undo: %+v; writes=%d, refreshes=%d", conflict, store.Puts()-before, refreshed.Load())
	}
}

func TestConditionalPresetUndoRejectsOneDriftWithoutPartialRestore(t *testing.T) {
	base, store, refreshed := conditionalPresetFixture(t)
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false}`))
	apply := decodePresetReply[presetResponse](t, callConditionalPreset(t, base, http.MethodPost, conditionalTwoChanges), http.StatusOK)
	putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"readonly_mode":"sandbox","autopull_idle_directions":true}`))
	before := store.Puts()
	conflict := decodePresetReply[presetConflict](t, callConditionalPreset(t, base, http.MethodPost, string(apply.Undo)), http.StatusConflict)
	want := []assistantwire.OnboardPresetConflict{{Key: assistantwire.OnboardPresetKeyReadOnlyMode, Expected: assistantwire.OnboardPresetText("prompt"), Actual: assistantwire.OnboardPresetText("sandbox")}}
	if !reflect.DeepEqual(conflict.Conflicts, want) || store.Puts() != before || refreshed.Load() != 1 || string(presetProfile(t, store)["autopull_idle_directions"]) != "true" {
		t.Fatalf("stale undo made a partial write: %+v", conflict)
	}
}

func TestConditionalPresetRejectsDriftInEachField(t *testing.T) {
	unset, text, boolean := assistantwire.OnboardPresetUnset(), assistantwire.OnboardPresetText, assistantwire.OnboardPresetBoolean
	changes := []assistantwire.OnboardPresetChange{
		{Key: assistantwire.OnboardPresetKeyReadOnlyMode, Before: unset, After: text("prompt")},
		{Key: assistantwire.OnboardPresetKeyWorkspacePreference, Before: unset, After: text("prefer-new")},
		{Key: assistantwire.OnboardPresetKeySupervisionMode, Before: unset, After: text("outcomes")},
		{Key: assistantwire.OnboardPresetKeyAutopullIdle, Before: unset, After: boolean(true)},
	}
	request, err := json.Marshal(assistantwire.OnboardPresetConditionalRequest{Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	base, store, refreshed := conditionalPresetFixture(t)
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	drift := []any{"sandbox", "prefer-existing", "off", false}
	actual := []assistantwire.OnboardPresetValue{text("sandbox"), text("prefer-existing"), text("off"), boolean(false)}
	for i, change := range changes {
		field := strings.TrimPrefix(string(change.Key), "assistant.")
		putPresetSetting(t, store, settings.ProfileKey, map[string]any{field: drift[i]})
		before := store.Puts()
		conflict := decodePresetReply[presetConflict](t, callConditionalPreset(t, base, http.MethodPost, string(request)), http.StatusConflict)
		want := []assistantwire.OnboardPresetConflict{{Key: change.Key, Expected: unset, Actual: actual[i]}}
		if !reflect.DeepEqual(conflict.Conflicts, want) || store.Puts() != before || refreshed.Load() != 0 {
			t.Fatalf("drift in %s: response=%+v writes=%d", change.Key, conflict, store.Puts()-before)
		}
	}
}

func TestConditionalPresetRoundTripsEveryAllowedValuePair(t *testing.T) {
	unset, text, boolean := assistantwire.OnboardPresetUnset(), assistantwire.OnboardPresetText, assistantwire.OnboardPresetBoolean
	for _, tc := range []struct {
		key    assistantwire.OnboardPresetKey
		values []assistantwire.OnboardPresetValue
	}{
		{assistantwire.OnboardPresetKeyReadOnlyMode, []assistantwire.OnboardPresetValue{unset, text("sandbox"), text("prompt")}},
		{assistantwire.OnboardPresetKeyWorkspacePreference, []assistantwire.OnboardPresetValue{unset, text("prefer-existing"), text("prefer-new")}},
		{assistantwire.OnboardPresetKeySupervisionMode, []assistantwire.OnboardPresetValue{unset, text("all"), text("outcomes"), text("off")}},
		{assistantwire.OnboardPresetKeyAutopullIdle, []assistantwire.OnboardPresetValue{unset, boolean(false), boolean(true)}},
	} {
		t.Run(string(tc.key), func(t *testing.T) {
			base, store, refreshed := conditionalPresetFixture(t)
			putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
			field := strings.TrimPrefix(string(tc.key), "assistant.")
			for _, before := range tc.values {
				for _, after := range tc.values {
					initial := map[string]any{"unrelated": 7}
					switch before.Kind {
					case assistantwire.OnboardPresetValueText:
						initial[field] = before.Text
					case assistantwire.OnboardPresetValueBoolean:
						initial[field] = before.Boolean
					}
					putPresetSetting(t, store, settings.ProfileKey, initial)
					beforeProfile := presetProfile(t, store)
					puts, refreshes := store.Puts(), refreshed.Load()
					request, err := json.Marshal(assistantwire.OnboardPresetConditionalRequest{Changes: []assistantwire.OnboardPresetChange{
						{Key: tc.key, Before: before, After: after},
					}})
					if err != nil {
						t.Fatal(err)
					}
					apply := decodePresetReply[presetResponse](t, callConditionalPreset(t, base, http.MethodPost, string(request)), http.StatusOK)
					if before == after {
						if apply.Applied || string(apply.Undo) != `{"changes":[]}` || store.Puts() != puts || refreshed.Load() != refreshes {
							t.Fatalf("no-op for %s did not return empty undo: %s", tc.key, apply.Undo)
						}
						continue
					}
					undo := decodePresetReply[presetResponse](t, callConditionalPreset(t, base, http.MethodPost, string(apply.Undo)), http.StatusOK)
					if !apply.Applied || !undo.Applied || store.Puts() != puts+2 || refreshed.Load() != refreshes+2 || !reflect.DeepEqual(presetProfile(t, store), beforeProfile) {
						t.Fatalf("%s: %+v -> %+v -> undo did not restore %+v", tc.key, before, after, beforeProfile)
					}
				}
			}
		})
	}
}

// presetCASStore injects a competing write exactly between the snapshot and its revision check.
type presetCASStore struct {
	presetRevisionStore
	checks atomic.Int32
	before func(context.Context, int32) error
}

func (s *presetCASStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, writes map[string]any) (map[string]int64, bool, error) {
	if _, profile := expected[settings.ProfileKey]; !profile {
		return nil, false, errors.New("missing profile revision")
	}
	if _, flag := expected[assistantwire.OnboardPresetsFeatureKey]; !flag {
		return nil, false, errors.New("missing feature revision")
	}
	if err := s.before(ctx, s.checks.Add(1)); err != nil {
		return nil, false, err
	}
	return s.MemStore.CompareSettingsRevisions(ctx, expected, writes)
}

func TestConditionalPresetRechecksMovedRevisions(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		value     any
		status    int
		writes    int
		checks    int32
	}{
		{"unrelated edit", settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false,"marker":42}`), 200, 1, 2},
		{"requested field drift", settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false,"readonly_mode":"sandbox"}`), 409, 0, 2},
		{"switch disabled", assistantwire.OnboardPresetsFeatureKey, false, 503, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, store, refreshed := conditionalPresetFixture(t)
			putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
			putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false}`))
			wrapped := &presetCASStore{presetRevisionStore: presetRevisionStore{store}, before: func(ctx context.Context, attempt int32) error {
				if attempt == 1 {
					return store.PutSetting(ctx, tc.key, tc.value)
				}
				return nil
			}}
			base.SetStore(wrapped)
			before := store.Puts()
			response := callConditionalPreset(t, base, http.MethodPost, conditionalTwoChanges)
			profile := presetProfile(t, store)
			if response.Code != tc.status || store.Puts() != before+1+tc.writes || refreshed.Load() != int32(tc.writes) || wrapped.checks.Load() != tc.checks {
				t.Fatalf("response=%d %s; profile=%v; writes=%d; checks=%d", response.Code, response.Body, profile, store.Puts()-before, wrapped.checks.Load())
			}
			if tc.writes == 1 && (string(profile["marker"]) != "42" || string(profile["readonly_mode"]) != `"prompt"` || string(profile["autopull_idle_directions"]) != "true") {
				t.Fatalf("write did not preserve the concurrent field: %v", profile)
			}
		})
	}
}

func TestConditionalPresetDoesNotRetryUncertainWrite(t *testing.T) {
	base, store, refreshed := conditionalPresetFixture(t)
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false}`))
	wrapped := &presetCASStore{presetRevisionStore: presetRevisionStore{store}, before: func(context.Context, int32) error {
		return errors.New("write outcome unknown")
	}}
	base.SetStore(wrapped)
	before := store.Puts()
	if got := callConditionalPreset(t, base, http.MethodPost, conditionalTwoChanges); got.Code != 503 || wrapped.checks.Load() != 1 || refreshed.Load() != 0 || store.Puts() != before {
		t.Fatalf("response=%d %s; attempts=%d; writes=%d", got.Code, got.Body, wrapped.checks.Load(), store.Puts()-before)
	}
}

func TestConcurrentConditionalPresetsHaveOneWinner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base, store, refreshed := conditionalPresetFixture(t)
		putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
		putPresetSetting(t, store, settings.ProfileKey, json.RawMessage(`{"autopull_idle_directions":false}`))
		release := make(chan struct{})
		wrapped := &presetCASStore{presetRevisionStore: presetRevisionStore{store}, before: func(_ context.Context, attempt int32) error {
			if attempt <= 2 {
				<-release
			}
			return nil
		}}
		base.SetStore(wrapped)
		before := store.Puts()
		var responses [2]*httptest.ResponseRecorder
		for i := range responses {
			go func() { responses[i] = callConditionalPreset(t, base, http.MethodPost, conditionalTwoChanges) }()
		}
		synctest.Wait()
		atBarrier := wrapped.checks.Load()
		close(release)
		synctest.Wait()
		var successes, conflicts int
		for _, response := range responses {
			switch response.Code {
			case http.StatusOK:
				successes++
			case http.StatusConflict:
				conflict := decodePresetReply[presetConflict](t, response, http.StatusConflict)
				if len(conflict.Conflicts) != 2 {
					t.Fatalf("loser did not observe the complete batch: %+v", conflict)
				}
				conflicts++
			default:
				t.Fatalf("unexpected response: %d %s", response.Code, response.Body)
			}
		}
		if atBarrier != 2 || successes != 1 || conflicts != 1 || store.Puts() != before+1 || refreshed.Load() != 1 {
			t.Fatalf("at barrier=%d successes=%d conflicts=%d writes=%d refreshes=%d", atBarrier, successes, conflicts, store.Puts()-before, refreshed.Load())
		}
	})
}
