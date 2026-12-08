package models

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type readonlyPreflightHost struct{ *applyBindingHost }

func (h readonlyPreflightHost) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	return h.Device(ctx, name)
}

func TestReadonlyCodexUnplacedPreflight(t *testing.T) {
	h := readonlyPreflightHost{newApplyBindingHost(t)}
	h.SetDevices(assistantwire.Device{ID: "box", Online: true})
	if err := h.MemStore().PutSetting(t.Context(), discoveredOptInKey, defaultDiscoveredOptInStore()); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.models.Zshrc = map[string][]proto.Launcher{"box": {{Name: "codex", Agent: "codex", ReadonlyUnsupported: true}}}
	in := assistantwire.LaunchDraftInput{Launcher: "codex", ReadonlyWork: true}
	var refusal *rpc.Error
	if err := c.PreflightUnplacedTask(t.Context(), in, i18n.En); !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" {
		t.Fatalf("unplaced preflight should refuse the known conflict, got %v", err)
	}
}

func TestReadonlyCodexLauncherPreflight(t *testing.T) {
	d := testDecl()
	native := proto.NativeChannel("codex")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "codex"}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: native}})
	machine := d.Machines["m1"]
	machine.Channels = append(machine.Channels, native)
	d.Machines["m1"] = machine
	d.readonlyUnsupported = map[string][]string{"m1": {"gw-codex"}}
	facts := d.factsSnapshot("")
	facts.ModelDefaults = assistantwire.LaunchDefaultsInput{Launcher: "gw-codex"}
	facts.Caller = assistantwire.LaunchCallerInput{Ceiling: "full"}
	in := assistantwire.LaunchResolveInput{Draft: assistantwire.LaunchDraftInput{Machine: "m1", Launcher: "gw-codex", ReadonlyWork: true}, Facts: facts}
	_, fail := kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	err := formatLaunchFailure(fail, i18n.En, in.Draft.Launcher, "", &d)
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" || !strings.HasSuffix(refusal.Message, "launchers: codex") {
		t.Fatalf("unexpected preflight refusal: %v", err)
	}
	in.Draft.Launcher = ""
	wire, fail := kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "codex" {
		t.Fatalf("read-only default selected %+v, %v", wire, fail)
	}
	in.Draft.Launcher, in.Draft.ReadonlyWork = "gw-codex", false
	wire, fail = kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "gw-codex" {
		t.Fatalf("writable request selected %+v, %v", wire, fail)
	}
}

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
