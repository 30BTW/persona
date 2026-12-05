//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// gatewayCatalog is Claude Code's /model list on a Persona-managed gateway provider whose tiers all name one model, as
// captured live (2026-11-18, Claude Code 2.1.291; IDs, names and resolutions only): every tier alias reads "Opus 5.5",
// and the gateway's own entry for another route of it reads the same.
func gatewayCatalog() []proto.AgentModel {
	return []proto.AgentModel{
		{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
		{ID: "opus", Name: "Opus 5.5", Description: "Custom Opus model (claude-opus-5-5)", Resolved: "claude-opus-5-5", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
		{ID: "fable", Name: "Opus 5.5", Description: "Custom Fable model (claude-opus-5-5)", Resolved: "claude-opus-5-5"},
		{ID: "sonnet", Name: "Opus 5.5", Description: "Custom Sonnet model (claude-opus-5-5)", Resolved: "claude-opus-5-5"},
		{ID: "haiku", Name: "Opus 5.5", Description: "Custom Haiku model (claude-opus-5-5)", Resolved: "claude-opus-5-5"},
		{ID: "kiro/claude-opus-5-5", Name: "Opus 5.5", Description: "From gateway"},
	}
}

// rowsText is a list as one line a row: id, name, what it resolves to and its aliases.
func rowsText(models []proto.AgentModel) []string {
	var out []string
	for _, m := range models {
		s := m.ID + " " + m.Name
		if m.Resolved != "" {
			s += " → " + m.Resolved
		}
		if len(m.Aliases) > 0 {
			s += fmt.Sprintf(" %v", m.Aliases)
		}
		out = append(out, s)
	}
	return out
}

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
	models := foldModels(gatewayCatalog(), true, nil)
	models = append(models, proto.AgentModel{ID: "anthropic/claude-fable-5-2", Name: "Fable 5.2"})
	for _, c := range []struct {
		lang i18n.Lang
		want string
	}{{i18n.En, "Opus 5.5 (kiro)"}, {i18n.ZhHans, "Opus 5.5（kiro）"}, {i18n.Ja, "Opus 5.5（kiro）"}} {
		got := slices.Clone(models)
		routeNames(got, c.lang)
		if got[2].Name != c.want || got[1].Name != "Opus 5.5" || got[0].Name != "Default (recommended)" || got[3].Name != "Fable 5.2" {
			t.Fatalf("%s: %v", c.lang, rowsText(got))
		}
	}
}

// The models route a picker reads (purpose assistant and New Agent alike) folds a gateway provider's list, and every
// spelling folded away still counts as the launcher's: a pick saved as "opus" keeps working (#10365).
func TestGatewayProviderListOneRowPerModel(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gateway-api", BaseURL: "https://gateway.example.com/v1",
		Model: "claude-opus-5-5", Models: []proto.ProviderModel{{ID: "claude-opus-5-5"}}}, DisplayName: "Gateway API"})
	f.agentModels = map[string][]proto.AgentModel{"gateway-api": gatewayCatalog()}
	for i, m := range f.agentModels["gateway-api"] {
		if m.Resolved == "claude-opus-5-5" {
			f.agentModels["gateway-api"][i].ResolvedOffered = true
		}
	}
	want := []string{
		"default Default (recommended) → claude-opus-5-5",
		"claude-opus-5-5 Opus 5.5 [opus fable sonnet haiku]",
		"kiro/claude-opus-5-5 Opus 5.5 (kiro)",
	}
	for _, path := range []string{"/api/v1/machines/server/launchers/gateway-api/models?purpose=assistant", "/api/v1/machines/server/launchers/gateway-api/models",
		"/api/v1/machines/server/launchers/gateway-api/models?purpose=agent.new"} {
		r := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		s.ServeHTTP(r, req.WithContext(i18n.With(req.Context(), i18n.En))) // the hub's middleware sets the request's language
		var res proto.LauncherModels
		if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil || r.Code != 200 {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body.String())
		}
		if got := rowsText(res.Models); !slices.Equal(got, want) {
			t.Fatalf("%s:\n%s", path, strings.Join(got, "\n"))
		}
		if strings.Contains(r.Body.String(), "resolved_offered") {
			t.Fatalf("%s returned internal node catalog metadata", path)
		}
	}
	res, err := s.askLauncherModels(ctx, "server", "gateway-api", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"opus", "fable", "sonnet", "haiku", "claude-opus-5-5", "kiro/claude-opus-5-5"} {
		if !listsModel(res, model) { // Lark's /modelchange, an agent that takes no typed model
			t.Errorf("%s is not listed", model)
		}
		if !s.launcherHasModel(ctx, "server", "gateway-api", model) {
			t.Errorf("%s is not the launcher's", model)
		}
		if err := s.pickedModelRefusal(ctx, "server", "gateway-api", model); err != nil {
			t.Errorf("%s refused: %v", model, err)
		}
	}
	if aliases, def := s.launcherModelResolution(ctx, "server", "gateway-api"); aliases["opus"] != "claude-opus-5-5" || aliases["haiku"] != "claude-opus-5-5" || def != "claude-opus-5-5" {
		t.Fatalf("resolution: %v %q", aliases, def)
	}
	// A saved alias is the launcher's own, not a typed ID to offer again.
	s.rememberCustomModel(ctx, "server", "gateway-api", "sonnet")
	if got := s.customModels(ctx, "server", "gateway-api"); len(got) != 0 {
		t.Fatalf("remembered a folded alias: %v", got)
	}
	// An ID remembered as typed before that is one of the folded spellings now is not listed twice.
	if err := s.putSetting(ctx, launchersCustomModelsKey, []customModel{{Machine: "server", Launcher: "gateway-api", Model: "fable"},
		{Machine: "server", Launcher: "gateway-api", Model: "gw/typed"}}); err != nil {
		t.Fatal(err)
	}
	if got := customIDs(machineModels(t, s, "server", "gateway-api")); fmt.Sprint(got) != "[gw/typed]" {
		t.Fatalf("custom: %v", got)
	}
}

// Which row stands for the folded ones follows the provider's effective gateway: its env's ANTHROPIC_BASE_URL over its
// Base URL. Anthropic's own API keeps the alias as the row (the CLI resolves it there); a shell launcher too.
func TestFoldRepresentativeFollowsTheEffectiveGateway(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	env, err := s.sealKey("# the provider's own endpoint\nexport ANTHROPIC_BASE_URL=\"https://api.anthropic.com\" \n")
	if err != nil {
		t.Fatal(err)
	}
	toGateway, err := s.sealKey("ANTHROPIC_BASE_URL=https://gateway.example.com # its relay")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "official", BaseURL: "https://gateway.example.com", Model: "claude-opus-5-5"}, EnvSealed: env},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "account", Model: "claude-opus-5-5"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "relayed", Model: "claude-opus-5-5"}, EnvSealed: toGateway},
		// A Messages API provider is started as Claude Code too, with the same tier alias rows.
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "messages-gw", Kind: "api", API: "messages", BaseURL: "https://gateway.example.com", Model: "claude-opus-5-5"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "messages-official", Kind: "api", Model: "claude-opus-5-5"}},
	)
	f.agentModels = map[string][]proto.AgentModel{"official": gatewayCatalog(), "account": gatewayCatalog(), "relayed": gatewayCatalog(), "zsh-gw": gatewayCatalog(),
		"messages-gw": gatewayCatalog(), "messages-official": gatewayCatalog()}
	for name, want := range map[string]string{"official": "opus", "account": "opus", "relayed": "claude-opus-5-5", "zsh-gw": "opus",
		"messages-gw": "claude-opus-5-5", "messages-official": "opus"} {
		res, err := s.askLauncherModels(ctx, "server", name, false)
		if err != nil || len(res.Models) != 3 || res.Models[1].ID != want {
			t.Errorf("%s: %v %v", name, rowsText(res.Models), err)
		}
	}
	for _, c := range []struct{ env, want string }{
		{"ANTHROPIC_BASE_URL=https://a.example.com", "https://a.example.com"},
		{"export ANTHROPIC_BASE_URL='https://b.example.com' # note", "https://b.example.com"},
		{"ANTHROPIC_BASE_URL= # none", ""},
		{"ANTHROPIC_BASE_URL=https://c.example.com\nANTHROPIC_BASE_URL=https://d.example.com", "https://d.example.com"},
	} {
		if got, ok := envValue(c.env, "ANTHROPIC_BASE_URL"); !ok || got != c.want {
			t.Errorf("%q: %q %v", c.env, got, ok)
		}
	}
	if _, ok := envValue("OTHER=1", "ANTHROPIC_BASE_URL"); ok {
		t.Error("found a variable the env does not set")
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

// A pick saved under the dated snapshot (or the undated ID) of a folded pair is still the launcher's: listed, accepted
// and not remembered as a typed ID.
func TestDatedSnapshotPickStillSelected(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gateway-api", BaseURL: "https://gateway.example.com/v1",
		Model: "claude-opus-5-5", Models: []proto.ProviderModel{{ID: "claude-opus-5-5"}}}, DisplayName: "Gateway API"})
	f.agentModels = map[string][]proto.AgentModel{"gateway-api": {
		{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
		{ID: "claude-haiku-4-5", Name: "Haiku 4.5"},
		{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5"},
	}}
	res, err := s.askLauncherModels(ctx, "server", "gateway-api", false)
	if err != nil {
		t.Fatal(err)
	}
	var haiku []string
	for _, m := range res.Models {
		if strings.HasPrefix(m.ID, "claude-haiku") || slices.Contains(m.Aliases, "claude-haiku-4-5-20251001") {
			haiku = append(haiku, rowsText([]proto.AgentModel{m})...)
		}
	}
	if !slices.Equal(haiku, []string{"claude-haiku-4-5 Haiku 4.5 [claude-haiku-4-5-20251001]"}) {
		t.Fatalf("haiku rows:\n%s", strings.Join(haiku, "\n"))
	}
	for _, model := range []string{"claude-haiku-4-5", "claude-haiku-4-5-20251001"} {
		if !listsModel(res, model) {
			t.Errorf("%s is not listed", model)
		}
		if !s.launcherHasModel(ctx, "server", "gateway-api", model) {
			t.Errorf("%s is not the launcher's", model)
		}
		if err := s.pickedModelRefusal(ctx, "server", "gateway-api", model); err != nil {
			t.Errorf("%s refused: %v", model, err)
		}
	}
	s.rememberCustomModel(ctx, "server", "gateway-api", "claude-haiku-4-5-20251001")
	if got := s.customModels(ctx, "server", "gateway-api"); len(got) != 0 {
		t.Fatalf("remembered a folded snapshot as typed: %v", got)
	}
}

// Claude Code names its tier aliases by tier only ("Opus", "Opus (1M context)"), so the newest model of a tier did not
// say which it was beside its older versions. The list says which model each runs: the row is named by it. An alias
// pointed at another kind of model, the Default row, opusplan and a row that already names a version keep their names;
// another agent's list is left as it is.
func TestTierAliasRowsNameTheirModel(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.agentModels = map[string][]proto.AgentModel{
		"work": {
			{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
			{ID: "opus", Name: "Opus", Resolved: "claude-opus-5-5"},
			{ID: "opus[1m]", Name: "Opus (1M context)", Resolved: "claude-opus-5-5[1m]"},
			{ID: "sonnet", Name: "Sonnet", Resolved: "gemini-3.5-pro"},
			{ID: "haiku", Name: "Haiku", Resolved: "claude-haiku-4-5-20251001"},
			{ID: "claude-fable-5-2[1m]", Name: "Fable"},
			{ID: "opusplan", Name: "Opus Plan Mode", Resolved: "claude-opus-5-5"},
			{ID: "claude-opus-4-1", Name: "Opus 4.1"},
		},
		"codex-work": {{ID: "opus", Name: "Opus", Resolved: "claude-opus-5-5"}, {ID: "gpt-5.5", Name: "GPT-5.5"}},
	}
	for _, c := range []struct {
		lang i18n.Lang
		want []string
	}{
		{i18n.En, []string{
			"default Default (recommended) → claude-opus-5-5",
			"opus Opus 5.5 → claude-opus-5-5",
			"opus[1m] Opus 5.5 (1M context) → claude-opus-5-5[1m]",
			"sonnet Sonnet → gemini-3.5-pro",
			"haiku Haiku 4.5 → claude-haiku-4-5-20251001",
			"claude-fable-5-2[1m] Fable 5.2 (1M context)",
			"opusplan Opus Plan Mode → claude-opus-5-5",
			"claude-opus-4-1 Opus 4.1",
		}},
		{i18n.ZhHans, []string{
			"default Default (recommended) → claude-opus-5-5",
			"opus Opus 5.5 → claude-opus-5-5",
			"opus[1m] Opus 5.5（1M 上下文） → claude-opus-5-5[1m]", // i18n-ignore: the zh-Hans catalog's text
			"sonnet Sonnet → gemini-3.5-pro",
			"haiku Haiku 4.5 → claude-haiku-4-5-20251001",
			"claude-fable-5-2[1m] Fable 5.2（1M 上下文）", // i18n-ignore: the zh-Hans catalog's text
			"opusplan Opus Plan Mode → claude-opus-5-5",
			"claude-opus-4-1 Opus 4.1",
		}},
	} {
		res, err := s.askLauncherModels(i18n.With(ctx, c.lang), "server", "work", false)
		if err != nil {
			t.Fatal(err)
		}
		if got := rowsText(res.Models); !slices.Equal(got, c.want) {
			t.Fatalf("%s: got\n%s\nwant\n%s", c.lang, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
	res, err := s.askLauncherModels(i18n.With(ctx, i18n.En), "server", "codex-work", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsText(res.Models); !slices.Equal(got, []string{"opus Opus → claude-opus-5-5", "gpt-5.5 GPT-5.5"}) {
		t.Fatalf("codex: %v", got)
	}
}
