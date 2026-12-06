package models

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// One row per model (#10365): the rows of one launcher that run the same model with the same window fold into one, the
// concrete model's on a gateway provider; Default, other routes and other windows stay apart.
func TestFoldModels(t *testing.T) {
	plain := []proto.AgentModel{
		{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
		{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5"},
		{ID: "fable", Name: "Fable 5.2", Resolved: "claude-fable-5-2"},
		{ID: "sonnet", Name: "Sonnet 5.5", Resolved: "claude-sonnet-5-5"},
		{ID: "haiku", Name: "Haiku 5.5", Resolved: "claude-haiku-5-5"},
	}
	for _, c := range []struct {
		name     string
		models   []proto.AgentModel
		concrete bool
		declared []proto.ProviderModel
		want     []string
	}{
		{"a gateway provider: the four aliases are the concrete model's row", gatewayCatalog(), true, nil, []string{
			"default Default (recommended) → claude-opus-5-5",
			"claude-opus-5-5 Opus 5.5 [opus fable sonnet haiku]",
			"kiro/claude-opus-5-5 Opus 5.5",
		}},
		{"a shell launcher on that gateway: the first alias is the row", gatewayCatalog(), false, nil, []string{
			"default Default (recommended) → claude-opus-5-5",
			"opus Opus 5.5 → claude-opus-5-5 [fable sonnet haiku]",
			"kiro/claude-opus-5-5 Opus 5.5",
		}},
		{"plain claude: aliases of different models stay", plain, false, nil, rowsText(plain)},
		{"a 1M window is another row", []proto.AgentModel{
			{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5"},
			{ID: "opus[1m]", Name: "Opus 5.5 (1M context)", Resolved: "claude-opus-5-5[1m]"},
			{ID: "claude-opus-5-5[1m]", Name: "claude-opus-5-5[1m]"},
		}, true, nil, []string{
			"opus Opus 5.5 → claude-opus-5-5",
			"claude-opus-5-5[1m] Opus 5.5 (1M context) [opus[1m]]",
		}},
		{"declared 1M: the provider's entry runs as [1m] too", []proto.AgentModel{
			{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5[1m]"},
			{ID: "sonnet", Name: "Opus 5.5", Resolved: "claude-opus-5-5[1m]"},
			{ID: "claude-opus-5-5", Name: "claude-opus-5-5"},
		}, true, []proto.ProviderModel{{ID: "claude-opus-5-5", ContextWindow: 1000000}}, []string{
			"claude-opus-5-5 Opus 5.5 → claude-opus-5-5[1m] [opus sonnet]",
		}},
		{"declared 200K: the [1m] spelling is another window", []proto.AgentModel{
			{ID: "glm-5", Name: "GLM 5"},
			{ID: "opus", Name: "GLM 5", Resolved: "glm-5[1m]"},
		}, true, []proto.ProviderModel{{ID: "glm-5", ContextWindow: 200000}}, []string{
			"glm-5 GLM 5",
			"opus GLM 5 → glm-5[1m]",
		}},
		{"opusplan runs two models: its own row", []proto.AgentModel{
			{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5"},
			{ID: "opusplan", Name: "Opus Plan Mode", Resolved: "claude-opus-5-5"},
		}, false, nil, []string{
			"opus Opus 5.5 → claude-opus-5-5",
			"opusplan Opus Plan Mode → claude-opus-5-5",
		}},
		{"typed IDs never fold", []proto.AgentModel{
			{ID: "gw/x", Name: "gw/x"},
			{ID: "gw/x", Name: "gw/x", Custom: true},
		}, true, nil, []string{"gw/x gw/x", "gw/x gw/x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := slices.Clone(c.models)
			got := rowsText(foldModels(in, c.concrete, c.declared))
			if !slices.Equal(got, c.want) {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			if !slices.EqualFunc(in, c.models, func(a, b proto.AgentModel) bool { return a.ID == b.ID && a.Name == b.Name }) {
				t.Fatal("the list given was changed")
			}
		})
	}

	// The folded row keeps the first member's description and the efforts of the first that has any.
	got := foldModels(gatewayCatalog(), true, nil)[1]
	if got.Description != "Custom Opus model (claude-opus-5-5)" || fmt.Sprint(got.Efforts) != "[low medium high]" || got.DefaultEffort != "high" {
		t.Fatalf("folded row: %+v", got)
	}
	reordered := gatewayCatalog()
	reordered[1], reordered[4] = reordered[4], reordered[1] // haiku first, without efforts
	if got := foldModels(reordered, true, nil)[1]; got.ID != "claude-opus-5-5" || fmt.Sprint(got.Efforts) != "[low medium high]" ||
		fmt.Sprint(got.Aliases) != "[haiku fable sonnet opus]" {
		t.Fatalf("another order: %+v", got)
	}
}

// Rows of one list that still read the same are told apart by the route their ID goes through; the one without keeps
// the plain name, Default and rows with names of their own are left alone.
func TestRouteNames(t *testing.T) {
	modelList := foldModels(gatewayCatalog(), true, nil)
	modelList = append(modelList, proto.AgentModel{ID: "anthropic/claude-fable-5-2", Name: "Fable 5.2"})
	for _, c := range []struct {
		lang i18n.Lang
		want string
	}{{i18n.En, "Opus 5.5 (kiro)"}, {i18n.ZhHans, "Opus 5.5（kiro）"}, {i18n.Ja, "Opus 5.5（kiro）"}} {
		got := slices.Clone(modelList)
		routeNames(got, c.lang)
		if got[2].Name != c.want || got[1].Name != "Opus 5.5" || got[0].Name != "Default (recommended)" || got[3].Name != "Fable 5.2" {
			t.Fatalf("%s: %v", c.lang, rowsText(got))
		}
	}
}

// A gateway that lists a model both undated and as its one dated snapshot (claude-haiku-4-5 and
// claude-haiku-4-5-20251001) lists one model twice: one row, named by the undated id, the snapshot kept as an alias.
// With two snapshots the undated name runs only one of them, so nothing folds.
func TestFoldModelsDatedSnapshot(t *testing.T) {
	for _, c := range []struct {
		name     string
		models   []proto.AgentModel
		concrete bool
		declared []proto.ProviderModel
		want     []string
	}{
		{"an undated id and its one snapshot", []proto.AgentModel{
			{ID: "claude-haiku-4-5", Name: "Haiku 4.5"},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
		}, false, nil, []string{"claude-haiku-4-5 Haiku 4.5 [claude-haiku-4-5-20251001]"}},
		{"the undated id names the row whichever comes first", []proto.AgentModel{
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
			{ID: "claude-haiku-4-5", Name: "claude-haiku-4-5"},
		}, true, nil, []string{"claude-haiku-4-5 Haiku 4.5 [claude-haiku-4-5-20251001]"}},
		{"a tier alias resolving to the snapshot joins the row", []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
			{ID: "haiku", Name: "Haiku 4.5", Resolved: "claude-haiku-4-5-20251001"},
			{ID: "claude-haiku-4-5", Name: "Haiku 4.5"},
		}, true, nil, []string{
			"default Default (recommended) → claude-opus-5-5",
			"claude-haiku-4-5 Haiku 4.5 → claude-haiku-4-5-20251001 [haiku]",
		}},
		{"two snapshots: none folds", []proto.AgentModel{
			{ID: "claude-sonnet-4-5-20250929", Name: "Sonnet 4.5"},
			{ID: "claude-sonnet-4-5-20251201", Name: "Sonnet 4.5"},
			{ID: "claude-sonnet-4-5", Name: "Sonnet 4.5"},
		}, true, nil, []string{
			"claude-sonnet-4-5-20250929 Sonnet 4.5",
			"claude-sonnet-4-5-20251201 Sonnet 4.5",
			"claude-sonnet-4-5 Sonnet 4.5",
		}},
		{"a snapshot without its undated id stays", []proto.AgentModel{
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
			{ID: "claude-opus-5-5", Name: "Opus 5.5"},
		}, true, nil, []string{"claude-haiku-4-5-20251001 Haiku 4.5", "claude-opus-5-5 Opus 5.5"}},
		{"other routes and windows stay apart", []proto.AgentModel{
			{ID: "kiro/claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
			{ID: "claude-haiku-4-5[1m]", Name: "Haiku 4.5 (1M context)"},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
		}, true, nil, []string{
			"kiro/claude-haiku-4-5-20251001 Haiku 4.5",
			"claude-haiku-4-5[1m] Haiku 4.5 (1M context)",
			"claude-haiku-4-5-20251001 Haiku 4.5",
		}},
		// the node looks a snapshot's window up by its own ID (providerModel): one declared only for the undated ID
		// leaves the snapshot on Claude Code's own window, another window than the 1M row's
		{"a window declared only for the undated id stays its own", []proto.AgentModel{
			{ID: "claude-haiku-4-5[1m]", Name: "Haiku 4.5 (1M context)"},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
		}, true, []proto.ProviderModel{{ID: "claude-haiku-4-5", ContextWindow: 1000000}}, []string{
			"claude-haiku-4-5[1m] Haiku 4.5 (1M context)",
			"claude-haiku-4-5-20251001 Haiku 4.5",
		}},
		{"a snapshot declared with the same window joins the row", []proto.AgentModel{
			{ID: "claude-haiku-4-5[1m]", Name: "Haiku 4.5 (1M context)"},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
		}, true, []proto.ProviderModel{
			{ID: "claude-haiku-4-5", ContextWindow: 1000000},
			{ID: "claude-haiku-4-5-20251001", ContextWindow: 1000000},
		}, []string{
			"claude-haiku-4-5[1m] Haiku 4.5 (1M context) [claude-haiku-4-5-20251001]",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := rowsText(foldModels(slices.Clone(c.models), c.concrete, c.declared))
			if !slices.Equal(got, c.want) {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}
