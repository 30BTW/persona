//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelProfilesCaptureCurrentConfiguration(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	sealed, err := s.models().SealKey("test-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	l := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "current", Model: "test-current", SmallModel: "test-small",
		SubagentModel: "test-subagent", OpusModel: "test-opus", SonnetModel: "test-sonnet", HaikuModel: "test-haiku",
		FableModel: "test-fable", Effort: "high", BaseURL: "https://example.invalid", Args: []string{"test-argument"}}, KeySealed: sealed}
	putLaunchers(t, s, l)
	for id, binding := range map[string]ModelBinding{
		"assistant":      {Provider: "launcher.current", Model: "test-chat", ConfigDir: models.AssistantConfigDirLegacy},
		"agent.new":      {Provider: "launcher.current", Model: "test-agents"},
		"agent.delegate": {Model: "test-delegate"},
	} {
		if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 3, Binding: binding}); err != nil {
			t.Fatal(err)
		}
	}
	before, puts := profileStoreSnapshot(st.memStore)
	for revision, id := range []string{"performance", "economy"} {
		body := fmt.Sprintf(`{"revision":%d,"name":%q,"capture":true}`, revision, id)
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/"+id, body); r.Code != http.StatusOK {
			t.Fatalf("creating a profile from current settings: %d %s", r.Code, r.Body.String())
		}
	}
	v := profilesOf(t, s)
	if v.Revision != 2 || v.Active != "" || v.Rollback != nil || len(v.Events) != 2 || v.Events[0].Action != "save" ||
		len(v.Profiles) != 2 {
		t.Fatalf("captured profiles: %+v", v)
	}
	for _, p := range v.Profiles {
		if p.Purposes["assistant"].Model != "test-chat" || p.Purposes["assistant"].ConfigDir != "" ||
			p.Purposes["agent.delegate"].Model != "test-delegate" || len(p.Changes) != 0 {
			t.Fatalf("capture differs from the current model-only configuration: %+v", p)
		}
		m := p.Launchers["current"]
		for _, field := range models.LauncherModelFields(&m, &l.ManagedLauncher) {
			if *field.Set == nil || **field.Set != *field.Launcher {
				t.Fatalf("capture lost launcher field %s", field.Name)
			}
		}
		// Core is the main chat's choice and dev the Agents'.
		core, dev := p.Tiers["core"], p.Tiers["dev"]
		if core.Description == "" || dev.Description == "" || len(p.Tiers) != 2 {
			t.Fatalf("captured tiers lack descriptions: %+v", p.Tiers)
		}
		core.Description, dev.Description = "", ""
		// Each answers to its older name too, as a migrated one does (#15010).
		if !core.Equal(models.ModelTier{Launcher: "current", Model: "test-chat", Aliases: []string{"strong"}}) ||
			!dev.Equal(models.ModelTier{Launcher: "current", Model: "test-agents", Aliases: []string{"standard"}}) {
			t.Fatalf("tiers are not the current configuration: %+v", p.Tiers)
		}
	}
	after, n := profileStoreSnapshot(st.memStore)
	delete(after, models.ModelProfilesKey)
	delete(after, models.ModelProfileStateKey)
	if !reflect.DeepEqual(before, after) || n != puts+4 {
		t.Fatal("capturing reset model defaults or changed another setting")
	}
	if f.eventTypes() != "model_profile model_profile" || len(f.managed) != 0 {
		t.Fatal("capturing did not publish catalog changes or pushed launcher settings")
	}
	before, puts = profileStoreSnapshot(st.memStore)
	profilesOf(t, s)
	requireProfileStoreUnchanged(t, st.memStore, before, puts)

	// Capture changes only the selected profile, retaining its existing tier definitions.
	if err := st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 4,
		Binding: ModelBinding{Provider: "launcher.current", Model: "test-later", ConfigDir: models.AssistantConfigDirLegacy}}); err != nil {
		t.Fatal(err)
	}
	customTiers := map[string]models.ModelTier{"custom": {Launcher: "current", Model: "test-custom"}}
	if _, err := s.models().SaveModelProfile(ctx, nil, "performance", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Tiers = customTiers
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := request(s, "PUT", "/api/v1/model-profiles/performance", `{"revision":3,"name":"Captured","capture":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("capture: %d %s", r.Code, r.Body.String())
	}
	v = profilesOf(t, s)
	if v.Profiles[0].Purposes["assistant"].Model != "test-later" ||
		!reflect.DeepEqual(v.Profiles[0].Tiers, customTiers) || v.Profiles[1].Purposes["assistant"].Model != "test-chat" || v.Active != "" {
		t.Fatalf("capture applied or overwrote other profile data: %+v", v)
	}
	if got, err := s.models().ModelRecord(ctx, "assistant"); err != nil || got.Binding.Model != "test-later" || got.Revision != 4 {
		t.Fatalf("capture changed running configuration: %+v %v", got, err)
	}
}

func TestModelProfileCreateCapturesCodexDevUltra(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "codex", Agent: "codex", Source: "zshrc"}}}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{{
			ID: "test-model", Default: true, Efforts: []string{"minimal", "high", "ultra"}, DefaultEffort: "ultra",
		}}}, nil
	})
	record := models.ModelRecord{Revision: 1, Binding: ModelBinding{Provider: "launcher.codex", Model: "test-model"}}
	if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), record); err != nil {
		t.Fatal(err)
	}
	if r := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.codex/models", ""); r.Code != http.StatusOK {
		t.Fatalf("load launcher models: %d %s", r.Code, r.Body.String())
	}
	r := request(s, http.MethodPut, "/api/v1/model-profiles/coding", `{"revision":0,"name":"Coding","capture":true,"pin_resolved":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("create a profile with Codex dev at ultra: %d %s", r.Code, r.Body.String())
	}
	v := profilesOf(t, s)
	dev := v.Profiles[0].Tiers["dev"]
	if dev.Launcher != "codex" || dev.Model != "test-model" || dev.Effort != "ultra" {
		t.Fatalf("captured dev preset: %+v", dev)
	}
	if got, err := s.models().ModelRecord(ctx, "agent.new"); err != nil || got != record || v.Active != "" {
		t.Fatalf("capture changed the live model or active profile: %+v, %v, active %q", got, err, v.Active)
	}
}

func TestModelProfileSaveUsesLauncherEffortVocabulary(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, effort string
		status                 int
	}{
		{"built-in Codex ultra", "codex", "ultra", http.StatusOK},
		{"managed Codex minimal", "custom", "minimal", http.StatusOK},
		{"managed Codex ultra", "custom", "ultra", http.StatusOK},
		{"discovered Codex minimal", "shell-wrapper", "minimal", http.StatusOK},
		{"managed Claude ultra", "claude-wrapper", "ultra", http.StatusBadRequest},
		{"managed Claude minimal", "claude-wrapper", "minimal", http.StatusBadRequest},
		{"unknown Codex-like alias", "codex-unknown", "ultra", http.StatusBadRequest},
		{"arbitrary Codex effort", "custom", "extreme", http.StatusBadRequest},
	} {
		fields := map[string]string{
			"purpose":   `"purposes":{"agent.new":{"provider":"launcher.%s","effort":%q}}`,
			"candidate": `"tiers":{"dev":{"candidates":[{"launcher":"claude","effort":"high"},{"launcher":%q,"effort":%q}]}}`,
		}
		if tc.launcher == "custom" || tc.launcher == "claude-wrapper" {
			fields["override"] = `"launchers":{%q:{"effort":%q}}`
		}
		for field, format := range fields {
			t.Run(tc.name+"/"+field, func(t *testing.T) {
				s, f, _ := modelService(t)
				f.zshrc = map[string][]proto.Launcher{"server": {{Name: "shell-wrapper", Agent: "codex", Source: "zshrc"}}}
				putLaunchers(t, s,
					models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "custom", Agent: "codex"}},
					models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "claude-wrapper", Agent: "claude"}},
				)
				body := `{"revision":0,"name":"Coding",` + fmt.Sprintf(format, tc.launcher, tc.effort) + `}`
				res := request(s, http.MethodPut, "/api/v1/model-profiles/coding", body)
				if res.Code != tc.status {
					t.Fatalf("save: got %d, want %d: %s", res.Code, tc.status, res.Body.String())
				}
				if tc.status == http.StatusBadRequest {
					if !strings.Contains(res.Body.String(), tc.effort) {
						t.Fatalf("expected effort validation error: %s", res.Body.String())
					}
					return
				}
				p := profilesOf(t, s).Profiles[0]
				var effort string
				switch field {
				case "purpose":
					effort = p.Purposes["agent.new"].Effort
				case "candidate":
					effort = p.Tiers["dev"].List()[1].Effort
				case "override":
					effort = *p.Launchers[tc.launcher].Effort
				}
				if effort != tc.effort {
					t.Fatalf("saved effort = %q, want %q", effort, tc.effort)
				}
			})
		}
	}
}

func TestModelProfileSwitchRollbackPreservesSecretsAndNewConversationProfile(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	sealed, err := s.models().SealKey("test-key")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := s.models().SealKey("X-Test: test-header-secret")
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.models().SealKey("TEST_SECRET=test-env-secret")
	if err != nil {
		t.Fatal(err)
	}
	l := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://example.invalid", Model: "test-original",
		SmallModel: "test-small", Effort: "low", Auth: "bearer", Args: []string{"test-argument"}, Proxy: "http://proxy.invalid",
		TimeoutMS: 123, MaxContext: 456, CompactWindow: 789, SubagentForce: true, Source: "test-source",
		CustomModel: "test-custom", CustomModelName: "Custom", CustomModelDescription: "Description",
		Models: []proto.ProviderModel{{ID: "test-original"}}}, KeySealed: sealed, HeadersSealed: headers, EnvSealed: env,
		Preset: "test-preset", DisplayName: "Current gateway", Created: time.Now().UTC()}
	putLaunchers(t, s, l)
	original := models.ModelRecord{Revision: 7, Binding: ModelBinding{Provider: "launcher.gw", Model: "test-chat", ConfigDir: models.AssistantConfigDirLegacy}}
	if err := st.PutSetting(ctx, models.ModelRecordKey("assistant"), original); err != nil {
		t.Fatal(err)
	}
	storeProfiles(t, st, models.ModelProfile{ID: "economy", Name: "Economy", Purposes: map[string]ModelBinding{"assistant": {Model: "test-selected"}},
		Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("test-economy"), SmallModel: models.ProfileValue(""), Effort: models.ProfileValue("high")}}})
	// Make the assistant's inherited provider match the existing explicit binding.
	setSettings(t, s, func(p *Settings) { p.Launcher = "gw" })
	by := models.ProfileActor{Kind: "device", Name: "Test device"}
	sw, err := s.models().ApplyModelProfile(ctx, "economy", by)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sw.Changed, []string{"assistant", "gw.model", "gw.small_model", "gw.effort"}) {
		t.Fatalf("changes: %+v", sw)
	}
	r, err := s.models().ModelRecord(ctx, "assistant")
	if err != nil || r.Revision != 8 || r.Binding != (ModelBinding{Provider: "launcher.gw", Model: "test-selected", ConfigDir: models.AssistantConfigDirLegacy}) {
		t.Fatalf("switch did not migrate legacy model-only binding or lost the new conversations' profile: %+v %v", r, err)
	}
	got := s.models().StoredLaunchers(ctx)[0]
	want := l
	want.Model, want.SmallModel, want.Effort, want.Updated = "test-economy", "", "high", got.Updated
	if !reflect.DeepEqual(got, want) {
		t.Fatal("switch changed credentials or non-model launcher fields")
	}
	state, err := s.models().ReadModelProfileState(ctx)
	if err != nil || state.Previous.Purposes["assistant"] != original.Binding || len(state.Events) != 1 || state.By != by {
		t.Fatalf("switch did not save history and rollback: %+v %v", state, err)
	}
	if f.eventTypes() != "model_profile" || len(f.managed["server"]) != 1 {
		t.Fatalf("switch was not published: %s", f.eventTypes())
	}

	// Repeating the same switch must preserve the rollback, cached context and preferences.
	before, puts := profileStoreSnapshot(st.memStore)
	cached := &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}
	s.live.snap, s.live.at, s.prefs.at = cached, time.Now(), time.Now()
	cacheAt, prefsAt := s.live.at, s.prefs.at
	f.mu.Lock()
	calls := len(f.calls)
	f.mu.Unlock()
	if sw, err := s.models().ApplyModelProfile(ctx, "economy", by); err != nil || len(sw.Changed) != 0 {
		t.Fatalf("repeat switch: %+v %v", sw, err)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	if s.live.snap != cached || s.live.at != cacheAt || s.prefs.at != prefsAt || f.eventTypes() != "model_profile" {
		t.Fatal("no-op switch invalidated caches or broadcast an event")
	}
	f.mu.Lock()
	for _, call := range f.calls[calls:] {
		if call.Method == assistantwire.DeviceLaunchersManaged || call.Method == assistantwire.DeviceLaunchersModelCheck {
			f.mu.Unlock()
			t.Fatal("no-op switch pushed or checked launcher models")
		}
	}
	f.mu.Unlock()

	// The new conversations' profile and credentials edited after the switch must survive rollback and redo.
	r.Binding.ConfigDir = ""
	if err := st.PutSetting(ctx, models.ModelRecordKey("assistant"), r); err != nil {
		t.Fatal(err)
	}
	rotated, err := s.models().SealKey("rotated-test-key")
	if err != nil {
		t.Fatal(err)
	}
	got.KeySealed, got.Proxy, got.DisplayName = rotated, "http://later-proxy.invalid", "Later display name"
	putLaunchers(t, s, got)
	for _, redo := range []bool{false, true} {
		if _, err := s.models().RollbackModelProfile(ctx, by); err != nil {
			t.Fatal(err)
		}
		r, err = s.models().ModelRecord(ctx, "assistant")
		if err != nil || r.Binding.ConfigDir != "" {
			t.Fatalf("rollback restored an obsolete profile for new conversations: %+v %v", r, err)
		}
		wantBinding, wantModel := original.Binding, l.Model
		wantBinding.ConfigDir = ""
		if redo {
			wantBinding, wantModel = ModelBinding{Provider: "launcher.gw", Model: "test-selected"}, "test-economy"
		}
		if r.Binding != wantBinding {
			t.Fatalf("rollback/redo binding: %+v", r.Binding)
		}
		rolled := s.models().StoredLaunchers(ctx)[0]
		if rolled.Model != wantModel || rolled.KeySealed != rotated || rolled.HeadersSealed != headers || rolled.EnvSealed != env ||
			rolled.Proxy != "http://later-proxy.invalid" || rolled.DisplayName != "Later display name" {
			t.Fatal("rollback lost current credentials or non-model fields")
		}
	}
	view := profilesOf(t, s)
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{sealed, rotated, headers, env, "rotated-test-key", "test-header-secret", "test-env-secret", "key_sealed", "headers_sealed", "env_sealed", "base_url", "test-argument", "test-preset"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("profile response contains credentials or non-model data: %q", secret)
		}
	}
	if view.Active != "economy" || len(view.Events) != 3 || view.Events[0].Action != "rollback" {
		t.Fatalf("rollback/redo history: %+v", view)
	}
}

func TestModelProfilesInheritedOverridesAndValidation(t *testing.T) {
	for _, tt := range []struct {
		name      string
		b         ModelBinding
		want      ModelBinding
		api       string
		wantError bool
	}{
		{"inherited model", ModelBinding{Model: "test-selected"}, ModelBinding{Provider: "legacy.triage", Model: "test-selected"}, "responses", false},
		{"inherited effort", ModelBinding{Effort: "high"}, ModelBinding{Effort: "high"}, "responses", false},
		{"messages effort", ModelBinding{Effort: "high"}, ModelBinding{Effort: "high"}, "messages", false},
		{"chat effort", ModelBinding{Effort: "high"}, ModelBinding{Effort: "high"}, "chat", false},
		{"missing provider", ModelBinding{Provider: "launcher.missing", Model: "test-selected"}, ModelBinding{}, "responses", true},
		{"bad effort", ModelBinding{Effort: "invalid"}, ModelBinding{}, "responses", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, st := modelService(t)
			ctx := context.Background()
			f.hello.Models.AI = ai.Config{API: tt.api, BaseURL: "https://example.invalid", APIKey: "test-key", Model: "test-original"}
			storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]ModelBinding{"inbox.triage": tt.b}})
			before, puts := profileStoreSnapshot(st.memStore)
			_, err := s.models().ApplyModelProfile(ctx, "selected", models.ProfileActor{Kind: "hub"})
			if (err != nil) != tt.wantError {
				t.Fatalf("switch error: %v", err)
			}
			if tt.wantError {
				requireProfileStoreUnchanged(t, st.memStore, before, puts)
				if f.eventTypes() != "" {
					t.Fatal("failed validation broadcast an event")
				}
			} else if r, err := s.models().ModelRecord(ctx, "inbox.triage"); err != nil || r.Binding != tt.want {
				t.Fatalf("binding = %+v, want %+v (err=%v)", r, tt.want, err)
			}
		})
	}
}

// profileFailureStore fails one read or the entire atomic batch, without bypassing memStore's atomic behavior.
type profileFailureStore struct {
	*memStore
	readKey    string
	writeError error
	readError  error
	batches    int
}

func (st *profileFailureStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == st.readKey {
		return false, st.readError
	}
	return st.memStore.Setting(ctx, key, out)
}

func (st *profileFailureStore) PutSettings(ctx context.Context, values map[string]any) error {
	st.batches++
	if st.writeError != nil {
		return st.writeError
	}
	return st.memStore.PutSettings(ctx, values)
}

// Embedding only Store deliberately hides PutSettings, like a store without transaction support.
type nonAtomicProfileStore struct{ Store }

func TestModelProfilesFailuresAreAtomicAndPropagated(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		operation string
		failures  []string
	}{
		{"view", []string{models.ModelProfilesKey, models.ModelProfileStateKey, models.LaunchersManagedKey, models.ModelRecordKey("assistant")}},
		{"capture", []string{models.LaunchersManagedKey, models.ModelRecordKey("assistant")}},
		{"switch", []string{models.ModelProfilesKey, models.ModelProfileStateKey, models.LaunchersManagedKey, models.ModelRecordKey("assistant"), "write", "non-atomic"}},
		{"rollback", []string{models.ModelProfileStateKey, models.LaunchersManagedKey, models.ModelRecordKey("assistant"), "write", "non-atomic"}},
		{"save", []string{models.ModelProfilesKey, models.ModelProfileStateKey, models.LaunchersManagedKey, "write", "non-atomic"}},
		{"delete", []string{models.ModelProfilesKey, models.ModelProfileStateKey, "write", "non-atomic"}},
		{"deactivate", []string{models.ModelProfileStateKey, "write", "non-atomic"}},
		{"clear", []string{models.ModelProfilesKey, models.ModelProfileStateKey, "write", "non-atomic"}},
	} {
		for _, failure := range tc.failures {
			t.Run(tc.operation+"/"+failure, func(t *testing.T) {
				s, f, st := modelService(t)
				f.hello.Models.AI = ai.Config{API: "responses", BaseURL: "https://example.invalid", APIKey: "test-key", Model: "test-original"}
				putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "test-original"}})
				storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]ModelBinding{"assistant": {Model: "test-selected"}},
					Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("test-selected")}}})
				if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "selected", Previous: &models.ModelProfileImage{Profile: "before",
					Purposes: map[string]ModelBinding{"assistant": {Model: "test-before"}}, Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("test-before")}}}}); err != nil {
					t.Fatal(err)
				}
				failed := errors.New("test database failure")
				failing := &profileFailureStore{memStore: st.memStore, readError: failed}
				s.setStore(func() Store { return failing })
				switch failure {
				case "write":
					failing.writeError = failed
				case "non-atomic":
					s.setStore(func() Store { return nonAtomicProfileStore{Store: failing} })
				default:
					failing.readKey = failure
				}
				before, puts := profileStoreSnapshot(st.memStore)
				cached := &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}
				s.live.snap = cached
				var err error
				switch tc.operation {
				case "view":
					_, err = s.models().ModelProfilesView(ctx)
				case "capture":
					_, _, _, err = s.models().CaptureModels(ctx)
				case "switch":
					_, err = s.models().ApplyModelProfile(ctx, "selected", models.ProfileActor{})
				case "rollback":
					_, err = s.models().RollbackModelProfile(ctx, models.ProfileActor{})
				case "save":
					_, err = s.models().SaveModelProfile(ctx, nil, "selected", models.ProfileActor{}, func(p *models.ModelProfile, _ bool) error { p.Name = "Edited"; return nil })
				case "delete":
					err = s.models().DeleteModelProfile(ctx, nil, "selected", models.ProfileActor{})
				case "deactivate":
					err = s.models().DeactivateModelProfile(ctx, models.ProfileActor{})
				case "clear":
					err = s.models().ClearModelProfiles(ctx, nil, models.ProfileActor{})
				}
				want := failed
				if failure == "non-atomic" {
					want = models.ErrModelProfileAtomicStore
				}
				if !errors.Is(err, want) {
					t.Fatalf("failure not propagated: %v, want %v", err, want)
				}
				requireProfileStoreUnchanged(t, st.memStore, before, puts)
				if s.live.snap != cached || f.eventTypes() != "" || len(f.managed) != 0 {
					t.Fatal("failed operation invalidated the cache or pushed configuration")
				}
			})
		}
	}
}

func TestModelProfileMissingLauncherRejectedBeforeTransaction(t *testing.T) {
	for _, scope := range []string{"launcher fields", "purpose provider"} {
		for _, rollback := range []bool{false, true} {
			t.Run(scope+"/"+map[bool]string{false: "switch", true: "rollback"}[rollback], func(t *testing.T) {
				s, f, st := modelService(t)
				ctx := context.Background()
				purposes := map[string]ModelBinding{"assistant": {Model: "test-before"}}
				launchers := map[string]models.LauncherModels{"missing": {Model: models.ProfileValue("test-model")}}
				if scope == "purpose provider" {
					purposes["assistant"] = ModelBinding{Provider: "launcher.missing", Model: "test-before"}
					launchers = nil
				}
				storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: purposes, Launchers: launchers})
				if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "selected", Previous: &models.ModelProfileImage{
					Profile: "before", Purposes: purposes, Launchers: launchers}}); err != nil {
					t.Fatal(err)
				}
				fs := &profileFailureStore{memStore: st.memStore}
				s.setStore(func() Store { return fs })
				before, puts := profileStoreSnapshot(st.memStore)
				var err error
				if rollback {
					_, err = s.models().RollbackModelProfile(ctx, models.ProfileActor{})
				} else {
					_, err = s.models().ApplyModelProfile(ctx, "selected", models.ProfileActor{})
				}
				if err == nil || fs.batches != 0 {
					t.Fatalf("missing launcher was not rejected before writing: %v, batches %d", err, fs.batches)
				}
				requireProfileStoreUnchanged(t, st.memStore, before, puts)
				if f.eventTypes() != "" {
					t.Fatal("failed operation broadcast")
				}
			})
		}
	}
}

func TestModelProfilesRoutesRolesRevisionsAndLocales(t *testing.T) {
	s, _, st := modelService(t)
	for _, path := range []string{"GET /api/v1/model-profiles", "PUT /api/v1/model-profiles/{id}", "DELETE /api/v1/model-profiles/{id}",
		"DELETE /api/v1/model-profiles", "POST /api/v1/model-profiles/{id}/apply",
		"POST /api/v1/model-profiles/rollback", "POST /api/v1/model-profiles/deactivate"} {
		if !slices.Contains(s.Routes(), path) {
			t.Fatalf("unregistered route: %s", path)
		}
	}
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{"PUT", "/api/v1/model-profiles/custom", `{"name":"Custom"}`, 400},
		{"PUT", "/api/v1/model-profiles/custom", `{"revision":1,"name":"Custom"}`, 409},
		{"PUT", "/api/v1/model-profiles/custom", `{"revision":0,"name":"Custom","api_key":"secret"}`, 400},
		{"PUT", "/api/v1/model-profiles/rollback", `{"revision":0,"name":"Invalid"}`, 400},
		{"POST", "/api/v1/model-profiles/missing/apply", "", 404},
		{"POST", "/api/v1/model-profiles/rollback", "", 409},
		{"DELETE", "/api/v1/model-profiles?revision=invalid", "", 400},
		{"DELETE", "/api/v1/model-profiles?revision=-1", "", 400},
	} {
		before, puts := profileStoreSnapshot(st.memStore)
		r := request(s, tt.method, tt.path, tt.body)
		if r.Code != tt.status {
			t.Fatalf("%s %s: %d %s", tt.method, tt.path, r.Code, r.Body.String())
		}
		requireProfileStoreUnchanged(t, st.memStore, before, puts)
	}
	for _, lang := range i18n.Langs {
		for _, route := range []struct{ method, path string }{
			{"PUT", "/api/v1/model-profiles/performance"},
			{"DELETE", "/api/v1/model-profiles/performance"},
			{"DELETE", "/api/v1/model-profiles"},
			{"POST", "/api/v1/model-profiles/performance/apply"},
			{"POST", "/api/v1/model-profiles/deactivate"},
		} {
			res, err := serveHTTP(context.Background(), s, assistantwire.HTTPRequest{Method: route.method, Path: route.path,
				Header: map[string][]string{RoleHeader: {"answer"}, "Accept-Language": {string(lang)}},
				Body:   json.RawMessage(`{"revision":1,"name":"Edited"}`)}, s.lang)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != http.StatusForbidden || !strings.Contains(string(res.Body), i18n.T(lang, "assistant-model_profiles.err_role")) {
				t.Fatalf("role or locale %s: %d %s", lang, res.Status, res.Body)
			}
		}
	}
	if r := request(s, "PUT", "/api/v1/model-profiles/custom", `{"revision":0,"name":"Custom","purposes":{"agent.new":{"model":"test-inherited"}}}`); r.Code != 200 {
		t.Fatalf("saving inherited model-only override: %d %s", r.Code, r.Body.String())
	}
	if r := request(s, "DELETE", "/api/v1/model-profiles/custom?revision=0", ""); r.Code != 409 {
		t.Fatalf("stale delete: %d %s", r.Code, r.Body.String())
	}
	if r := request(s, "DELETE", "/api/v1/model-profiles/custom?revision=1", ""); r.Code != 200 {
		t.Fatalf("delete: %d %s", r.Code, r.Body.String())
	}
}

func TestUnconfiguredModelProfileFailureDoesNotWrite(t *testing.T) {
	s, _, st := modelService(t)
	before, puts := profileStoreSnapshot(st.memStore)
	if _, err := s.models().ApplyModelProfile(context.Background(), "missing", models.ProfileActor{}); !errors.Is(err, models.ErrModelProfileNotFound) {
		t.Fatal(err)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	if _, err := s.models().SaveModelProfile(context.Background(), nil, "bad", models.ProfileActor{}, func(p *models.ModelProfile, _ bool) error { return nil }); err == nil {
		t.Fatal("invalid profile was accepted")
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
}

func TestModelProfileAtomicMemoryStoreAndDownStore(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	if err := st.PutSetting(ctx, "original", "before"); err != nil {
		t.Fatal(err)
	}
	before, puts := profileStoreSnapshot(st)
	if err := st.PutSettings(ctx, map[string]any{"original": "after", "invalid": make(chan int)}); err == nil {
		t.Fatal("invalid JSON value was accepted")
	}
	requireProfileStoreUnchanged(t, st, before, puts)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.PutSettings(cancelled, map[string]any{"original": "after"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	requireProfileStoreUnchanged(t, st, before, puts)
	down := &downStore{memStore: st}
	down.failing(true)
	if err := down.PutSettings(ctx, map[string]any{"original": "after"}); err == nil {
		t.Fatal("downStore bypassed atomic failure")
	}
	requireProfileStoreUnchanged(t, st, before, puts)
	down.failing(false)
	if err := down.PutSettings(ctx, map[string]any{"original": "after", "second": true}); err != nil {
		t.Fatal(err)
	}
	if values, n := profileStoreSnapshot(st); len(values) != 2 || n != puts+2 {
		t.Fatal("atomic batch was not committed")
	}
}

func TestModelProfileRollbackNoOpPreservesPreviousAndCaches(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	binding := ModelBinding{Model: "test-current", ConfigDir: models.AssistantConfigDirLegacy}
	if err := st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 4, Binding: binding}); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "test-current"}})
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "selected", Previous: &models.ModelProfileImage{
		Profile: "selected", Purposes: map[string]ModelBinding{"assistant": {Model: "test-current"}},
		Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("test-current")}}}}); err != nil {
		t.Fatal(err)
	}
	cached := &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}
	s.live.snap, s.live.at, s.prefs.at = cached, time.Now(), time.Now()
	cacheAt, prefsAt := s.live.at, s.prefs.at
	before, puts := profileStoreSnapshot(st.memStore)
	if sw, err := s.models().RollbackModelProfile(ctx, models.ProfileActor{}); err != nil || len(sw.Changed) != 0 {
		t.Fatalf("no-op rollback: %+v %v", sw, err)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	if s.live.snap != cached || s.live.at != cacheAt || s.prefs.at != prefsAt || f.eventTypes() != "" || len(f.managed) != 0 {
		t.Fatal("no-op rollback invalidated caches or pushed an event")
	}
}

func TestModelProfileCaptureDirectAPIAndUnrelatedLaunchers(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Kind: "api", Name: "direct", Model: "test-direct", BaseURL: "https://example.invalid", Effort: "high"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "unused", Model: "test-unused"}})
	if err := s.models().SaveModel(ctx, "kb", models.ModelRecord{Binding: ModelBinding{Provider: "launcher.direct"}}); err != nil {
		t.Fatal(err)
	}
	_, launchers, _, err := s.models().CaptureModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(launchers) != 1 || launchers["direct"].Model == nil || *launchers["direct"].Model != "test-direct" ||
		launchers["direct"].Effort != nil || launchers["direct"].SmallModel != nil {
		t.Fatalf("capture included unsupported API or unrelated launcher fields: %+v", launchers)
	}
}

func TestModelProfileCaptureDoesNotTurnMissingAliasesIntoClears(t *testing.T) {
	s, _, store := modelService(t)
	ctx := t.Context()
	launcher := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "work", Model: "vendor/main", SonnetModel: "vendor/standard"}}
	putLaunchers(t, s, launcher)
	if err := s.models().SaveModel(ctx, "agent.new", models.ModelRecord{Binding: ModelBinding{Provider: "launcher.work"}}); err != nil {
		t.Fatal(err)
	}
	_, launchers, _, err := s.models().CaptureModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	modelList := launchers["work"]
	if modelList.SonnetModel == nil || *modelList.SonnetModel != "vendor/standard" || modelList.OpusModel != nil ||
		modelList.HaikuModel != nil || modelList.FableModel != nil || modelList.SubagentModel != nil {
		t.Fatal("capture did not distinguish configured aliases from missing aliases")
	}
	storeProfiles(t, store, models.ModelProfile{ID: "captured", Name: "Captured", Launchers: launchers})
	launcher.OpusModel = "vendor/strong"
	launcher.HaikuModel = "vendor/fast"
	launcher.FableModel = "vendor/fable"
	launcher.SubagentModel = "vendor/helper"
	putLaunchers(t, s, launcher)
	if _, err := s.models().ApplyModelProfile(ctx, "captured", models.ProfileActor{Kind: "hub"}); err != nil {
		t.Fatal(err)
	}
	got := s.models().StoredLaunchers(ctx)[0]
	if got.SonnetModel != "vendor/standard" || got.OpusModel != "vendor/strong" || got.HaikuModel != "vendor/fast" ||
		got.FableModel != "vendor/fable" || got.SubagentModel != "vendor/helper" {
		t.Fatalf("profile switch erased aliases set after capture: %+v", got)
	}
}

func TestModelProfileSwitchAllowsMessagesEffort(t *testing.T) {
	for _, tc := range []struct{ name, api, effort string }{
		{name: "messages", api: "messages", effort: "low"},
		{name: "legacy empty protocol", api: "", effort: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, st := modelService(t)
			key, err := s.models().SealKey("test-key")
			if err != nil {
				t.Fatal(err)
			}
			putLaunchers(t, s, models.StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{Kind: "api", Name: "direct", API: tc.api, Model: "test-direct", BaseURL: "https://example.invalid"},
				KeySealed:       key,
			})
			storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]ModelBinding{
				"inbox.triage": {Provider: "launcher.direct", Effort: tc.effort},
			}})
			if _, err := s.models().ApplyModelProfile(context.Background(), "selected", models.ProfileActor{}); err != nil {
				t.Fatalf("switch Messages profile: %v", err)
			}
			b, err := s.models().ResolveModel(context.Background(), "inbox.triage")
			if err != nil || b.Provider != "launcher.direct" || b.Effort != tc.effort {
				t.Fatalf("profile effort did not survive: %+v, %v", b, err)
			}
		})
	}
}

func TestModelProfileUnrelatedDefaultsStayIntact(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.hello.Models.AI = ai.Config{API: "responses", BaseURL: "https://example.invalid", APIKey: "test-key", Model: "test-default"}
	for id, b := range map[string]ModelBinding{
		"assistant":      {Provider: "launcher.claude", Model: "test-current-sol", ConfigDir: models.AssistantConfigDirLegacy},
		"agent.new":      {Provider: "launcher.claude", Model: "test-new-sol"},
		"agent.delegate": {Model: "test-delegate"},
	} {
		if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 9, Binding: b}); err != nil {
			t.Fatal(err)
		}
	}
	storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]ModelBinding{"kb": {Model: "test-kb"}}})
	before, _ := profileStoreSnapshot(st.memStore)
	for _, rollback := range []bool{false, true} {
		var err error
		if rollback {
			_, err = s.models().RollbackModelProfile(ctx, models.ProfileActor{})
		} else {
			_, err = s.models().ApplyModelProfile(ctx, "selected", models.ProfileActor{})
		}
		if err != nil {
			t.Fatal(err)
		}
		after, _ := profileStoreSnapshot(st.memStore)
		for _, id := range []string{"assistant", "agent.new", "agent.delegate"} {
			if string(before[models.ModelRecordKey(id)]) != string(after[models.ModelRecordKey(id)]) {
				t.Fatalf("partial profile reset %s's default", id)
			}
		}
	}
}

func TestModelProfileCannotClearTriageWhilePluginsNeedIt(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.needTriage = []string{"Test inbox plugin"}
	if err := st.PutSetting(ctx, models.ModelRecordKey("inbox.triage"), models.ModelRecord{Binding: ModelBinding{Provider: "launcher.current", Model: "test-current"}}); err != nil {
		t.Fatal(err)
	}
	storeProfiles(t, st, models.ModelProfile{ID: "selected", Name: "Selected", Purposes: map[string]ModelBinding{"inbox.triage": {}}})
	before, puts := profileStoreSnapshot(st.memStore)
	if _, err := s.models().ApplyModelProfile(ctx, "selected", models.ProfileActor{}); err == nil || !strings.Contains(err.Error(), "Test inbox plugin") {
		t.Fatalf("triage safety check was bypassed: %v", err)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
}

// recordReadStore counts the reads of each category's record (modelRecordKey) on top of a downStore.
type recordReadStore struct {
	*downStore
	mu    sync.Mutex
	reads map[string]int // category id -> reads
}

func (st *recordReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if i := slices.IndexFunc(models.ModelCategoryIDs, func(id string) bool { return models.ModelRecordKey(id) == key }); i >= 0 {
		st.mu.Lock()
		st.reads[models.ModelCategoryIDs[i]]++
		st.mu.Unlock()
	}
	return st.downStore.Setting(ctx, key, out)
}

// takeReads is the reads counted since the last call, by category id.
func (st *recordReadStore) takeReads() map[string]int {
	st.mu.Lock()
	defer st.mu.Unlock()
	reads := st.reads
	st.reads = map[string]int{}
	return reads
}

// countRecordReads makes s read its settings through a recordReadStore on st.
func countRecordReads(s *Service, st *downStore) *recordReadStore {
	counter := &recordReadStore{downStore: st, reads: map[string]int{}}
	s.setStore(func() Store { return counter })
	return counter
}

// storeManyProfiles stores a record for every category and n profiles that each name every category: the even ones
// as the records are (the main chat's profile for new conversations aside), the odd ones with other kb and
// agent.delegate choices. It returns the Changes each profile's view shows.
func storeManyProfiles(tb testing.TB, st *downStore, n int) [][]string {
	tb.Helper()
	ctx := context.Background()
	records := map[string]ModelBinding{
		"assistant":      {Provider: "launcher.current", Model: "test-chat", ConfigDir: models.AssistantConfigDirLegacy},
		"agent.new":      {Provider: "launcher.current", Model: "test-agents"},
		"kb":             {Model: "test-kb"},
		"inbox.triage":   {Effort: "high"},
		"agent.delegate": {Model: "test-delegate"},
		"translate":      {Model: "test-translation"},
	}
	for id, b := range records {
		if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 2, Binding: b}); err != nil {
			tb.Fatal(err)
		}
	}
	profiles, want := make([]models.ModelProfile, n), make([][]string, n)
	for i := range profiles {
		purposes := maps.Clone(records)
		purposes["assistant"] = ModelBinding{Provider: "launcher.current", Model: "test-chat"}
		want[i] = []string{}
		if i%2 == 1 {
			purposes["kb"], purposes["agent.delegate"] = ModelBinding{Model: "test-kb-other"}, ModelBinding{}
			want[i] = []string{"kb", "agent.delegate"}
		}
		profiles[i] = models.ModelProfile{ID: fmt.Sprintf("profile-%d", i), Name: fmt.Sprintf("Profile %d", i), Purposes: purposes}
	}
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Revision: 1, Profiles: profiles}); err != nil {
		tb.Fatal(err)
	}
	return want
}

// The view compares every profile with the configuration, but reads each category's record once, not once per
// profile (P x 5 point reads under models.mu before).
func TestModelProfilesViewReadsEachRecordOnce(t *testing.T) {
	for _, n := range []int{2, 4, 8} {
		t.Run(fmt.Sprintf("%d profiles", n), func(t *testing.T) {
			s, _, st := modelService(t)
			want := storeManyProfiles(t, st, n)
			counter := countRecordReads(s, st)
			v := profilesOf(t, s)
			if reads := counter.takeReads(); len(reads) != len(models.ModelCategoryIDs) || slices.ContainsFunc(models.ModelCategoryIDs, func(id string) bool { return reads[id] != 1 }) {
				t.Fatalf("record reads = %v, want each of %v once", reads, models.ModelCategoryIDs)
			}
			if len(v.Profiles) != n {
				t.Fatalf("profiles = %d, want %d", len(v.Profiles), n)
			}
			for i, p := range v.Profiles {
				if !reflect.DeepEqual(p.Changes, want[i]) {
					t.Fatalf("%s changes = %v, want %v", p.ID, p.Changes, want[i])
				}
			}
		})
	}

	// A category no profile names is not read.
	s, _, st := modelService(t)
	storeProfiles(t, st, models.ModelProfile{ID: "one", Name: "One", Purposes: map[string]ModelBinding{"kb": {Model: "test-kb"}}},
		models.ModelProfile{ID: "two", Name: "Two", Purposes: map[string]ModelBinding{"kb": {}, "assistant": {Model: "test-chat"}}})
	counter := countRecordReads(s, st)
	v := profilesOf(t, s)
	if reads := counter.takeReads(); !maps.Equal(reads, map[string]int{"assistant": 1, "kb": 1}) {
		t.Fatalf("record reads = %v, want assistant and kb once", reads)
	}
	if !reflect.DeepEqual(v.Profiles[0].Changes, []string{"kb"}) || !reflect.DeepEqual(v.Profiles[1].Changes, []string{"assistant"}) {
		t.Fatalf("changes = %v, %v", v.Profiles[0].Changes, v.Profiles[1].Changes)
	}

	// An explicit capture reads every record once (inbox.triage twice more for the delegation and translation defaults).
	s, _, st = modelService(t)
	counter = countRecordReads(s, st)
	capture := map[string]int{"assistant": 1, "agent.new": 1, "kb": 1, "inbox.triage": 3, "agent.delegate": 1, "translate": 1}
	if _, _, _, err := s.models().CaptureModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads := counter.takeReads(); !maps.Equal(reads, capture) {
		t.Fatalf("capture record reads = %v, want %v", reads, capture)
	}
	if v := profilesOf(t, s); len(v.Profiles) != 0 {
		t.Fatalf("unconfigured view: %+v", v.Profiles)
	}
	if reads := counter.takeReads(); len(reads) != 0 {
		t.Fatalf("empty profile view read live model records: %v", reads)
	}
}

// BenchmarkModelProfilesView is GET /api/v1/model-profiles' view on memStore with P stored profiles that each name
// every category; record-reads/op is the category record reads it makes.
func BenchmarkModelProfilesView(b *testing.B) {
	for _, n := range []int{2, 4, 8} {
		b.Run(fmt.Sprintf("profiles=%d", n), func(b *testing.B) {
			st := &downStore{memStore: &memStore{}}
			storeManyProfiles(b, st, n)
			s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
			counter := countRecordReads(s, st)
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := s.models().ModelProfilesView(ctx); err != nil {
					b.Fatal(err)
				}
			}
			reads := 0
			for _, r := range counter.takeReads() {
				reads += r
			}
			b.ReportMetric(float64(reads)/float64(b.N), "record-reads/op")
		})
	}
}

func TestModelProfileRoundTripRollbackPreservesPreSwitchConfig(t *testing.T) {
	t.Run("identical stale templates A->B->A step-by-step rollback", func(t *testing.T) {
		s, _, st := modelService(t)
		ctx := context.Background()
		key, err := s.models().SealKey("test-key")
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s, models.StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw", API: "messages", Model: "test-default", BaseURL: "https://example.invalid"},
			KeySealed:       key,
		})
		// Store legacy templates with explicit empty bindings, as installed hubs did in #14060.
		purposes, launchers, tiers, err := s.models().CaptureModels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		storeProfiles(t, st, models.ModelProfile{ID: "performance", Name: "Performance", Purposes: purposes, Launchers: launchers, Tiers: tiers},
			models.ModelProfile{ID: "economy", Name: "Economy", Purposes: purposes, Launchers: launchers, Tiers: tiers})
		if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "performance"}); err != nil {
			t.Fatal(err)
		}
		// User customizes five live categories without updating the stale templates.
		live0 := map[string]ModelBinding{
			"assistant":      {Provider: "launcher.gw", Model: "live-chat"},
			"agent.new":      {Provider: "launcher.gw", Model: "live-agents"},
			"kb":             {Provider: "launcher.gw", Model: "live-kb"},
			"inbox.triage":   {Provider: "launcher.gw", Model: "live-triage", Effort: "off"},
			"agent.delegate": {Provider: "launcher.gw", Model: "live-delegate"},
		}
		for id, b := range live0 {
			if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 3, Binding: b}); err != nil {
				t.Fatal(err)
			}
		}

		// Quick round-trip switch: performance -> economy -> performance overwrites all 5 purposes with empty bindings.
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/economy/apply", ""); r.Code != http.StatusOK {
			t.Fatalf("apply economy: %d %s", r.Code, r.Body.String())
		}
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/performance/apply", ""); r.Code != http.StatusOK {
			t.Fatalf("apply performance: %d %s", r.Code, r.Body.String())
		}
		for id := range live0 {
			if got, err := s.models().ModelRecord(ctx, id); err != nil || got.Binding != (ModelBinding{}) {
				t.Fatalf("expected stale template to clear %s, got %+v (%v)", id, got, err)
			}
		}

		v := profilesOf(t, s)
		if v.Active != "performance" || len(v.Rollbacks) != 2 || v.Rollback == nil {
			t.Fatalf("expected 2 rollback points after A->B->A: %+v", v)
		}
		if v.Rollbacks[0].To != "economy" || len(v.Rollbacks[0].Changes) != 0 ||
			v.Rollbacks[1].To != "performance" || !slices.Equal(v.Rollbacks[1].Changes, []string{"agent.delegate", "agent.new", "assistant", "inbox.triage", "kb"}) {
			t.Fatalf("unexpected rollback previews: %+v", v.Rollbacks)
		}

		// Step-by-step rollback through the existing body-less endpoint restores economy, then original live0.
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", ""); r.Code != http.StatusOK {
			t.Fatalf("first rollback: %d %s", r.Code, r.Body.String())
		}
		v = profilesOf(t, s)
		if v.Active != "economy" || len(v.Rollbacks) != 1 || v.Rollback == nil || v.Rollback.To != "performance" || len(v.Rollback.Changes) != 5 {
			t.Fatalf("after first rollback: %+v", v)
		}
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", ""); r.Code != http.StatusOK {
			t.Fatalf("second rollback: %d %s", r.Code, r.Body.String())
		}
		v = profilesOf(t, s)
		if v.Active != "performance" || v.Rollback == nil || !v.Rollback.Redo {
			t.Fatalf("after second rollback: %+v", v)
		}
		for id, want := range live0 {
			if got, err := s.models().ModelRecord(ctx, id); err != nil || got.Binding != want {
				t.Fatalf("pre-switch %s not restored: got %+v, want %+v (%v)", id, got, want, err)
			}
		}
	})

	t.Run("distinct templates direct jump composes purposes and launcher fields", func(t *testing.T) {
		s, _, st := modelService(t)
		ctx := context.Background()
		key, err := s.models().SealKey("test-key")
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s, models.StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw", API: "messages", Model: "live-gw", SmallModel: "live-small", BaseURL: "https://example.invalid"},
			KeySealed:       key,
		})
		live0 := map[string]ModelBinding{
			"assistant": {Provider: "launcher.gw", Model: "live-chat"},
			"agent.new": {Provider: "launcher.gw", Model: "live-agent"},
			"kb":        {Provider: "launcher.gw", Model: "live-kb"},
		}
		for id, b := range live0 {
			if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 2, Binding: b}); err != nil {
				t.Fatal(err)
			}
		}
		storeProfiles(t, st,
			models.ModelProfile{
				ID: "performance", Name: "Performance",
				Purposes:  map[string]ModelBinding{"assistant": {Provider: "launcher.gw", Model: "perf-chat"}, "agent.new": {Provider: "launcher.gw", Model: "perf-agent"}},
				Launchers: map[string]models.LauncherModels{"gw": {SmallModel: models.ProfileValue("perf-small")}},
			},
			models.ModelProfile{
				ID: "economy", Name: "Economy",
				Purposes:  map[string]ModelBinding{"assistant": {Provider: "launcher.gw", Model: "econ-chat"}, "kb": {Provider: "launcher.gw", Model: "econ-kb"}},
				Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("econ-gw")}},
			},
		)
		if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "performance"}); err != nil {
			t.Fatal(err)
		}

		// performance (live0) -> economy -> performance (stale perf) touches overlapping and disjoint fields.
		if _, err := s.models().ApplyModelProfile(ctx, "economy", models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.models().ApplyModelProfile(ctx, "performance", models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		v := profilesOf(t, s)
		if len(v.Rollbacks) != 2 {
			t.Fatalf("rollbacks = %+v, want 2", v.Rollbacks)
		}
		oldest := v.Rollbacks[1]
		wantChanges := []string{"agent.new", "assistant", "kb", "gw.model", "gw.small_model"}
		if oldest.To != "performance" || !slices.Equal(oldest.Changes, wantChanges) {
			t.Fatalf("composed rollback preview = %+v, want To=performance Changes=%v", oldest, wantChanges)
		}

		// Jump directly to the pre-round-trip point with an extra unknown optional field from a newer client.
		body := fmt.Sprintf(`{"id":%q,"future_client_hint":"v2"}`, oldest.ID)
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", body); r.Code != http.StatusOK {
			t.Fatalf("direct rollback: %d %s", r.Code, r.Body.String())
		}
		for id, want := range live0 {
			if got, err := s.models().ModelRecord(ctx, id); err != nil || got.Binding != want {
				t.Fatalf("direct rollback %s = %+v, want %+v (%v)", id, got, want, err)
			}
		}
		gw := s.models().StoredLaunchers(ctx)[0]
		if gw.Model != "live-gw" || gw.SmallModel != "live-small" {
			t.Fatalf("direct rollback launcher = %+v, want live-gw/live-small", gw.ManagedLauncher)
		}
		// A second rollback redoes back to the post-switch state cleanly.
		if _, err := s.models().RollbackModelProfile(ctx, models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.models().ModelRecord(ctx, "assistant"); got.Binding.Model != "perf-chat" {
			t.Fatalf("redo assistant = %+v, want perf-chat", got)
		}
		if got, _ := s.models().ModelRecord(ctx, "kb"); got.Binding.Model != "econ-kb" {
			t.Fatalf("redo kb = %+v, want econ-kb", got)
		}
	})

	t.Run("new forward switch clears redo entry", func(t *testing.T) {
		s, _, st := modelService(t)
		ctx := context.Background()
		putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "live-model"}})
		storeProfiles(t, st,
			models.ModelProfile{ID: "economy", Name: "Economy", Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("econ-model")}}},
			models.ModelProfile{ID: "budget", Name: "Budget", Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("budget-model")}}},
		)
		if _, err := s.models().ApplyModelProfile(ctx, "economy", models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.models().RollbackModelProfile(ctx, models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		if v := profilesOf(t, s); v.Rollback == nil || !v.Rollback.Redo {
			t.Fatalf("expected redo entry after rolling back only switch: %+v", v)
		}
		if _, err := s.models().ApplyModelProfile(ctx, "budget", models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		v := profilesOf(t, s)
		if len(v.Rollbacks) != 1 || v.Rollbacks[0].Redo || v.Rollbacks[0].To != "" {
			t.Fatalf("expected forward switch to replace redo branch: %+v", v.Rollbacks)
		}
		if _, err := s.models().RollbackModelProfile(ctx, models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatal(err)
		}
		if got := s.models().StoredLaunchers(ctx)[0].Model; got != "live-model" {
			t.Fatalf("rollback after forward switch restored %q, want live-model", got)
		}
	})

	t.Run("legacy Previous-only storage and unknown rollback id", func(t *testing.T) {
		s, _, st := modelService(t)
		ctx := context.Background()
		putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "after"}})
		if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{
			Active: "economy",
			Previous: &models.ModelProfileImage{
				Profile:   "performance",
				At:        time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
				Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue("before")}},
			},
		}); err != nil {
			t.Fatal(err)
		}
		v := profilesOf(t, s)
		if v.Rollback == nil || v.Rollback.ID != models.LegacyRollbackID || len(v.Rollbacks) != 1 || v.Rollbacks[0].To != "performance" {
			t.Fatalf("legacy Previous view: %+v", v)
		}
		before, puts := profileStoreSnapshot(st.memStore)
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", `{"id":"missing"}`); r.Code != http.StatusConflict {
			t.Fatalf("unknown rollback id: %d %s", r.Code, r.Body.String())
		}
		requireProfileStoreUnchanged(t, st.memStore, before, puts)
		if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", `{"id":"previous"}`); r.Code != http.StatusOK {
			t.Fatalf("legacy rollback id: %d %s", r.Code, r.Body.String())
		}
		if got := s.models().StoredLaunchers(ctx)[0].Model; got != "before" {
			t.Fatalf("legacy rollback model = %q, want before", got)
		}
	})
}

func TestModelProfileRollbackHistoryBounded(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Model: "m-0"}})
	profiles := make([]models.ModelProfile, 0, models.MaxProfileRollbacks+4)
	for i := 1; i <= models.MaxProfileRollbacks+4; i++ {
		profiles = append(profiles, models.ModelProfile{
			ID:        fmt.Sprintf("p%d", i),
			Name:      fmt.Sprintf("Profile %d", i),
			Launchers: map[string]models.LauncherModels{"gw": {Model: models.ProfileValue(fmt.Sprintf("m-%d", i))}},
		})
	}
	storeProfiles(t, st, profiles...)
	var droppedID string
	for i := 1; i <= models.MaxProfileRollbacks+4; i++ {
		if _, err := s.models().ApplyModelProfile(ctx, fmt.Sprintf("p%d", i), models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatalf("switch %d: %v", i, err)
		}
		if i == 1 {
			droppedID = profilesOf(t, s).Rollbacks[0].ID
		}
	}
	state, err := s.models().ReadModelProfileState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Rollbacks) != models.MaxProfileRollbacks {
		t.Fatalf("stored rollbacks = %d, want %d", len(state.Rollbacks), models.MaxProfileRollbacks)
	}
	if state.Previous == nil || state.Previous.ID != state.Rollbacks[models.MaxProfileRollbacks-1].ID {
		t.Fatalf("Previous out of sync with top rollback: prev=%+v top=%+v", state.Previous, state.Rollbacks[models.MaxProfileRollbacks-1])
	}
	v := profilesOf(t, s)
	if len(v.Rollbacks) != models.MaxProfileRollbacks || v.Rollback == nil || v.Rollback.ID != v.Rollbacks[0].ID {
		t.Fatalf("view rollbacks = %d, want %d", len(v.Rollbacks), models.MaxProfileRollbacks)
	}
	// Evicted rollback ID is rejected cleanly with 409.
	if r := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", fmt.Sprintf(`{"id":%q}`, droppedID)); r.Code != http.StatusConflict {
		t.Fatalf("evicted rollback id %q: %d %s", droppedID, r.Code, r.Body.String())
	}
	// Unwinding all maxProfileRollbacks steps reaches m-4 (the state before switch 5).
	for step := models.MaxProfileRollbacks + 3; step >= 4; step-- {
		if _, err := s.models().RollbackModelProfile(ctx, models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatalf("rollback to m-%d: %v", step, err)
		}
		if got := s.models().StoredLaunchers(ctx)[0].Model; got != fmt.Sprintf("m-%d", step) {
			t.Fatalf("after rollback got %q, want m-%d", got, step)
		}
	}
}

func TestPresetHostProfileRoundTrip(t *testing.T) {
	s, _, _ := modelService(t)
	for _, tc := range []struct {
		name, fields, want string
		status             int
	}{
		{name: "set", fields: `,"host":" herdr "`, want: "herdr", status: http.StatusOK},
		{name: "omit", want: "herdr", status: http.StatusOK},
		{name: "invalid", fields: `,"host":"tmux"`, want: "herdr", status: http.StatusBadRequest},
		{name: "clear", fields: `,"host":""`, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"revision":%d,"name":"Host preset","tiers":{"agy-work":{"launcher":"agy"%s}}}`, profilesOf(t, s).Revision, tc.fields)
			res := request(s, http.MethodPut, "/api/v1/model-profiles/host-preset", body)
			if res.Code != tc.status {
				t.Fatalf("PUT = %d %s, want %d", res.Code, res.Body, tc.status)
			}
			ps, _ := storedTiers(t, s)
			tier, ok := tierOf(ps, "host-preset", "agy-work")
			if !ok || tier.StartHost() != tc.want {
				t.Fatalf("stored tier = %+v, want host %q", tier, tc.want)
			}
		})
	}
}

func TestModelProfilePutCrossVersionTolerantDecoding(t *testing.T) {
	s, _, st := modelService(t)
	key, err := s.models().SealKey("test-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, models.StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", API: "messages", Model: "base-model", BaseURL: "https://example.invalid"},
		KeySealed:       key,
	})
	v := profilesOf(t, s)

	// Unknown optional fields from newer clients at top level, purposes, launchers, and tiers are ignored cleanly.
	tolerantBody := fmt.Sprintf(`{
		"revision": %d,
		"name": "Cross Version",
		"description": "Saved from newer client",
		"schema_version": 2,
		"ui_color": "amber",
		"purposes": {
			"assistant": {"provider": "launcher.gw", "model": "claude-opus-5-5", "effort": "high", "permission_mode": "auto", "thinking_budget": 4096, "future_flags": {"streaming": true}},
			"kb": {"provider": "launcher.gw", "model": "claude-haiku-5-5", "future_opt": "ignored"}
		},
		"launchers": {
			"gw": {"model": "base-model", "future_alias": "experimental"}
		},
		"tiers": {
			"strong": {"launcher": "gw", "model": "claude-opus-5-5", "speed": "fast", "description": "Primary tier", "future_tier_opt": 123}
		}
	}`, v.Revision)
	r := request(s, http.MethodPut, "/api/v1/model-profiles/cross", tolerantBody)
	if r.Code != http.StatusOK {
		t.Fatalf("tolerant PUT failed: %d %s", r.Code, r.Body.String())
	}
	rawStored := rawSetting(t, s, models.ModelProfilesKey)
	for _, unknown := range []string{"schema_version", "ui_color", "thinking_budget", "future_flags", "future_opt", "future_alias", "future_tier_opt"} {
		if strings.Contains(rawStored, unknown) {
			t.Fatalf("unknown field %q was persisted: %s", unknown, rawStored)
		}
	}
	v = profilesOf(t, s)
	idx := slices.IndexFunc(v.Profiles, func(p models.ModelProfileView) bool { return p.ID == "cross" })
	if idx < 0 || v.Profiles[idx].Purposes["assistant"].Model != "claude-opus-5-5" ||
		v.Profiles[idx].Purposes["assistant"].PermissionMode != "auto" ||
		v.Profiles[idx].Tiers["core"].Speed != "fast" || !slices.Contains(v.Profiles[idx].Tiers["core"].Aliases, "strong") {
		// a tier named strong is read back as core, with strong kept as its alias (#14700)
		t.Fatalf("known fields lost on tolerant save: %+v", v.Profiles)
	}

	// Capture with unknown optional fields also succeeds.
	captureBody := fmt.Sprintf(`{"revision":%d,"name":"Captured Future","capture":true,"future_capture_mode":"full"}`, v.Revision)
	if r := request(s, http.MethodPut, "/api/v1/model-profiles/cross", captureBody); r.Code != http.StatusOK {
		t.Fatalf("tolerant capture PUT failed: %d %s", r.Code, r.Body.String())
	}
	rev := profilesOf(t, s).Revision

	// Invalid JSON, trailing junk, non-object shapes, invalid known fields, and forbidden credential/endpoint fields are rejected.
	rejectCases := []struct {
		name   string
		method string
		path   string
		body   string
		status int
	}{
		{"empty body", http.MethodPut, "/api/v1/model-profiles/cross", "", http.StatusBadRequest},
		{"null body", http.MethodPut, "/api/v1/model-profiles/cross", "null", http.StatusBadRequest},
		{"array body", http.MethodPut, "/api/v1/model-profiles/cross", "[]", http.StatusBadRequest},
		{"malformed json", http.MethodPut, "/api/v1/model-profiles/cross", `{"revision":1,"name":"X"`, http.StatusBadRequest},
		{"trailing junk", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X"} trailing`, rev), http.StatusBadRequest},
		{"second json object", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X"}{"extra":1}`, rev), http.StatusBadRequest},
		{"wrong revision type", http.MethodPut, "/api/v1/model-profiles/cross", `{"revision":"1","name":"X"}`, http.StatusBadRequest},
		{"negative revision", http.MethodPut, "/api/v1/model-profiles/cross", `{"revision":-1,"name":"X"}`, http.StatusBadRequest},
		{"wrong name type", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":123}`, rev), http.StatusBadRequest},
		{"invalid effort with unknown field", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","future_opt":true,"purposes":{"assistant":{"provider":"launcher.gw","effort":"bogus"}}}`, rev), http.StatusBadRequest},
		{"invalid speed with unknown field", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","future_opt":true,"tiers":{"strong":{"launcher":"gw","speed":"warp"}}}`, rev), http.StatusBadRequest},
		{"invalid category with unknown field", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","future_opt":true,"purposes":{"unknown.cat":{"model":"m"}}}`, rev), http.StatusBadRequest},
		{"config_dir still rejected", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","purposes":{"assistant":{"config_dir":"legacy"}}}`, rev), http.StatusBadRequest},
		{"forbidden top-level api_key", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","api_key":"secret"}`, rev), http.StatusBadRequest},
		{"forbidden uppercase API_KEY", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","API_KEY":"secret"}`, rev), http.StatusBadRequest},
		{"forbidden nested launcher base_url", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","launchers":{"gw":{"model":"m","base_url":"https://evil.invalid"}}}`, rev), http.StatusBadRequest},
		{"forbidden nested purpose token", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","purposes":{"assistant":{"model":"m","token":"secret"}}}`, rev), http.StatusBadRequest},
		{"forbidden nested tier headers", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","tiers":{"strong":{"launcher":"gw","headers":"X-Key: 1"}}}`, rev), http.StatusBadRequest},
		{"oversized body", http.MethodPut, "/api/v1/model-profiles/cross", fmt.Sprintf(`{"revision":%d,"name":"X","pad":%q}`, rev, strings.Repeat("a", 70<<10)), http.StatusRequestEntityTooLarge},
		{"rollback malformed json", http.MethodPost, "/api/v1/model-profiles/rollback", `{bad`, http.StatusBadRequest},
		{"rollback null body", http.MethodPost, "/api/v1/model-profiles/rollback", `null`, http.StatusBadRequest},
		{"rollback trailing junk", http.MethodPost, "/api/v1/model-profiles/rollback", `{} extra`, http.StatusBadRequest},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			before, puts := profileStoreSnapshot(st.memStore)
			res := request(s, tc.method, tc.path, tc.body)
			if res.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.status, res.Body.String())
			}
			requireProfileStoreUnchanged(t, st.memStore, before, puts)
		})
	}
}

func TestModelProfileLegacyModelOnlyBindingMigration(t *testing.T) {
	t.Run("display save capture apply and rollback normalize legacy model-only bindings", func(t *testing.T) {
		s, _, st := modelService(t)
		ctx := context.Background()
		key, err := s.models().SealKey("test-key")
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s,
			models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", API: "messages", Model: "gw-default", BaseURL: "https://gw.example.invalid"}, KeySealed: key},
			models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Kind: "api", Name: "api-default", API: "messages", Model: "api-model", BaseURL: "https://api.example.invalid"}, KeySealed: key},
			models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Kind: "api", Name: "triage-gw", API: "messages", Model: "triage-model", BaseURL: "https://triage.example.invalid"}, KeySealed: key},
		)
		setSettings(t, s, func(p *Settings) { p.Launcher = "gw" })

		// Live assistant already has the explicit provider+model; live inbox.triage points to api-default.
		if err := st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 1, Binding: ModelBinding{Provider: "launcher.gw", Model: "chat-model"}}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, models.ModelRecordKey("inbox.triage"), models.ModelRecord{Revision: 1, Binding: ModelBinding{Provider: "launcher.api-default", Model: "old-triage"}}); err != nil {
			t.Fatal(err)
		}

		// Stored legacy profile carries model-only bindings (no provider), an empty "follow default" binding, and an effort-only binding.
		storeProfiles(t, st,
			models.ModelProfile{
				ID: "legacy", Name: "Legacy",
				Purposes: map[string]ModelBinding{
					"assistant":      {Model: "chat-model"},                             // resolves to launcher.gw (matches live!)
					"agent.new":      {Model: "agent-model"},                            // resolves to launcher.claude
					"kb":             {Model: "kb-model"},                               // resolves to launcher.api-default
					"inbox.triage":   {Provider: "launcher.triage-gw", Model: "fast-m"}, // explicit provider in profile
					"agent.delegate": {Model: "delegate-model"},                         // must follow profile's inbox.triage (launcher.triage-gw), not live!
					"translate":      {Model: "translate-model"},                        // must follow profile's inbox.triage (launcher.triage-gw)
				},
			},
			models.ModelProfile{
				ID: "preserve", Name: "Preserve",
				Purposes: map[string]ModelBinding{
					"assistant":    {},               // empty = follow default, must stay empty
					"inbox.triage": {Effort: "high"}, // effort-only, must stay inherited
				},
			},
		)

		// 1. Read/display normalizes legacy model-only bindings without writing to storage or reporting phantom drift.
		before, puts := profileStoreSnapshot(st.memStore)
		v := profilesOf(t, s)
		requireProfileStoreUnchanged(t, st.memStore, before, puts)

		legacyView := v.Profiles[0]
		wantPurposes := map[string]ModelBinding{
			"assistant":      {Provider: "launcher.gw", Model: "chat-model"},
			"agent.new":      {Provider: "launcher.claude", Model: "agent-model"},
			"kb":             {Provider: "launcher.api-default", Model: "kb-model"},
			"inbox.triage":   {Provider: "launcher.triage-gw", Model: "fast-m"},
			"agent.delegate": {Provider: "launcher.triage-gw", Model: "delegate-model"},
			"translate":      {Provider: "launcher.triage-gw", Model: "translate-model"},
		}
		if !reflect.DeepEqual(legacyView.Purposes, wantPurposes) {
			t.Fatalf("normalized display purposes = %+v, want %+v", legacyView.Purposes, wantPurposes)
		}
		// assistant matches live {Provider: "launcher.gw", Model: "chat-model"}, so no phantom drift on assistant.
		if slices.Contains(legacyView.Changes, "assistant") {
			t.Fatalf("phantom drift reported on matching legacy assistant binding: %v", legacyView.Changes)
		}
		// Empty and effort-only bindings are preserved untouched.
		preserveView := v.Profiles[1]
		if preserveView.Purposes["assistant"] != (ModelBinding{}) || preserveView.Purposes["inbox.triage"] != (ModelBinding{Effort: "high"}) {
			t.Fatalf("non-model-only bindings mutated: %+v", preserveView.Purposes)
		}

		// 2. Apply writes explicit providers to live records and keeps assistant untouched (no downgrade to "").
		if _, err := s.models().ApplyModelProfile(ctx, "legacy", models.ProfileActor{Kind: "hub"}); err != nil {
			t.Fatalf("apply legacy: %v", err)
		}
		for id, want := range wantPurposes {
			if got, err := s.models().ModelRecord(ctx, id); err != nil || got.Binding != want {
				t.Fatalf("applied %s = %+v, want %+v (%v)", id, got, want, err)
			}
		}

		// 3. PUT with legacy model-only bindings persists explicit providers in storage.
		putBody := fmt.Sprintf(`{"revision":%d,"name":"Migrated","purposes":{"assistant":{"model":"saved-chat"},"agent.delegate":{"model":"saved-del"}}}`, profilesOf(t, s).Revision)
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/migrated", putBody); r.Code != http.StatusOK {
			t.Fatalf("PUT migrated: %d %s", r.Code, r.Body.String())
		}
		storedProfiles, _, err := s.models().ReadModelProfiles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mi := slices.IndexFunc(storedProfiles.Profiles, func(p models.ModelProfile) bool { return p.ID == "migrated" })
		if mi < 0 || storedProfiles.Profiles[mi].Purposes["assistant"] != (ModelBinding{Provider: "launcher.gw", Model: "saved-chat"}) ||
			storedProfiles.Profiles[mi].Purposes["agent.delegate"] != (ModelBinding{Provider: "launcher.triage-gw", Model: "saved-del"}) {
			t.Fatalf("persisted migrated profile = %+v", storedProfiles.Profiles[mi])
		}

		// 4. capture: true migrates live legacy model-only records into explicit providers.
		if err := st.PutSetting(ctx, models.ModelRecordKey("kb"), models.ModelRecord{Revision: 5, Binding: ModelBinding{Model: "live-legacy-kb"}}); err != nil {
			t.Fatal(err)
		}
		captureBody := fmt.Sprintf(`{"revision":%d,"name":"Migrated","capture":true}`, profilesOf(t, s).Revision)
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/migrated", captureBody); r.Code != http.StatusOK {
			t.Fatalf("capture migrated: %d %s", r.Code, r.Body.String())
		}
		storedProfiles, _, err = s.models().ReadModelProfiles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mi = slices.IndexFunc(storedProfiles.Profiles, func(p models.ModelProfile) bool { return p.ID == "migrated" })
		if storedProfiles.Profiles[mi].Purposes["kb"] != (ModelBinding{Provider: "launcher.api-default", Model: "live-legacy-kb"}) {
			t.Fatalf("captured legacy live kb = %+v", storedProfiles.Profiles[mi].Purposes["kb"])
		}
	})

	t.Run("unconfigured API baseline preserves model without inventing ghost legacy provider", func(t *testing.T) {
		s, _, st := modelService(t)
		storeProfiles(t, st, models.ModelProfile{
			ID: "no-api", Name: "No API",
			Purposes: map[string]ModelBinding{"kb": {Model: "custom-kb-model"}},
		})
		v := profilesOf(t, s)
		if got := v.Profiles[0].Purposes["kb"]; got != (ModelBinding{Model: "custom-kb-model"}) {
			t.Fatalf("unconfigured API binding = %+v, want Provider empty and Model preserved", got)
		}
	})
}

func TestModelProfileOrchestratorBuiltInClaudeAndMultiAgy(t *testing.T) {
	s, _, _ := modelService(t)
	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Kind: "launcher", Name: "agy-work", Agent: "agy", BaseURL: "https://agy.example.invalid"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Kind: "api", Name: "api-provider", API: "messages", Model: "api-default", BaseURL: "https://api.example.invalid"}},
	)

	// Unmanaged built-in claude purpose rejects orchestrator with 400.
	badPurpose := request(s, http.MethodPut, "/api/v1/model-profiles/bad-purpose",
		`{"revision":0,"name":"Bad Purpose","purposes":{"agent.new":{"provider":"launcher.claude","model":"gemini-pro-orchestrator-neon","orchestrator":{"planner":"gemini-4-neon-xhigh"}}}}`)
	if badPurpose.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on launcher.claude purpose orchestrator, got %d %s", badPurpose.Code, badPurpose.Body.String())
	}

	// API provider rejects orchestrator with 400 (never 500).
	badAPI := request(s, http.MethodPut, "/api/v1/model-profiles/bad-api",
		`{"revision":0,"name":"Bad API","purposes":{"kb":{"provider":"launcher.api-provider","model":"gemini-pro-orchestrator-neon","orchestrator":{"planner":"gemini-4-neon-xhigh"}}}}`)
	if badAPI.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on API provider purpose orchestrator, got %d %s", badAPI.Code, badAPI.Body.String())
	}

	// Recursive orchestrator role rejects with 400 (never 500).
	badRecursive := request(s, http.MethodPut, "/api/v1/model-profiles/bad-rec",
		`{"revision":0,"name":"Bad Rec","purposes":{"agent.new":{"provider":"launcher.agy-work","model":"gemini-pro-orchestrator-neon","orchestrator":{"planner":"gemini-pro-orchestrator-neon"}}}}`)
	if badRecursive.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on recursive orchestrator planner, got %d %s", badRecursive.Code, badRecursive.Body.String())
	}

	// Unmanaged built-in claude tier rejects orchestrator with 400.
	badTier := request(s, http.MethodPut, "/api/v1/model-profiles/bad-tier",
		`{"revision":0,"name":"Bad Tier","tiers":{"dev":{"launcher":"claude","model":"gemini-pro-orchestrator-neon","description":"Dev","orchestrator":{"planner":"gemini-4-neon-xhigh"}}}}`)
	if badTier.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on claude tier orchestrator, got %d %s", badTier.Code, badTier.Body.String())
	}

	// Custom-named managed agy wrapper passes for both purpose and tier.
	okProfile := request(s, http.MethodPut, "/api/v1/model-profiles/good-orch",
		`{"revision":0,"name":"Good Orch","purposes":{"agent.new":{"provider":"launcher.agy-work","model":"gemini-pro-orchestrator-neon","orchestrator":{"planner":"gemini-4-neon-xhigh"}}},"tiers":{"orch":{"launcher":"agy-work","model":"gemini-pro-orchestrator-neon","description":"Orch","orchestrator":{"executor":"gemini-4-hydrogen-medium"}}}}`)
	if okProfile.Code != http.StatusOK {
		t.Fatalf("expected 200 on custom agy-work profile, got %d %s", okProfile.Code, okProfile.Body.String())
	}
}

func TestPresetHostSettingsApproval(t *testing.T) {
	f := newFakeHub().withMachine()
	f.launcherList = companionLaunchers()
	s := newTestService(t, f)
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{"agy-work": {Launcher: "agy"}}, nil)
	call := ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1",
		Arguments: json.RawMessage(`{"action":"set","key":"model_profiles.tiers","value":{"tier":"agy-work","host":"herdr","profiles":["economy"]}}`)}
	out := runSpeedTool11141(t, s, f, call, true)
	if out.result.IsError || out.card == nil || !strings.Contains(out.card.Summary, "agy · herdr") {
		t.Fatalf("host edit approval: %+v, card %+v", out.result, out.card)
	}
	ps, _ := storedTiers(t, s)
	tier, ok := tierOf(ps, "economy", "agy-work")
	if !ok || tier.StartHost() != "herdr" {
		t.Fatalf("saved tier = %+v, want host herdr", tier)
	}
}

func TestStoredSeededProfileStaysActive(t *testing.T) {
	s, _, store := modelService(t)
	ctx := context.Background()
	putTierProfiles(t, s, "performance", nil, map[string]models.ModelTier{"strong": {Launcher: "claude", Model: "test-model"}})
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	by := models.ProfileActor{Kind: "system"}
	state := models.ModelProfileState{Active: "performance", At: at, By: by,
		Previous: &models.ModelProfileImage{Profile: "economy", At: at},
		Events:   []models.ModelProfileEvent{{Action: "seed", To: "performance", At: at, By: by}}}
	if err := store.PutSetting(ctx, models.ModelProfileStateKey, state); err != nil {
		t.Fatal(err)
	}
	before, puts := profileStoreSnapshot(store.memStore)
	v := profilesOf(t, s)
	if v.Revision != 1 || len(v.Profiles) != 2 || v.Active != "performance" || v.At == nil || !v.At.Equal(at) ||
		v.By == nil || *v.By != by || len(v.Events) != 1 || v.Events[0].Action != "seed" ||
		v.Rollback == nil || v.Rollback.To != "economy" {
		t.Fatalf("stored profiles and state: %+v", v)
	}
	tier, err := s.models().PickTierCandidate(ctx, "strong", models.TierFacts{})
	if err != nil || tier.Name != "core" || tier.Tier.Model != "test-model" {
		t.Fatalf("legacy tier alias: %+v %v", tier, err)
	}
	requireProfileStoreUnchanged(t, store.memStore, before, puts)
}

// Editing or deleting a profile tells the apps, as a switch does.
func TestProfileEditTellsTheApps(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	if _, err := s.models().SaveModelProfile(ctx, nil, "custom", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Name = "Custom"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.eventTypes(); got != "model_profile" {
		t.Fatalf("save: %q", got)
	}
	if err := s.models().DeleteModelProfile(ctx, nil, "custom", models.ProfileActor{Kind: "hub"}); err != nil {
		t.Fatal(err)
	}
	if got := f.eventTypes(); got != "model_profile model_profile" {
		t.Fatalf("delete: %q", got)
	}
}

// The snapshot's model profile line lists the Agent presets with what each runs on and is for.
func TestGoldenAssistantSnapshotTiers(t *testing.T) {
	golden(t, "assistant_snapshot.tiers", prompts.RenderSnapshot(prompts.Snapshot{Now: time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC), Zone: "UTC",
		ModelProfile: &prompts.SnapshotProfile{ID: "performance", Name: "Performance", Tiers: []prompts.SnapshotTier{
			{Name: "review", Launcher: "gw", Model: "gw/model-x", Effort: "high", Speed: "fast", Description: "Code review and design"},
			{Name: "dev", Launcher: "claude", More: 2, Aliases: []string{"standard", "bulk"}},
		}}}))
}

// A model saved before tiers were held to the model id rule blocks nothing: capturing leaves it out, a switch and
// an edit of something else pass over it, and a tier edit checks only the tier it edits.
func TestLegacyTierModelBlocksNothing(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	for _, id := range []string{"assistant", "agent.new"} {
		if err := st.PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Revision: 1, Binding: ModelBinding{Provider: "launcher.claude", Model: "old+model"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, tiers, err := s.models().CaptureModels(ctx)
	if err != nil || len(tiers) != 2 || tiers["core"].Model != "" || tiers["dev"].Model != "" {
		t.Fatalf("unexpected captured tiers: %+v, %v", tiers, err)
	}
	old := map[string]models.ModelTier{"strong": {Launcher: "claude", Model: "old+model"}, "standard": {Launcher: "claude", Model: "old+model"}}
	storeProfiles(t, st, models.ModelProfile{ID: "economy", Name: "Economy", Tiers: old}, models.ModelProfile{ID: "performance", Name: "Performance"})
	if _, err := s.models().ApplyModelProfile(ctx, "economy", models.ProfileActor{Kind: "hub"}); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if _, err := s.models().SaveModelProfile(ctx, nil, "economy", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Description = "edited"
		return nil
	}); err != nil {
		t.Fatalf("an edit of something else: %v", err)
	}
	if _, err := s.models().SaveModelProfile(ctx, nil, "economy", models.ProfileActor{Kind: "hub"}, func(p *models.ModelProfile, _ bool) error {
		p.Tiers["bulk"] = models.ModelTier{Launcher: "claude", Model: "new+model"}
		return nil
	}); err == nil {
		t.Fatal("a new tier with a model that is no model id was saved")
	}
	if _, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"strong","model":"good-model","profiles":["economy"]}`)); err != nil {
		t.Fatalf("fixing one tier stopped on the other: %v", err)
	}
	if _, err := s.setModelTiers(ctx, json.RawMessage(`{"tier":"standard","model":"bad+model","profiles":["economy"]}`)); err == nil {
		t.Fatal("an edit to a model that is no model id was accepted")
	}
}

func TestProfileSettingsRequireSavedProfiles(t *testing.T) {
	s, f, store := modelService(t)
	ctx := context.Background()
	before, puts := profileStoreSnapshot(store.memStore)
	for _, get := range []func(context.Context) (string, error){s.getModelTiers, s.getModelProfileBindings} {
		if _, err := get(ctx); !errors.Is(err, models.ErrModelProfileEmpty) {
			t.Fatalf("reading profile settings: %v", err)
		}
	}
	for _, set := range []struct {
		apply func(context.Context, json.RawMessage) (*ownChange, error)
		value string
	}{
		{s.setModelTiers, `{"tier":"dev","launcher":"missing"}`},
		{s.setModelProfileBindings, `{"profile":"performance","purposes":{"agent.new":{}}}`},
	} {
		if _, err := set.apply(ctx, json.RawMessage(set.value)); !errors.Is(err, models.ErrModelProfileEmpty) {
			t.Fatalf("writing profile settings: %v", err)
		}
	}
	requireProfileStoreUnchanged(t, store.memStore, before, puts)
	if f.eventTypes() != "" {
		t.Fatal("empty profile settings published a change")
	}
}

// A rollback can put a profile deleted since back in use: the snapshot and a start on a tier say so.
