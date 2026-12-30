//go:build !node_shard || node_launcher

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func configuredDefaultCatalog() []proto.AgentModel {
	return []proto.AgentModel{
		{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
		{ID: "fable", Name: "Fable alias", Resolved: "claude-fable-5-2[1m]"},
		{ID: "claude-fable-5-2[1m]", Name: "Fable", Efforts: []string{"low", "high", "max"}},
	}
}

func TestClaudeModelDiscoveryProjectsOwnSettingsDefault(t *testing.T) {
	skipPOSIXOnWindows(t, "Claude shell launcher model discovery")
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	n.dir = t.TempDir()
	settings := filepath.Join(home, "profile.json")
	if err := os.WriteFile(settings, []byte(`{"model":"claude-fable-5-2[1m]","effortLevel":"high"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	current := testDiscovery.settings
	if current == nil {
		current = map[string]string{}
	}
	current["mine"] = settings
	tkSetDiscoverySettings(current)
	writeExecutable(t, filepath.Join(home, "bin", "claude"), "#!/bin/sh\nread line\nprintf '%s\\n' '"+
		`{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[`+
		`{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)"},`+
		`{"value":"claude-fable-5-2[1m]","resolvedModel":"claude-fable-5-2[1m]","displayName":"Fable","supportsEffort":true,"supportedEffortLevels":["low","high","max"]}]}}}`+"'\n")
	got, err := modelsOf(context.Background(), n, "mine", "claude")
	if err != nil || len(got) != 2 || got[0].Default || got[0].Resolved != "claude-opus-5-5" || !got[1].Default || got[1].DefaultEffort != "high" {
		t.Fatalf("discovery: %+v (%v)", got, err)
	}
	// The probe's differential Env excludes an inherited shell variable. That variable still beats effortLevel.
	t.Setenv("CLAUDE_CODE_EFFORT_LEVEL", "low")
	inherited, err := modelsOf(context.Background(), n, "mine", "claude")
	if err != nil || !inherited[1].Default || inherited[1].DefaultEffort != "low" {
		t.Fatalf("inherited shell effort: %+v (%v)", inherited, err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("mine() { command claude --model claude-opus-5-5 \"$@\"; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	overridden, err := modelsOf(context.Background(), n, "mine", "claude")
	if err != nil || !overridden[0].Default || overridden[1].Default {
		t.Fatalf("settings replaced a known command-line model: %+v (%v)", overridden, err)
	}
	// A plain Claude launcher has no own settings; account recommendations stay intact.
	plain, err := modelsOf(context.Background(), n, "claude", "claude")
	if err != nil || !plain[0].Default || plain[1].Default {
		t.Fatalf("plain Claude: %+v (%v)", plain, err)
	}
}

func TestLocalCLIDefaultClaudeMaxWarningAndManagedExclusion(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"),
		[]byte(`{"model":"claude-fable-5-2[1m]","effortLevel":"max"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	n.setManaged([]proto.ManagedLauncher{{Name: "managed-claude", Model: "claude-opus-5-5"}})

	got := localDefault(n, "claude", "claude", configuredDefaultCatalog())
	if got == nil || got.Model != "claude-fable-5-2[1m]" || got.ModelName != "Fable" || got.Effort != "" ||
		got.OriginFile != "~/.claude/settings.json" || got.SettingsTarget != "claude" || got.Warning == "" {
		t.Fatalf("unexpected claude local default: %+v", got)
	}
	if strings.Contains(got.OriginFile, home) {
		t.Fatalf("OriginFile must never leak absolute host path: %q", got.OriginFile)
	}
	if managed := localDefault(n, "claude", "managed-claude", configuredDefaultCatalog()); managed != nil {
		t.Fatalf("managed launcher must not inherit unmanaged local CLI default, got %+v", managed)
	}
}

func TestCodexModelDiscoveryProjectsConfiguredDefault(t *testing.T) {
	skipPOSIXOnWindows(t, "Codex shell launcher model discovery")
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	codexHome := n.codexHome()
	config := filepath.Join(codexHome, "config.toml")
	writeFile(t, config, "model = 'vendor/custom'\nmodel_reasoning_effort = 'high'\n")
	t.Setenv("CODEX_HOME", codexHome)
	cli := filepath.Join(home, "bin", "codex")
	writeExecutable(t, cli, "#!/bin/sh\nread -r line\necho '{\"id\":1,\"result\":{}}'\nread -r line\nread -r line\nprintf '{\"id\":2,\"result\":{\"data\":%s}}\\n' \"$(cat \"$HOME/catalog.json\")\"\n")
	writeFile(t, filepath.Join(home, "catalog.json"), `[{"model":"vendor/native","isDefault":true,"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]},{"model":"vendor/custom","defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]}]`)

	check := func(launcher, model, effort string) {
		t.Helper()
		got, err := n.launcherModels(context.Background(), launcher, "codex", false)
		if err != nil || len(got.Models) != 2 {
			t.Fatalf("%s: %+v (%v)", launcher, got, err)
		}
		for _, entry := range got.Models {
			if entry.Default != (entry.ID == model) || entry.Default && entry.DefaultEffort != effort {
				t.Fatalf("%s: %+v, want default %s with effort %s", launcher, got.Models, model, effort)
			}
		}
	}
	check("codex", "vendor/custom", "high")
	writeFile(t, config, "model = 'vendor/custom'\nmodel_reasoning_effort = 'medium'\n")
	check("codex", "vendor/custom", "medium")
	writeFile(t, config, "model = 'vendor/native'\nmodel_reasoning_effort = 'high'\n")
	check("codex", "vendor/native", "high")

	customHome := filepath.Join(home, "profile")
	writeFile(t, filepath.Join(customHome, "config.toml"), "model = 'vendor/custom'\nmodel_reasoning_effort = 'high'\n")
	writeFile(t, filepath.Join(home, ".zshrc"), "mine() { CODEX_HOME=\"$HOME/profile\" command codex \"$@\"; }\nfixed() { CODEX_HOME=\"$HOME/profile\" command codex -c model=vendor/custom -c model_reasoning_effort=medium --model vendor/native \"$@\"; }\n")
	check("mine", "vendor/custom", "high")
	check("fixed", "vendor/native", "medium")
	writeFile(t, filepath.Join(customHome, "config.toml"), "model = 'vendor/custom'\nmodel_reasoning_effort = 'medium'\n")
	check("mine", "vendor/custom", "medium")

	oldCLI := codexAppCLI
	codexAppCLI = func() (string, error) { return cli, nil }
	t.Cleanup(func() { codexAppCLI = oldCLI })
	check(codexAppLauncher, "vendor/native", "high")
	writeFile(t, config, "model = 'vendor/custom'\nmodel_reasoning_effort = 'high'\n")
	check(codexAppLauncher, "vendor/custom", "high")

	writeFile(t, filepath.Join(home, "catalog.json"), "[]")
	writeFile(t, filepath.Join(codexHome, "models_cache.json"), `{"models":[{"model":"vendor/native","display_name":"Cached Native","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"}]},{"model":"vendor/custom"}]}`)
	writeFile(t, config, "model = 'vendor/native'\nmodel_reasoning_effort = 'medium'\n")
	check("codex", "vendor/native", "medium")
	check(codexAppLauncher, "vendor/native", "medium")
}

func TestDiscoveredClaudeGatewayFiltersUnconfiguredBuiltinTiers(t *testing.T) {
	skipPOSIXOnWindows(t, "discovered Claude shell launcher model filtering")
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, t.TempDir()
	writeExecutable(t, filepath.Join(home, "bin", "claude"), `#!/bin/sh
read -r line
def="${ANTHROPIC_MODEL:-claude-opus-5-5}"; opus="${ANTHROPIC_DEFAULT_OPUS_MODEL:-claude-opus-5-5}"
sonnet="${ANTHROPIC_DEFAULT_SONNET_MODEL:-claude-sonnet-5-5}"; haiku="${ANTHROPIC_DEFAULT_HAIKU_MODEL:-claude-haiku-5-5}"
fable="${ANTHROPIC_DEFAULT_FABLE_MODEL:-claude-fable-5-2}"; extra=""
[ -n "$FAKE_GATEWAY_MODELS" ] && extra=",$FAKE_GATEWAY_MODELS"
printf '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","resolvedModel":"%s","displayName":"Default (recommended)"},{"value":"opus","resolvedModel":"%s","displayName":"%s"},{"value":"sonnet","resolvedModel":"%s","displayName":"%s"},{"value":"haiku","resolvedModel":"%s","displayName":"%s"},{"value":"fable","resolvedModel":"%s","displayName":"%s"}%s]}}}\n' \
  "$def" "$opus" "$opus" "$sonnet" "$sonnet" "$haiku" "$haiku" "$fable" "$fable" "$extra"
`)
	writeFile(t, filepath.Join(home, ".zshrc"), strings.Join([]string{
		`gw_single() { ANTHROPIC_BASE_URL=http://127.0.0.1:18080 ANTHROPIC_MODEL=example-pro ANTHROPIC_DEFAULT_OPUS_MODEL=example-pro ANTHROPIC_DEFAULT_SONNET_MODEL=example-pro ANTHROPIC_DEFAULT_HAIKU_MODEL=example-pro command claude "$@"; }`,
		`gw_partial() { ANTHROPIC_BASE_URL=https://gateway.example.com ANTHROPIC_MODEL=example-pro ANTHROPIC_DEFAULT_OPUS_MODEL=example-pro command claude "$@"; }`,
		`gw_multi() { ANTHROPIC_BASE_URL=https://gateway.example.com ANTHROPIC_MODEL=example-pro ANTHROPIC_DEFAULT_OPUS_MODEL=example-pro ANTHROPIC_DEFAULT_SONNET_MODEL=example-mid ANTHROPIC_DEFAULT_HAIKU_MODEL=example-fast command claude "$@"; }`,
		`gw_fable_set() { ANTHROPIC_BASE_URL=https://gateway.example.com ANTHROPIC_MODEL=example-pro ANTHROPIC_DEFAULT_OPUS_MODEL=example-pro ANTHROPIC_DEFAULT_SONNET_MODEL=example-pro ANTHROPIC_DEFAULT_HAIKU_MODEL=example-pro ANTHROPIC_DEFAULT_FABLE_MODEL=example-fable command claude "$@"; }`,
		`gw_relay() { ANTHROPIC_BASE_URL=https://relay.example.com ANTHROPIC_AUTH_TOKEN=tok command claude "$@"; }`,
		`gw_offers_fable() { ANTHROPIC_BASE_URL=https://relay.example.com ANTHROPIC_MODEL=example-pro ANTHROPIC_DEFAULT_OPUS_MODEL=example-pro ANTHROPIC_DEFAULT_SONNET_MODEL=example-pro ANTHROPIC_DEFAULT_HAIKU_MODEL=example-pro FAKE_GATEWAY_MODELS='{"value":"claude-fable-5-2","resolvedModel":"claude-fable-5-2","displayName":"Fable 5.2","description":"From gateway"}' command claude "$@"; }`,
		`official_api() { ANTHROPIC_BASE_URL=https://api.anthropic.com ANTHROPIC_MODEL=claude-opus-5-5 ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-5-5 command claude "$@"; }`,
		`official_default() { ANTHROPIC_MODEL=claude-opus-5-5 command claude "$@"; }`, "",
	}, "\n"))
	shellLaunchersOf(t, proto.Launcher{Name: "gw_single"}, proto.Launcher{Name: "gw_partial"}, proto.Launcher{Name: "gw_multi"},
		proto.Launcher{Name: "gw_fable_set"}, proto.Launcher{Name: "gw_relay"}, proto.Launcher{Name: "gw_offers_fable"},
		proto.Launcher{Name: "official_api"}, proto.Launcher{Name: "official_default"})
	n.setManaged([]proto.ManagedLauncher{{Name: "managed_gw", Agent: "claude", BaseURL: "https://gateway.example.com", Model: "example-pro"}})
	for _, tc := range []struct{ launcher, want string }{
		{"gw_single", "default,opus,sonnet,haiku"}, {"gw_partial", "default,opus"}, {"gw_multi", "default,opus,sonnet,haiku"},
		{"gw_fable_set", "default,opus,sonnet,haiku,fable"}, {"gw_relay", "default,opus,sonnet,haiku,fable"},
		{"gw_offers_fable", "default,opus,sonnet,haiku,fable,claude-fable-5-2"}, {"official_api", "default,opus,sonnet,haiku,fable"},
		{"official_default", "default,opus,sonnet,haiku,fable"}, {"claude", "default,opus,sonnet,haiku,fable"},
	} {
		models, err := modelsOf(context.Background(), n, tc.launcher, "claude")
		if err != nil {
			t.Fatalf("models of %s: %v", tc.launcher, err)
		}
		if got := strings.Join(modelIDs(models), ","); got != tc.want {
			t.Fatalf("%s: got %s, want %s", tc.launcher, got, tc.want)
		}
	}
}
