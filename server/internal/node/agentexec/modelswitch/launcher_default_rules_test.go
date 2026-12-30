package modelswitch_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// configuredDefaultCatalog is the same fixture the node root's
// launcher_models_default_test.go uses; it stays duplicated in the domain
// package so the moved rules run without any Node fixture.
func configuredDefaultCatalog() []proto.AgentModel {
	return []proto.AgentModel{
		{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
		{ID: "fable", Name: "Fable alias", Resolved: "claude-fable-5-2[1m]"},
		{ID: "claude-fable-5-2[1m]", Name: "Fable", Efforts: []string{"low", "high", "max"}},
	}
}

// typedClaudeSettings projects the old map-shaped settings fixture into the
// strongly typed port. It is the test-side twin of the node root's
// claudeDefaultSettingsFromMap boundary adapter.
func typedClaudeSettings(raw map[string]any) modelswitch.ClaudeDefaultSettings {
	var s modelswitch.ClaudeDefaultSettings
	if m, ok := raw["model"].(string); ok {
		s.Model = m
	}
	if env, ok := raw["env"].(map[string]any); ok {
		s.Env = map[string]string{}
		for k, v := range env {
			if sv, ok := v.(string); ok {
				s.Env[k] = sv
			}
		}
	}
	if e, ok := raw["effortLevel"].(string); ok {
		s.EffortLevel = e
	}
	if v, present := raw["modelSettings"]; present {
		if perModel, ok := v.(map[string]any); ok {
			s.ModelSettings = map[string]struct{}{}
			for k := range perModel {
				s.ModelSettings[k] = struct{}{}
			}
		} else {
			s.ModelSettingsMalformed = true
		}
	}
	return s
}

func TestConfiguredClaudeModelDefaultPreservesNativeAlias(t *testing.T) {
	catalog := configuredDefaultCatalog()
	before := slices.Clone(catalog)
	got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(map[string]any{"model": "claude-fable-5-2[1m]", "effortLevel": "high"}), claude.SettingsEffortLevels(), nil, nil, catalog)
	if got[0].Default || got[1].Default || !got[2].Default || got[2].DefaultEffort != "high" {
		t.Fatalf("configured default: %+v", got)
	}
	if got[0].ID != "default" || got[0].Resolved != "claude-opus-5-5" || got[0].Name != "Default (recommended)" {
		t.Fatalf("native recommendation was rewritten: %+v", got[0])
	}
	if !reflect.DeepEqual(catalog, before) {
		t.Fatal("changed the input catalog")
	}
	if !slices.Equal(got[2].Efforts, catalog[2].Efforts) {
		t.Fatal("invented model capabilities")
	}
}

func TestConfiguredClaudeModelDefaultLeavesUnknownOrAmbiguousDefaults(t *testing.T) {
	for _, test := range []struct {
		name     string
		settings map[string]any
		catalog  []proto.AgentModel
	}{
		{"no model", map[string]any{"effortLevel": "max"}, configuredDefaultCatalog()},
		{"unlisted model", map[string]any{"model": "not-listed"}, configuredDefaultCatalog()},
		{"invalid model", map[string]any{"model": "not a model"}, configuredDefaultCatalog()},
		{"competing env", map[string]any{"model": "fable", "env": map[string]any{"ANTHROPIC_MODEL": "opus"}}, configuredDefaultCatalog()},
		{"ambiguous aliases", map[string]any{"model": "same-model"}, []proto.AgentModel{{ID: "default", Resolved: "same-model", Default: true}, {ID: "alias", Resolved: "same-model"}}},
		{"duplicate IDs", map[string]any{"model": "same-model"}, []proto.AgentModel{{ID: "same-model", Default: true}, {ID: "same-model"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(test.settings), claude.SettingsEffortLevels(), nil, nil, test.catalog); !reflect.DeepEqual(got, test.catalog) {
				t.Fatalf("uncertain default changed: %+v", got)
			}
		})
	}
}

func TestConfiguredClaudeModelDefaultUsesUniqueResolvedAliasAndSupportedEffort(t *testing.T) {
	catalog := []proto.AgentModel{{ID: "default", Resolved: "recommended", Default: true}, {ID: "chosen", Resolved: "configured-model", Efforts: []string{"low", "high"}, DefaultEffort: "low"}}
	got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(map[string]any{"model": "configured-model", "effortLevel": "max"}), claude.SettingsEffortLevels(), nil, nil, catalog)
	if got[0].Default || !got[1].Default || got[1].DefaultEffort != "low" || got[1].Resolved != "configured-model" {
		t.Fatalf("resolved alias/unsupported effort: %+v", got)
	}
}

func TestConfiguredClaudeModelDefaultKeepsEffortPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, configured, inherited, own, want string
		args                                   []string
	}{
		{name: "configured", configured: "high", want: "high"},
		{name: "inherited environment", configured: "high", inherited: "low", want: "low"},
		{name: "settings environment", configured: "high", inherited: "high", own: "low", args: []string{"--effort", "max"}, want: "low"},
		{name: "command line", configured: "high", args: []string{"--effort=max"}, want: "max"},
		{name: "environment beats command line", configured: "high", inherited: "low", args: []string{"--effort", "max"}, want: "low"},
		{name: "unknown environment keeps native", configured: "high", inherited: "unknown", args: []string{"--effort", "max"}, want: "low"},
		{name: "unsupported environment keeps native", configured: "high", inherited: "xhigh", want: "low"},
		{name: "settings max ignored", configured: "max", want: "low"},
		{name: "settings auto ignored", configured: "auto", want: "low"},
		{name: "prompt flags ignored", configured: "high", args: []string{"--", "--effort", "max"}, want: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := []proto.AgentModel{{ID: "default", Default: true}, {ID: "chosen", Efforts: []string{"low", "high", "max"}, DefaultEffort: "low"}}
			settings := map[string]any{"model": "chosen", "effortLevel": tc.configured}
			if tc.own != "" {
				settings["env"] = map[string]any{"CLAUDE_CODE_EFFORT_LEVEL": tc.own}
			}
			env := map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": tc.inherited}
			got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(settings), claude.SettingsEffortLevels(), env, tc.args, catalog)
			if got[0].Default || !got[1].Default || got[1].DefaultEffort != tc.want {
				t.Fatalf("effective default: %+v, want effort %s", got, tc.want)
			}
			if catalog[1].DefaultEffort != "low" || catalog[1].Default || !catalog[0].Default {
				t.Fatal("mutated the native catalog")
			}
		})
	}
}

func TestConfiguredClaudeModelDefaultKeepsHigherPriorityModels(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
	}{
		{"inherited environment", map[string]string{"ANTHROPIC_MODEL": "other"}, nil},
		{"command flag", nil, []string{"--model", "other"}},
		{"inline command flag", nil, []string{"--model=other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := configuredDefaultCatalog()
			got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(map[string]any{"model": "claude-fable-5-2[1m]"}), claude.SettingsEffortLevels(), tc.env, tc.args, catalog)
			if !reflect.DeepEqual(got, catalog) {
				t.Fatalf("a lower-priority setting replaced the native default: %+v", got)
			}
		})
	}
	// A command-line model wins over a competing environment model, as it does in the actual invocation.
	got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(map[string]any{"model": "claude-fable-5-2[1m]"}), claude.SettingsEffortLevels(),
		map[string]string{"ANTHROPIC_MODEL": "other"}, []string{"--model", "claude-fable-5-2[1m]"}, configuredDefaultCatalog())
	if got[0].Default || !got[2].Default {
		t.Fatalf("environment replaced the command-line model: %+v", got)
	}
}

func TestConfiguredClaudeModelDefaultKeepsPerModelEffort(t *testing.T) {
	for _, tc := range []struct {
		name     string
		perModel any
		env      map[string]string
		args     []string
		want     string
	}{
		{"saved level", map[string]any{"chosen": map[string]any{"effortLevel": "low"}}, nil, nil, "low"},
		{"canonical alias", map[string]any{"claude-fable-5-2": map[string]any{"effortLevel": "low"}}, nil, nil, "low"},
		{"empty map", map[string]any{}, nil, nil, "high"},
		{"unknown format", "unreadable", nil, nil, "low"},
		{"environment wins", map[string]any{"chosen": map[string]any{"effortLevel": "low"}}, map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "max"}, nil, "max"},
		{"command line wins", map[string]any{"chosen": map[string]any{"effortLevel": "low"}}, nil, []string{"--effort", "high"}, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := []proto.AgentModel{{ID: "default", Default: true},
				{ID: "chosen", Resolved: "claude-fable-5-2[1m]", Efforts: []string{"low", "high", "max"}, DefaultEffort: "low"}}
			settings := map[string]any{"model": "chosen", "effortLevel": "high", "modelSettings": tc.perModel}
			got, _ := modelswitch.ConfiguredClaudeModelDefault(typedClaudeSettings(settings), claude.SettingsEffortLevels(), tc.env, tc.args, catalog)
			if got[0].Default || !got[1].Default || got[1].DefaultEffort != tc.want {
				t.Fatalf("per-model effort changed: %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestCodexCatalogConfigOverridePrecedence(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = 'vendor/configured'\nmodel_reasoning_effort = 'high'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, model, effort string
		args                []string
	}{
		{"file", "vendor/configured", "high", nil},
		{"config flags", "vendor/override", "low", []string{"-c", "model=vendor/override", "--config=model_reasoning_effort=low"}},
		{"short model flag", "vendor/flag", "low", []string{"-m", "vendor/flag", "-c", "model=vendor/override", "-c", "model_reasoning_effort=low"}},
		{"inline model flag", "vendor/flag", "high", []string{"--model=vendor/flag"}},
		{"prompt flags", "vendor/configured", "high", []string{"--", "--model", "vendor/flag", "-c", "model=vendor/override"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotHome, model, effort, stamp := modelswitch.CodexCatalogConfig(append([]string{"codex"}, tc.args...), []string{"CODEX_HOME=" + home}, t.TempDir())
			if gotHome != home || model != tc.model || effort != tc.effort || stamp == "" {
				t.Fatalf("resolved model and effort: %q, %q, want %q, %q", model, effort, tc.model, tc.effort)
			}
		})
	}
}

func TestConfiguredCodexModelDefaultPreservesUncertainCatalog(t *testing.T) {
	native := proto.AgentModel{ID: "vendor/native", Default: true}
	custom := proto.AgentModel{ID: "vendor/custom", Efforts: []string{"medium", "high"}, DefaultEffort: "medium"}
	for _, tc := range []struct {
		name, model string
		catalog     []proto.AgentModel
	}{
		{"missing model", "", []proto.AgentModel{native, custom}},
		{"unlisted model", "vendor/unknown", []proto.AgentModel{native, custom}},
		{"invalid model", "bad model", []proto.AgentModel{native, custom}},
		{"duplicate model", custom.ID, []proto.AgentModel{native, custom, custom}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelswitch.ConfiguredCodexModelDefault(tc.model, "high", tc.catalog); !reflect.DeepEqual(got, tc.catalog) {
				t.Fatalf("uncertain default changed: %+v", got)
			}
		})
	}
	catalog := []proto.AgentModel{native, custom}
	got := modelswitch.ConfiguredCodexModelDefault(custom.ID, "unsupported", catalog)
	if got[0].Default || !got[1].Default || got[1].DefaultEffort != custom.DefaultEffort || !reflect.DeepEqual(catalog, []proto.AgentModel{native, custom}) {
		t.Fatalf("unsupported effort or input mutation: %+v (input %+v)", got, catalog)
	}
}

func TestParseClaudeDefaultSettingsJSONToleratesNullEnvAndWrongTypedFields(t *testing.T) {
	t.Run("null env entry does not overwrite inherited env", func(t *testing.T) {
		parsed, err := modelswitch.ParseClaudeDefaultSettingsJSON([]byte(`{
			"model": "chosen",
			"effortLevel": "low",
			"env": {
				"CLAUDE_CODE_EFFORT_LEVEL": null,
				"ANTHROPIC_MODEL": null,
				"NUM": 42,
				"BOOL": true,
				"EMPTY": "",
				"VALID": "ok"
			}
		}`))
		if err != nil {
			t.Fatalf("ParseClaudeDefaultSettingsJSON: %v", err)
		}
		if _, exists := parsed.Env["CLAUDE_CODE_EFFORT_LEVEL"]; exists {
			t.Fatalf("null env entry was stored: %#v", parsed.Env)
		}
		if _, exists := parsed.Env["ANTHROPIC_MODEL"]; exists {
			t.Fatalf("null ANTHROPIC_MODEL was stored: %#v", parsed.Env)
		}
		if _, exists := parsed.Env["NUM"]; exists {
			t.Fatalf("numeric env entry was stored: %#v", parsed.Env)
		}
		if _, exists := parsed.Env["BOOL"]; exists {
			t.Fatalf("bool env entry was stored: %#v", parsed.Env)
		}
		if v, exists := parsed.Env["EMPTY"]; !exists || v != "" {
			t.Fatalf("explicit empty string env entry lost: %#v", parsed.Env)
		}
		if parsed.Env["VALID"] != "ok" {
			t.Fatalf("valid string env entry lost: %#v", parsed.Env)
		}
		inherited := map[string]string{
			"CLAUDE_CODE_EFFORT_LEVEL": "high",
			"ANTHROPIC_MODEL":          "chosen",
		}
		catalog := []proto.AgentModel{
			{ID: "default", Default: true},
			{ID: "chosen", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
		}
		got, selected := modelswitch.ConfiguredClaudeModelDefault(parsed, claude.SettingsEffortLevels(), inherited, nil, catalog)
		if selected != 1 || !got[1].Default || got[1].DefaultEffort != "high" {
			t.Fatalf("null env entry erased inherited effort: selected=%d got=%+v", selected, got)
		}
	})

	t.Run("wrong-typed sibling fields do not discard valid fields", func(t *testing.T) {
		catalog := []proto.AgentModel{
			{ID: "default", Default: true},
			{ID: "chosen", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
		}
		for _, tc := range []struct {
			name       string
			raw        string
			wantModel  string
			wantEffort string
		}{
			{
				name:       "boolean effortLevel keeps valid model and env",
				raw:        `{"model":"chosen","effortLevel":false,"env":{"CLAUDE_CODE_EFFORT_LEVEL":"high"}}`,
				wantModel:  "chosen",
				wantEffort: "high",
			},
			{
				name:       "non-object env keeps valid model and effortLevel",
				raw:        `{"model":"chosen","effortLevel":"high","env":["bad"]}`,
				wantModel:  "chosen",
				wantEffort: "high",
			},
			{
				name:       "null env keeps valid model and effortLevel",
				raw:        `{"model":"chosen","effortLevel":"high","env":null}`,
				wantModel:  "chosen",
				wantEffort: "high",
			},
			{
				name:       "non-string model falls back to valid env.ANTHROPIC_MODEL and effortLevel",
				raw:        `{"model":123,"effortLevel":"high","env":{"ANTHROPIC_MODEL":"chosen"}}`,
				wantModel:  "chosen",
				wantEffort: "high",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				parsed, err := modelswitch.ParseClaudeDefaultSettingsJSON([]byte(tc.raw))
				if err != nil {
					t.Fatalf("ParseClaudeDefaultSettingsJSON(%s): %v", tc.raw, err)
				}
				got, selected := modelswitch.ConfiguredClaudeModelDefault(parsed, claude.SettingsEffortLevels(), nil, nil, catalog)
				if selected != 1 || !got[1].Default || got[1].ID != tc.wantModel || got[1].DefaultEffort != tc.wantEffort {
					t.Fatalf("selected=%d got=%+v, want model=%s effort=%s", selected, got, tc.wantModel, tc.wantEffort)
				}
			})
		}
	})

	t.Run("explicit null or non-object modelSettings is marked malformed", func(t *testing.T) {
		for _, raw := range []string{
			`{"model":"chosen","effortLevel":"high","modelSettings":null}`,
			`{"model":"chosen","effortLevel":"high","modelSettings":"bad"}`,
			`{"model":"chosen","effortLevel":"high","modelSettings":[]}`,
		} {
			parsed, err := modelswitch.ParseClaudeDefaultSettingsJSON([]byte(raw))
			if err != nil {
				t.Fatalf("ParseClaudeDefaultSettingsJSON(%s): %v", raw, err)
			}
			if !parsed.ModelSettingsMalformed {
				t.Fatalf("raw=%s: expected ModelSettingsMalformed=true, got %+v", raw, parsed)
			}
		}
		absent, err := modelswitch.ParseClaudeDefaultSettingsJSON([]byte(`{"model":"chosen","effortLevel":"high"}`))
		if err != nil || absent.ModelSettingsMalformed || absent.ModelSettings != nil {
			t.Fatalf("absent modelSettings: %+v (%v)", absent, err)
		}
	})
}
