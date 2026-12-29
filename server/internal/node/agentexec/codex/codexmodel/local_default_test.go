package codexmodel_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

func TestCodexEffortReconciliationAndLocalDefault(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := `{"models":[
		{"slug":"gpt-5.5","display_name":"GPT-5.5","visibility":"list","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]},
		{"slug":"gpt-6.2-sol","display_name":"GPT-6.2 Sol","visibility":"list","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}
	]}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "model = \"gpt-6.2-sol\"\nmodel_reasoning_effort = \"low\"\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	models := codexmodel.ReadHomeModels(codexDir)
	if len(models) != 2 || models[0].Default || !models[1].Default || models[1].DefaultEffort != "low" {
		t.Fatalf("expected config.toml model_reasoning_effort to reconcile cache default effort, got %+v", models)
	}

	local := codexmodel.LocalDefault(codexDir, nil)
	if local == nil || local.Model != "gpt-6.2-sol" || local.ModelName != "GPT-6.2 Sol" || local.Effort != "low" ||
		local.OriginFile != "~/.codex/config.toml" || local.SettingsTarget != "codex" || local.Warning != "" {
		t.Fatalf("unexpected codex local default: %+v", local)
	}

	// Unsupported config.toml effort falls back to model's supported default instead of advertising invalid effort.
	cfgUnsupported := "model = \"gpt-6.2-sol\"\nmodel_reasoning_effort = \"medium\"\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(cfgUnsupported), 0o600); err != nil {
		t.Fatal(err)
	}
	models = codexmodel.ReadHomeModels(codexDir)
	if models[1].DefaultEffort != "high" {
		t.Fatalf("expected unsupported effort to keep model default high, got %+v", models[1])
	}

	// Invalid model in config.toml surfaces IgnoredModel, SuggestedModel, and Warning in LocalCLIDefault.
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := codexmodel.LocalDefault(codexDir, nil)
	if broken == nil || broken.IgnoredModel != "GPT-6.2 Sol" || broken.SuggestedModel != "gpt-6.2-sol" ||
		!strings.Contains(broken.Warning, "gpt-6.2-sol") || broken.OriginFile != "~/.codex/config.toml" {
		t.Fatalf("unexpected broken codex local default: %+v", broken)
	}
}
