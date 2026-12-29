package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelsResolvedChainWarningsAndDeduplicatedProbe(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "codex", Agent: "codex", Source: "zshrc"}},
	}
	if err := st.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
		Revision: 0,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.codex"},
	}); err != nil {
		t.Fatal(err)
	}

	f.answerNode("codex.settings", func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"settings": []map[string]any{
				{
					"key":           "model",
					"value":         nil,
					"ignored_value": "GPT-6.2 Sol",
					"options":       []string{"gpt-6.2-sol", "gpt-5.5"},
					"detail":        `Saved model "GPT-6.2 Sol" in config.toml is invalid and cannot be sent by Codex. Use "gpt-6.2-sol" instead, or clear it.`,
				},
				{
					"key":     "model_reasoning_effort",
					"value":   "high",
					"default": "medium",
				},
			},
		}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: "codex",
			Models: []proto.AgentModel{
				{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Efforts: []string{"low", "high"}, DefaultEffort: "low", Default: true},
			},
			LocalDefault: &proto.LocalCLIDefault{
				Model:          "gpt-6.2-sol",
				ModelName:      "GPT-6.2 Sol",
				Effort:         "high",
				OriginFile:     "~/.codex/config.toml",
				SettingsTarget: "codex",
				Warning:        `Saved model "GPT-6.2 Sol" in config.toml is invalid and cannot be sent by Codex. Use "gpt-6.2-sol" instead, or clear it.`,
				IgnoredModel:   "GPT-6.2 Sol",
				SuggestedModel: "gpt-6.2-sol",
			},
		}, nil
	})

	r := request(s, http.MethodGet, "/api/v1/model-config", "")
	if r.Code != http.StatusOK {
		t.Fatalf("GET /model-config = %d %s", r.Code, r.Body.String())
	}
	var catalog struct {
		Purposes []ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	var assistantPurpose ModelPurpose
	for _, p := range catalog.Purposes {
		if p.ID == "assistant" {
			assistantPurpose = p
			break
		}
	}
	er := assistantPurpose.EffectiveResolved
	if er == nil || er.OriginKind != "local_cli" || er.OriginFile != "~/.codex/config.toml" ||
		er.JumpTarget != "agent:codex" || er.WarningTarget != "agent:codex" ||
		er.IgnoredModel != "GPT-6.2 Sol" || er.SuggestedModel != "gpt-6.2-sol" ||
		er.Effort != "high" || !strings.Contains(er.Warning, "gpt-6.2-sol") {
		t.Fatalf("unexpected assistant effective_resolved: %+v", er)
	}

	// Resolved warning localizes with Accept-Language rather than leaking raw English node detail.
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"zh-Hans", "请改用“gpt-6.2-sol”"},
		{"ja", "代わりに「gpt-6.2-sol」"},
	} {
		lrec := httptest.NewRecorder()
		lreq := httptest.NewRequest(http.MethodGet, "/api/v1/model-config", nil)
		lreq.Header.Set("Accept-Language", tc.lang)
		s.host.(*serviceHost).ServeHTTP(lrec, withRequestLang(lreq))
		if lrec.Code != http.StatusOK {
			t.Fatalf("%s GET /model-config = %d %s", tc.lang, lrec.Code, lrec.Body.String())
		}
		var lcat struct {
			Purposes []ModelPurpose `json:"purposes"`
		}
		if err := json.Unmarshal(lrec.Body.Bytes(), &lcat); err != nil {
			t.Fatal(err)
		}
		var localizedAssistant ModelPurpose
		for _, p := range lcat.Purposes {
			if p.ID == "assistant" {
				localizedAssistant = p
				break
			}
		}
		if localizedAssistant.EffectiveResolved == nil || !strings.Contains(localizedAssistant.EffectiveResolved.Warning, tc.want) {
			t.Fatalf("%s expected warning containing %q, got %+v", tc.lang, tc.want, localizedAssistant.EffectiveResolved)
		}
	}

	// Scheduled tasks inherits assistant -> carries JumpTarget purpose:assistant + WarningTarget agent:codex.
	sched := purposeOf(t, s, "schedule")
	if sched.EffectiveResolved == nil || sched.EffectiveResolved.OriginKind != "purpose" ||
		sched.EffectiveResolved.JumpTarget != "purpose:assistant" ||
		sched.EffectiveResolved.WarningTarget != "agent:codex" ||
		sched.EffectiveResolved.IgnoredModel != "GPT-6.2 Sol" {
		t.Fatalf("unexpected schedule effective_resolved: %+v", sched.EffectiveResolved)
	}

	// Once launchers.models populates the cache with a clean LocalDefault & model rows, model_efforts & model_name resolve cleanly.
	s.models.CacheMu.Lock()
	s.models.LocalDefaults = nil
	s.models.LocalDefaultsAt = nil
	s.models.CacheMu.Unlock()
	mr := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.codex/models", "")
	if mr.Code != http.StatusOK {
		t.Fatalf("GET provider models = %d %s", mr.Code, mr.Body.String())
	}
	updated := purposeOf(t, s, "assistant")
	if updated.EffectiveResolved == nil || updated.EffectiveResolved.Model != "gpt-6.2-sol" ||
		updated.EffectiveResolved.ModelName != "GPT-6.2 Sol" ||
		!slices.Equal(updated.EffectiveResolved.ModelEfforts, []string{"low", "high"}) {
		t.Fatalf("expected cached launcher rows + local_default in effective_resolved, got %+v", updated.EffectiveResolved)
	}
}

func TestModelsResolvedManagedProviderAndProfilesPinResolved(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	sealed, err := s.SealKey("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:   "fast",
			Kind:   "api",
			API:    "responses",
			Model:  "gpt-6.2-sol",
			Effort: "high",
			Models: []proto.ProviderModel{{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
		},
		KeySealed: sealed,
	})
	for _, purpose := range []string{"assistant", "agent.new"} {
		if err := st.PutSetting(ctx, ModelRecordKey(purpose), ModelRecord{
			Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.fast"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Capture with pin_resolved: true freezes concrete provider/model/effort on purposes and tiers.
	for revision, tier := range []string{"core", "daily"} {
		if tier == "daily" {
			setCollaborationRoles(t, s, true)
		}
		r := request(s, http.MethodPut, "/api/v1/model-profiles/pinned", `{"revision":`+jsonInt(int64(revision))+`,"name":"Pinned","capture":true,"pin_resolved":true}`)
		if r.Code != http.StatusOK {
			t.Fatalf("capture pin_resolved for %s = %d %s", tier, r.Code, r.Body.String())
		}
		v := profilesOf(t, s)
		if len(v.Profiles) != 1 {
			t.Fatalf("expected 1 profile, got %d", len(v.Profiles))
		}
		prof := v.Profiles[0]
		if p := prof.Purposes["assistant"]; p.Provider != "launcher.fast" || p.Model != "gpt-6.2-sol" || p.Effort != "high" {
			t.Fatalf("expected pinned concrete fields on captured purpose, got %+v", p)
		}
		if name, ok := prof.LookupTier("core"); !ok || name != tier {
			t.Fatalf("legacy core tier resolved to %q, found=%v, want %q", name, ok, tier)
		}
		if p := prof.Tiers[tier]; p.Model != "gpt-6.2-sol" || p.Effort != "high" {
			t.Fatalf("expected concrete model/effort for %s, got %+v", tier, p)
		}
		pr := prof.PurposesResolved["assistant"]
		if pr.Model != "gpt-6.2-sol" || pr.ModelName != "GPT-6.2 Sol" || pr.Effort != "high" ||
			!slices.Equal(pr.ModelEfforts, []string{"low", "medium", "high"}) {
			t.Fatalf("unexpected PurposesResolved: %+v", prof.PurposesResolved)
		}
		if tr := prof.TiersResolved[tier]; tr.Model != "gpt-6.2-sol" || tr.ModelName != "GPT-6.2 Sol" || tr.Effort != "high" {
			t.Fatalf("unexpected TiersResolved for %s: %+v", tier, prof.TiersResolved)
		}
	}
}

func TestModelsResolvedAgyModelEffortIgnoresLocalDefaultFromOtherModel(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Assistant: true, BuiltinCompanion: true}, AgentType: "agy"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "agy", Agent: "agy", Source: "agy"}},
	}
	for id, model := range map[string]string{
		"assistant":           "gemini-4-neon-xhigh",
		"assistant.supervise": "gemini-4-neon-high",
		"kb":                  "gemini-4-carbon-low",
		"meeting.minutes":     "gemini-4-carbon-high",
		"inbox.triage":        "gemini-4-carbon-low",
	} {
		if err := st.PutSetting(ctx, ModelRecordKey(id), ModelRecord{
			Revision: 1,
			Binding:  assistantwire.ModelBinding{Provider: "launcher.agy", Model: model},
		}); err != nil {
			t.Fatal(err)
		}
	}

	agyRows := []proto.AgentModel{
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "xhigh", Default: true},
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
		{ID: "gemini-4-carbon-low", Name: "Gemini 4 Carbon (Low)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "low"},
		{ID: "gemini-4-carbon-high", Name: "Gemini 4 Carbon (High)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
	}
	f.answerNode("agy.settings", func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"settings": []map[string]any{
				{"key": "model", "value": "Gemini 4 Neon (XHigh)"},
			},
		}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent:  "agy",
			Models: agyRows,
			LocalDefault: &proto.LocalCLIDefault{
				Model:          "gemini-4-neon-xhigh",
				ModelName:      "Gemini 4 Neon (XHigh)",
				Effort:         "xhigh",
				OriginFile:     "~/.gemini/antigravity-cli/settings.json",
				SettingsTarget: "agy",
			},
		}, nil
	})

	// Warm launcher rows cache, then verify every purpose resolves to its own model's effort.
	mr := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.agy/models", "")
	if mr.Code != http.StatusOK {
		t.Fatalf("GET provider models = %d %s", mr.Code, mr.Body.String())
	}
	wantEfforts := map[string]string{
		"assistant":           "xhigh",
		"assistant.supervise": "high",
		"kb":                  "low",
		"meeting.minutes":     "high",
		"inbox.triage":        "off",
	}
	for id, want := range wantEfforts {
		p := purposeOf(t, s, id)
		if p.EffectiveResolved == nil || p.EffectiveResolved.Effort != want {
			t.Fatalf("warm cache %s: want effort %q, got %+v", id, want, p.EffectiveResolved)
		}
	}

	// Concrete resolution (used by capture pin_resolved) must also respect each model's own effort.
	for id, want := range map[string]string{
		"assistant":           "xhigh",
		"assistant.supervise": "high",
		"kb":                  "low",
		"meeting.minutes":     "high",
	} {
		p := purposeOf(t, s, id)
		_, gotEffort := s.ResolveConcreteModelAndEffort(ctx, p.Effective, true, nil)
		if gotEffort != want {
			t.Fatalf("resolveConcreteModelAndEffort(%s): want %q, got %q", id, want, gotEffort)
		}
	}

	// Cold model-row cache: agy model suffix still wins over local.Model's xhigh effort.
	s.models.CacheMu.Lock()
	s.models.Rows = nil
	s.models.RowsAt = nil
	s.models.CacheMu.Unlock()
	for id, want := range wantEfforts {
		p := purposeOf(t, s, id)
		if p.EffectiveResolved == nil || p.EffectiveResolved.Effort != want {
			t.Fatalf("cold cache %s: want effort %q, got %+v", id, want, p.EffectiveResolved)
		}
	}
}

func TestModelsResolvedCodexLocalEffortRespectsModelSupportedEfforts(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "codex", Agent: "codex", Source: "zshrc"}},
	}
	if err := st.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-6.2-astra"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, ModelRecordKey("kb"), ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-6.2-mini"},
	}); err != nil {
		t.Fatal(err)
	}
	f.answerNode("codex.settings", func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"settings": []map[string]any{
				{"key": "model", "value": "gpt-6.2-astra"},
				{"key": "model_reasoning_effort", "value": "xhigh", "default": "medium"},
			},
		}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: "codex",
			Models: []proto.AgentModel{
				{ID: "gpt-6.2-astra", Name: "GPT-6.2 Astra", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high", Default: true},
				{ID: "gpt-6.2-mini", Name: "GPT-6.2 Mini", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
			},
			LocalDefault: &proto.LocalCLIDefault{
				Model:          "gpt-6.2-astra",
				ModelName:      "GPT-6.2 Astra",
				Effort:         "xhigh",
				OriginFile:     "~/.codex/config.toml",
				SettingsTarget: "codex",
			},
		}, nil
	})

	mr := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.codex/models", "")
	if mr.Code != http.StatusOK {
		t.Fatalf("GET provider models = %d %s", mr.Code, mr.Body.String())
	}
	// Model supporting xhigh still inherits codex's independent local effort.
	asst := purposeOf(t, s, "assistant")
	if asst.EffectiveResolved == nil || asst.EffectiveResolved.Effort != "xhigh" {
		t.Fatalf("expected codex assistant to inherit xhigh, got %+v", asst.EffectiveResolved)
	}
	// Model NOT supporting xhigh falls back to its own row default instead of showing unsupported xhigh.
	kb := purposeOf(t, s, "kb")
	if kb.EffectiveResolved == nil || kb.EffectiveResolved.Effort != "medium" {
		t.Fatalf("expected codex kb (no xhigh support) to fall back to medium, got %+v", kb.EffectiveResolved)
	}
}

func TestLauncherLocalDefaultNegativeCacheTTLAndInvalidation(t *testing.T) {
	s, f, _ := modelService(t)
	var probes atomic.Int64
	var fail atomic.Bool
	fail.Store(true)

	f.answerNode("codex.settings", func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		if fail.Load() {
			return nil, errors.New("probe timeout")
		}
		return map[string]any{
			"settings": []map[string]any{
				{"key": "model", "value": "gpt-6.2-sol"},
				{"key": "model_reasoning_effort", "value": "high", "default": "medium"},
			},
		}, nil
	})

	// Canceled caller context must NOT populate negative cache.
	canceledCtx, cancel := context.WithCancel(withLocalDefaultProbe(context.Background()))
	cancel()
	if got := s.launcherLocalDefault(canceledCtx, "server", "codex", "codex", nil); got != nil {
		t.Fatalf("canceled probe = %+v, want nil", got)
	}
	if _, hit := s.cachedLocalDefault("server", "codex", "codex"); hit {
		t.Fatal("canceled context must not populate negative cache")
	}
	probes.Store(0)

	// First real failure probes once and populates negative cache.
	ctx1 := withLocalDefaultProbe(context.Background())
	if got := s.launcherLocalDefault(ctx1, "server", "codex", "codex", nil); got != nil {
		t.Fatalf("first failed probe = %+v, want nil", got)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes after first miss = %d, want 1", probes.Load())
	}

	// Second independent request hits negative cache without re-probing.
	ctx2 := withLocalDefaultProbe(context.Background())
	if got := s.launcherLocalDefault(ctx2, "server", "codex", "codex", nil); got != nil {
		t.Fatalf("negative cache hit = %+v, want nil", got)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes after negative cache hit = %d, want 1", probes.Load())
	}

	// Expiring negative TTL allows re-probe and picks up healthy config.
	fail.Store(false)
	s.models.CacheMu.Lock()
	for k := range s.models.LocalDefaultsAt {
		s.models.LocalDefaultsAt[k] = time.Now().Add(-localDefaultNegativeTTL - time.Second)
	}
	s.models.CacheMu.Unlock()

	ctx3 := withLocalDefaultProbe(context.Background())
	got := s.launcherLocalDefault(ctx3, "server", "codex", "codex", nil)
	if got == nil || got.Model != "gpt-6.2-sol" || got.Effort != "high" {
		t.Fatalf("re-probe after negative TTL expiry = %+v", got)
	}
	if probes.Load() != 2 {
		t.Fatalf("probes after negative TTL expiry = %d, want 2", probes.Load())
	}

	// Explicit invalidation clears cached positive entry immediately.
	s.InvalidateLocalDefault("server", "codex")
	if _, hit := s.cachedLocalDefault("server", "codex", "codex"); hit {
		t.Fatal("expected cache miss immediately after InvalidateLocalDefault")
	}

	// Concurrent reads + invalidations must be race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_ = s.launcherLocalDefault(withLocalDefaultProbe(context.Background()), "server", "codex", "codex", nil)
				s.InvalidateLocalDefault("server", "codex")
			}
		}()
	}
	wg.Wait()
}

func TestLauncherLocalDefaultInvalidationOnLauncherChangesAndSharedAgent(t *testing.T) {
	s, f, _ := modelService(t)
	var probes atomic.Int64
	var fail atomic.Bool
	fail.Store(true)

	f.answerNode("codex.settings", func(_ string, _ json.RawMessage) (any, error) {
		probes.Add(1)
		if fail.Load() {
			return nil, errors.New("probe failed")
		}
		return map[string]any{
			"settings": []map[string]any{
				{"key": "model", "value": "gpt-6.2-sol"},
				{"key": "model_reasoning_effort", "value": "high", "default": "medium"},
			},
		}, nil
	})

	// 1. Negative cache via custom launcher ("codex-work") is cleared by InvalidateLauncherListCache.
	if got := s.launcherLocalDefault(withLocalDefaultProbe(context.Background()), "server", "codex-work", "codex", nil); got != nil {
		t.Fatalf("first probe = %+v, want nil", got)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes = %d, want 1", probes.Load())
	}
	if _, hit := s.cachedLocalDefault("server", "codex-work", "codex"); !hit {
		t.Fatal("expected negative cache hit for codex-work")
	}
	s.InvalidateLauncherListCache("server")
	if _, hit := s.cachedLocalDefault("server", "codex-work", "codex"); hit {
		t.Fatal("InvalidateLauncherListCache must clear local default negative cache")
	}

	// 2. Negative cache is also cleared by LaunchersChanged so immediate re-probe succeeds.
	if got := s.launcherLocalDefault(withLocalDefaultProbe(context.Background()), "server", "codex-work", "codex", nil); got != nil {
		t.Fatalf("second failed probe = %+v, want nil", got)
	}
	if probes.Load() != 2 {
		t.Fatalf("probes = %d, want 2", probes.Load())
	}
	fail.Store(false)
	s.LaunchersChanged("server")
	got := s.launcherLocalDefault(withLocalDefaultProbe(context.Background()), "server", "codex", "codex", nil)
	if got == nil || got.Model != "gpt-6.2-sol" {
		t.Fatalf("re-probe after LaunchersChanged = %+v, want gpt-6.2-sol", got)
	}
	if probes.Load() != 3 {
		t.Fatalf("probes = %d, want 3", probes.Load())
	}

	// 3. Shared agent ("codex" + custom "codex-work"): negative entry never shadows a newer positive entry.
	s.InvalidateLocalDefault("server", "codex")
	s.cacheLauncherLocalDefaultNegative("server", "codex")
	s.cacheLauncherLocalDefault(context.Background(), "server", "codex", "codex", &proto.LocalCLIDefault{Model: "gpt-6.2-fresh"})
	if hit, ok := s.cachedLocalDefault("server", "codex-work", "codex"); !ok || hit == nil || hit.Model != "gpt-6.2-fresh" {
		t.Fatalf("codex-work after positive codex fill = %+v (hit=%v), want gpt-6.2-fresh", hit, ok)
	}

	// 4. Positive entry cached under custom launcher name ("codex-work") is invalidated by agent "codex",
	// and newer agent-level entry supersedes older launcher-level entry.
	s.cacheLauncherLocalDefault(context.Background(), "server", "codex-work", "codex", &proto.LocalCLIDefault{Model: "gpt-old"})
	s.models.CacheMu.Lock()
	s.models.LocalDefaultsAt["server\x00codex-work"] = time.Now().Add(-2 * time.Second)
	s.models.CacheMu.Unlock()
	s.cacheLauncherLocalDefault(context.Background(), "server", "codex", "codex", &proto.LocalCLIDefault{Model: "gpt-newer"})
	if hit, ok := s.cachedLocalDefault("server", "codex-work", "codex"); !ok || hit == nil || hit.Model != "gpt-newer" {
		t.Fatalf("codex-work should see newer agent entry, got %+v (hit=%v)", hit, ok)
	}
	s.InvalidateLocalDefault("server", "codex")
	if hit, ok := s.cachedLocalDefault("server", "codex-work", "codex"); ok {
		t.Fatalf("InvalidateLocalDefault(server, codex) missed custom launcher codex-work: %+v", hit)
	}
}
