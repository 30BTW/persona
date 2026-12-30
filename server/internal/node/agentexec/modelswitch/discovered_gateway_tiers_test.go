package modelswitch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveDiscoveredClaudeEnv(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, "profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	absDir := func(value, h string) (string, bool) {
		if filepath.IsAbs(value) {
			return value, true
		}
		return "", false
	}
	settings := map[string]map[string]string{
		filepath.Join(profile, "settings.json"): {"CLAUDE_CODE_EFFORT_LEVEL": "low"},
		filepath.Join(home, "own.json"):         {"ANTHROPIC_DEFAULT_FABLE_MODEL": "custom-fable"},
	}
	readEnv := func(path string) (map[string]string, error) {
		if m, ok := settings[path]; ok {
			return m, nil
		}
		return nil, os.ErrNotExist
	}
	shell := map[string]string{"CLAUDE_CONFIG_DIR": profile, "CLAUDE_CODE_EFFORT_LEVEL": "max", "ANTHROPIC_MODEL": "removed"}
	probeEnv := map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "high"}
	env, known := ResolveDiscoveredClaudeEnv(shell, probeEnv, []string{"ANTHROPIC_MODEL"}, home, "", absDir, readEnv)
	if !known || env["CLAUDE_CODE_EFFORT_LEVEL"] != "low" || env["ANTHROPIC_MODEL"] != "" {
		t.Fatalf("effective profile env: %v (known %v)", env, known)
	}
	if shell["ANTHROPIC_MODEL"] != "removed" || probeEnv["CLAUDE_CODE_EFFORT_LEVEL"] != "high" {
		t.Fatal("mutated caller maps")
	}
	parsed, err := ParseClaudeDefaultSettingsJSON([]byte(`{"model":"chosen","env":{"CLAUDE_CODE_EFFORT_LEVEL":"max"}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := ConfiguredClaudeModelDefault(parsed, nil, env, nil, []proto.AgentModel{{ID: "chosen", Efforts: []string{"low", "max"}}})
	if got[0].DefaultEffort != "max" {
		t.Fatalf("explicit settings env lost precedence: %+v", got)
	}
	if env, known := ResolveDiscoveredClaudeEnv(shell, probeEnv, []string{"ANTHROPIC_MODEL", "CLAUDE_CONFIG_DIR"}, home, "", absDir, readEnv); !known || env["CLAUDE_CODE_EFFORT_LEVEL"] != "high" {
		t.Fatalf("unset config dir read another profile: %v (known %v)", env, known)
	}
	if _, known := ResolveDiscoveredClaudeEnv(nil, probeEnv, nil, home, "", absDir, readEnv); known {
		t.Fatal("nil shell env treated as complete")
	}
	if _, known := ResolveDiscoveredClaudeEnv(shell, map[string]string{"CLAUDE_CONFIG_DIR": "relative-profile"}, nil, home, "", absDir, readEnv); known {
		t.Fatal("relative config dir treated as complete")
	}
	if _, known := ResolveDiscoveredClaudeEnv(shell, probeEnv, nil, home, filepath.Join(home, "missing.json"), absDir, readEnv); known {
		t.Fatal("unreadable explicit settings treated as complete")
	}
	ownEnv, known := ResolveDiscoveredClaudeEnv(shell, probeEnv, nil, home, filepath.Join(home, "own.json"), absDir, readEnv)
	if !known || ownEnv["ANTHROPIC_DEFAULT_FABLE_MODEL"] != "custom-fable" {
		t.Fatalf("explicit own settings not merged: %v (known %v)", ownEnv, known)
	}
	if picked := PickOwnSettings([]string{"--settings", "/a.json", "--settings=/b.json", "--", "--settings", "/c.json"}, "/d.json"); picked != "/b.json" {
		t.Fatalf("PickOwnSettings = %q, want /b.json", picked)
	}
	if picked := PickOwnSettings(nil, "/d.json"); picked != "/d.json" {
		t.Fatalf("PickOwnSettings fallback = %q, want /d.json", picked)
	}
}

func tierRowIDs(models []proto.AgentModel) []string {
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestFilterDiscoveredGatewayTiers(t *testing.T) {
	singleModelCatalog := func() []proto.AgentModel {
		return []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "custom-model-a", Default: true},
			{ID: "opus", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "sonnet", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "haiku", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
		}
	}

	t.Run("single-model custom gateway drops unconfigured fable fallback", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":             "http://127.0.0.1:18080",
			"ANTHROPIC_MODEL":                "custom-model-a",
			"ANTHROPIC_DEFAULT_OPUS_MODEL":   "custom-model-a",
			"ANTHROPIC_DEFAULT_SONNET_MODEL": "custom-model-a",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "custom-model-a",
		}
		in := singleModelCatalog()
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "opus", "sonnet", "haiku"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
		if len(in) != 5 {
			t.Fatal("input slice was mutated")
		}
	})

	t.Run("partial tiers unset drops every unconfigured built-in tier including 1m variants and future 5th tier", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":           "https://gateway.example.com/v1",
			"ANTHROPIC_MODEL":              "custom-pro",
			"ANTHROPIC_DEFAULT_OPUS_MODEL": "custom-pro",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "custom-pro", Default: true},
			{ID: "opus", Name: "custom-pro", Resolved: "custom-pro"},
			{ID: "sonnet", Name: "Sonnet", Resolved: "claude-sonnet-5-5"},
			{ID: "sonnet[1m]", Name: "Sonnet (1M context)", Resolved: "claude-sonnet-5-5[1m]"},
			{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-5-5"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			{ID: "opusplan", Name: "Opus Plan Mode", Resolved: "claude-opus-5-5"},
			// Hypothetical future 5th built-in Claude Code tier alias.
			{ID: "nova", Name: "Nova", Resolved: "claude-nova-6-0"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "opus"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("explicitly configured tiers including fable and future tier are preserved", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":             "https://gateway.example.com",
			"ANTHROPIC_MODEL":                "vendor/pro",
			"ANTHROPIC_DEFAULT_OPUS_MODEL":   "vendor/pro",
			"ANTHROPIC_DEFAULT_SONNET_MODEL": "vendor/mid",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "vendor/fast",
			"ANTHROPIC_DEFAULT_FABLE_MODEL":  "claude-fable-5-2",
			"ANTHROPIC_DEFAULT_NOVA_MODEL":   "claude-nova-6-0",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "vendor/pro", Default: true},
			{ID: "opus", Name: "vendor/pro", Resolved: "vendor/pro"},
			{ID: "sonnet", Name: "vendor/mid", Resolved: "vendor/mid"},
			{ID: "haiku", Name: "vendor/fast", Resolved: "vendor/fast"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			{ID: "nova", Name: "Nova", Resolved: "claude-nova-6-0"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "opus", "sonnet", "haiku", "fable", "nova"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("multiple distinct configured tiers preserve configured tiers and drop only unset tier", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":             "https://gateway.example.com",
			"ANTHROPIC_DEFAULT_OPUS_MODEL":   "vendor/strong",
			"ANTHROPIC_DEFAULT_SONNET_MODEL": "vendor/balanced",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "vendor/light",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "vendor/strong", Default: true},
			{ID: "opus", Name: "vendor/strong", Resolved: "vendor/strong"},
			{ID: "sonnet", Name: "vendor/balanced", Resolved: "vendor/balanced"},
			{ID: "haiku", Name: "vendor/light", Resolved: "vendor/light"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "opus", "sonnet", "haiku"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("official Anthropic API never drops any tier", func(t *testing.T) {
		for _, base := range []string{"", "https://api.anthropic.com", "https://api.anthropic.com/v1"} {
			env := map[string]string{
				"ANTHROPIC_BASE_URL":             base,
				"ANTHROPIC_MODEL":                "claude-opus-5-5",
				"ANTHROPIC_DEFAULT_OPUS_MODEL":   "claude-opus-5-5",
				"ANTHROPIC_DEFAULT_SONNET_MODEL": "claude-sonnet-5-5",
			}
			in := []proto.AgentModel{
				{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
				{ID: "opus", Name: "Opus", Resolved: "claude-opus-5-5"},
				{ID: "sonnet", Name: "Sonnet", Resolved: "claude-sonnet-5-5"},
				{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-5-5"},
				{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			}
			got := filterDiscoveredGatewayTiers(env, in)
			if len(got) != len(in) {
				t.Fatalf("base=%q: got %v, want all %d rows", base, tierRowIDs(got), len(in))
			}
		}
	})

	t.Run("passthrough custom relay with no model env vars keeps all tiers", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":   "https://relay.example.com",
			"ANTHROPIC_AUTH_TOKEN": "tok",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
			{ID: "opus", Name: "Opus", Resolved: "claude-opus-5-5"},
			{ID: "sonnet", Name: "Sonnet", Resolved: "claude-sonnet-5-5"},
			{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-5-5"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		if len(got) != len(in) {
			t.Fatalf("passthrough relay dropped tiers: got %v, want %v", tierRowIDs(got), tierRowIDs(in))
		}
	})

	t.Run("gateway concrete catalog containing the claude model keeps both concrete row and tier", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":             "https://relay.example.com",
			"ANTHROPIC_MODEL":                "custom-model-a",
			"ANTHROPIC_DEFAULT_OPUS_MODEL":   "custom-model-a",
			"ANTHROPIC_DEFAULT_SONNET_MODEL": "custom-model-a",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "custom-model-a",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "custom-model-a", Default: true},
			{ID: "opus", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "sonnet", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "haiku", Name: "custom-model-a", Resolved: "custom-model-a"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			{ID: "claude-fable-5-2", Name: "Fable 5.2", Description: "From gateway"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "opus", "sonnet", "haiku", "fable", "claude-fable-5-2"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("gateway concrete claude model without tier alias is never dropped", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL": "https://relay.example.com",
			"ANTHROPIC_MODEL":    "custom-model-a",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "custom-model-a", Default: true},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			{ID: "claude-sonnet-5-5", Name: "Sonnet 5.5", Description: "From gateway"},
			{ID: "vendor/claude-opus-5-5", Name: "Opus 5.5", Description: "From gateway"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "claude-sonnet-5-5", "vendor/claude-opus-5-5"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("haiku covered by ANTHROPIC_SMALL_FAST_MODEL stays", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL":         "https://gateway.example.com",
			"ANTHROPIC_MODEL":            "custom-model-a",
			"ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-5-5",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "custom-model-a", Default: true},
			{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-5-5"},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "haiku"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("resolved model declared in ANTHROPIC_MODEL keeps matching unconfigured tier", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL": "https://gateway.example.com",
			"ANTHROPIC_MODEL":    "claude-fable-5-2[1m]",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "claude-fable-5-2[1m]", Default: true},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2"},
			{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-5-5"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "fable"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("default and custom rows are never dropped", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL": "https://gateway.example.com",
			"ANTHROPIC_MODEL":    "custom-model-a",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default", Resolved: "claude-fable-5-2", Default: true},
			{ID: "fable", Name: "Fable", Resolved: "claude-fable-5-2", Custom: true},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "fable"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})

	t.Run("non-versioned claude-like custom gateway model is preserved", func(t *testing.T) {
		env := map[string]string{
			"ANTHROPIC_BASE_URL": "https://gateway.example.com",
			"ANTHROPIC_MODEL":    "custom-model-a",
		}
		in := []proto.AgentModel{
			{ID: "default", Name: "Default", Resolved: "custom-model-a", Default: true},
			{ID: "fable", Name: "Custom", Resolved: "claude-compat-router"},
		}
		got := filterDiscoveredGatewayTiers(env, in)
		want := []string{"default", "fable"}
		if !slices.Equal(tierRowIDs(got), want) {
			t.Fatalf("got %v, want %v", tierRowIDs(got), want)
		}
	})
}
