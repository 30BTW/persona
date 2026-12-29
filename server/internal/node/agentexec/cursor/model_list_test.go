package cursor

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelList(t *testing.T) {
	raw := "\x1b[2mAvailable models\x1b[22m\n\n" +
		"\x1b[36mauto\x1b[39m \x1b[2m- Auto\x1b[22m \x1b[2m(default)\x1b[22m\n" +
		"gpt-6.2-sol-low - GPT-6.2 Sol Low\n" +
		"\x1b[32mgpt-6.2-sol-high\x1b[39m \x1b[2m- GPT-6.2 Sol High\x1b[22m \x1b[2m(current)\x1b[22m\n" +
		"gpt-6.2-sol-xhigh - GPT-6.2 Sol Extra High\n" +
		"gpt-6.2-sol-low-fast - GPT-6.2 Sol Low Fast\u200b\u200b\n" +
		"gpt-6.2-sol-high-fast - GPT-6.2 Sol High Fast\u200b\u200b\n" +
		"gpt-5.3-codex-low - Codex 5.3 Low\n" +
		"gpt-5.3-codex - Codex 5.3\n" +
		"gpt-5.3-codex-high - Codex 5.3 High\n" +
		"gpt-5.5-low - GPT-5.5 1M Low\n" +
		"gpt-5.5-extra-high - GPT-5.5 1M Extra High\n" +
		"singleton-high - Singleton High\n" +
		"sonnet-4-thinking - Claude 4 Sonnet (Thinking)\n" +
		"bare-model-id (default)\n" +
		"gpt-6.2-sol-high - Duplicate ignored\n" +
		"--bad-flag - Ignored\n\n" +
		"Tip: use --model <id> (or /model <id> in interactive mode) to switch.\n"
	got, err := modelList([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{
		"auto", "gpt-6.2-sol", "gpt-6.2-sol-fast", "gpt-5.3-codex",
		"gpt-5.5", "singleton-high", "sonnet-4-thinking", "bare-model-id",
	}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %+v, want %d rows", got, len(wantIDs))
	}
	for i, id := range wantIDs {
		if got[i].ID != id {
			t.Fatalf("row %d ID = %q, want %q (%+v)", i, got[i].ID, id, got[i])
		}
	}
	// Folded standard row preserves current default, clean name, efforts, effort_options, and concrete mapping.
	sol := got[1]
	wantSolOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-6.2-sol-low"},
		{ID: "high", Model: "gpt-6.2-sol-high"},
		{ID: "xhigh", Model: "gpt-6.2-sol-xhigh"},
	}
	if sol.Name != "GPT-6.2 Sol" || !sol.Default || sol.DefaultEffort != "high" ||
		!slices.Equal(sol.Efforts, []string{"low", "high", "xhigh"}) ||
		!slices.Equal(sol.EffortOptions, wantSolOpts) ||
		sol.EffortModels["xhigh"] != "gpt-6.2-sol-xhigh" {
		t.Fatalf("unexpected folded sol row: %+v", sol)
	}
	// Fast track folds separately with "Fast" preserved in the display name.
	solFast := got[2]
	wantFastOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-6.2-sol-low-fast"},
		{ID: "high", Model: "gpt-6.2-sol-high-fast"},
	}
	if solFast.Name != "GPT-6.2 Sol Fast" || solFast.Default ||
		!slices.Equal(solFast.Efforts, []string{"low", "high"}) ||
		!slices.Equal(solFast.EffortOptions, wantFastOpts) ||
		solFast.EffortModels["low"] != "gpt-6.2-sol-low-fast" {
		t.Fatalf("unexpected folded sol-fast row: %+v", solFast)
	}
	// Bare base ID alongside level siblings joins as medium.
	codex := got[3]
	wantCodexOpts := []proto.ModelEffortOption{
		{ID: "low", Model: "gpt-5.3-codex-low"},
		{ID: "medium", Model: "gpt-5.3-codex"},
		{ID: "high", Model: "gpt-5.3-codex-high"},
	}
	if codex.Name != "Codex 5.3" || !slices.Equal(codex.Efforts, []string{"low", "medium", "high"}) ||
		!slices.Equal(codex.EffortOptions, wantCodexOpts) ||
		codex.EffortModels["medium"] != "gpt-5.3-codex" {
		t.Fatalf("unexpected folded codex row: %+v", codex)
	}
	// -extra-high normalizes to xhigh.
	if got[4].EffortModels["xhigh"] != "gpt-5.5-extra-high" ||
		!slices.Equal(got[4].EffortOptions, []proto.ModelEffortOption{
			{ID: "low", Model: "gpt-5.5-low"},
			{ID: "xhigh", Model: "gpt-5.5-extra-high"},
		}) {
		t.Fatalf("expected extra-high normalized to xhigh: %+v", got[4])
	}
	// Singleton level-like ID without siblings stays untouched.
	if got[5].Name != "Singleton High" || len(got[5].Efforts) != 0 || len(got[5].EffortOptions) != 0 {
		t.Fatalf("singleton row should not fold: %+v", got[5])
	}

	// Without a "(current)" entry, "(default)" becomes Default.
	defOnly, err := modelList([]byte("Available models\n\nauto - Auto (default)\ncomposer-2.5 - Composer 2.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(defOnly) != 2 || !defOnly[0].Default || defOnly[1].Default {
		t.Fatalf("default fallback: %+v", defOnly)
	}

	for name, bad := range map[string]string{
		"empty":      "Available models\n\n",
		"no account": "No models available for this account.\n",
	} {
		if _, err := modelList([]byte(bad)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
