package models

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime's own agy launcher starts on that runtime, which holds plan, so a read-only A2A or dispatch start may use it
// (#24499). A pane or PATH launcher, a Persona entry without a managed provider, and a shell definition that shadows the
// runtime's launcher do not count.
func TestRuntimeRunsAgyLauncher(t *testing.T) {
	acp := proto.LauncherEnvelope{Name: "agy", Agent: "agy", Source: "antigravity"}
	for _, tc := range []struct {
		name string
		list []proto.LauncherEnvelope
		want bool
	}{
		{"the runtime's own", []proto.LauncherEnvelope{acp}, true},
		{"PATH wrapper", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "path"}}, false},
		{"login shell", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "zshrc"}}, false},
		{"Persona entry without a managed provider", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "persona"}}, false},
		{"a runtime launcher of another kind", []proto.LauncherEnvelope{{Name: "agy", Agent: "codex", Source: "dsh"}}, false},
		{"shadowed by a shell definition", []proto.LauncherEnvelope{acp, {Name: "agy", Agent: "agy", Source: "shell"}}, false},
		{"another name", []proto.LauncherEnvelope{{Name: "agy-2", Agent: "agy", Source: "antigravity"}}, false},
	} {
		if got := runtimeRuns(tc.list, "agy") && !shellLauncherShadows(tc.list, "agy"); got != tc.want {
			t.Errorf("%s: runtime runs it = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFormatLaunchFailureRefusalHelper(t *testing.T) {
	var offers []launch.ModelOffer
	for i := 1; i <= 11; i++ {
		id := domaintest.Ok(t, launch.ParseModelID("synth-model-"+strconv.Itoa(i)))
		b := launch.NewModelOfferBuilder(id).WithEfforts(
			launch.NewEffortList([]launch.Effort{launch.EffortLow(), launch.EffortHigh()}),
			opt.None[launch.Effort](),
		)
		if i == 2 {
			b = b.WithWire(launch.EdgeTierBridgedExperimental(), opt.None[launch.ModelID](), launch.EffortWireCLIFlag())
		}
		offers = append(offers, domaintest.Ok(t, b.Build()))
	}
	alt := launch.NewExecAlternative(
		domaintest.Ok(t, launch.ParseRuntimeName("codex")),
		domaintest.Ok(t, launch.ParseChannelName("gw-alt")),
		launch.EdgeTierBridgedExperimental(),
	)
	cands := domaintest.Ok(t, launch.NewModelCandidatesBuilder(launch.CatalogStateKnown(), launch.ModelPolicyFixed()).
		WithOffers(launch.NewModelOfferList(offers)).
		WithAlternatives(launch.NewExecAlternativeList([]launch.ExecAlternative{alt})).
		Build())

	_, notFound := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("nonexistent-model")), opt.None[launch.Effort](), cands))
	if notFound == nil {
		t.Fatal("expected model_not_found failure")
	}
	zhErr := FormatLaunchFailure(notFound, i18n.ZhHans).Error()
	for _, want := range []string{"nonexistent-model", "synth-model-1 (low/high)", "synth-model-2 (low/high; 兼容桥（实验）)", "还有 3 个，用 a2a_sessions 查", "codex / gw-alt (兼容桥（实验）)"} {
		if !strings.Contains(zhErr, want) {
			t.Errorf("zh refusal missing %q:\n%s", want, zhErr)
		}
	}
	if strings.Contains(zhErr, "synth-model-9") {
		t.Errorf("zh refusal exceeded 8-model cap:\n%s", zhErr)
	}

	enErr := FormatLaunchFailure(notFound, i18n.En).Error()
	if !strings.Contains(enErr, "3 more (check with a2a_sessions)") || !strings.Contains(enErr, "compatibility bridge (experimental)") {
		t.Errorf("en refusal = %q", enErr)
	}

	_, ambigPrefix := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("synth-model")), opt.None[launch.Effort](), cands))
	if ambigPrefix == nil {
		t.Fatal("expected model_ambiguous for prefix synth-model")
	}
	ambigErr := FormatLaunchFailure(ambigPrefix, i18n.ZhHans).Error()
	if !strings.Contains(ambigErr, "对应多个模型") || !strings.Contains(ambigErr, "还有 3 个，用 a2a_sessions 查") {
		t.Errorf("ambiguous refusal = %q", ambigErr)
	}
}
