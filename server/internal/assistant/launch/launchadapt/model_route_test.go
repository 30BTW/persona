package launchadapt_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func modelRouteInput(runtime, model string, protocol proto.WireProtocol, channels ...proto.ChannelSupply) assistantwire.LaunchResolveInput {
	machine := proto.MachineReadiness{Machine: "alpha", Known: true, Online: true, Runtimes: []string{runtime}}
	facts := assistantwire.LaunchFactsSnapshot{
		Runtimes: []proto.RuntimeCapability{{Runtime: runtime, Managed: true, Protocols: []proto.WireProtocol{protocol}}},
		Channels: slices.Clone(channels),
		Caller:   assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	for i := range facts.Channels {
		ch := &facts.Channels[i]
		machine.Channels = append(machine.Channels, ch.Name)
		if ch.Kind == proto.ChannelNative {
			ch.Runtime = runtime
		} else {
			ch.Endpoints = []proto.WireProtocol{protocol}
			facts.Aliases = append(facts.Aliases, proto.LauncherAlias{Launcher: ch.Name + "-" + runtime, Spec: proto.ExecutionSpec{Runtime: runtime, Channel: ch.Name}})
		}
		facts.PairCatalogs = append(facts.PairCatalogs, assistantwire.LaunchPairCatalogInput{
			Machine: machine.Machine, Runtime: runtime, Channel: ch.Name, Supply: *ch,
			Known: len(ch.Models) > 0 || ch.ModelPolicy.Mode == proto.ModelPolicyFixed,
		})
	}
	facts.Machines = []proto.MachineReadiness{machine}
	return assistantwire.LaunchResolveInput{
		Draft: assistantwire.LaunchDraftInput{Machine: machine.Machine, Runtime: runtime, Model: model},
		Facts: facts,
	}
}

func TestExplicitModelPrefersNativeOverUnlistedGateway(t *testing.T) {
	pass := &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough}
	native := proto.ChannelSupply{Name: "native:codex", Kind: proto.ChannelNative, ModelPolicy: pass}
	gateway := proto.ChannelSupply{Name: "gateway", Kind: proto.ChannelManaged, ModelPolicy: pass,
		Models: []proto.ChannelModel{{Canonical: "vendor/gpt-old", Edges: []proto.ChannelEdge{{Tier: proto.EdgeBridgedStable}}}}}
	in := modelRouteInput("codex", "gpt-new", proto.ProtocolOpenAIResponses, gateway, native)
	got := domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Channel != native.Name || got.LegacyLauncher != "codex" || got.WireModel != in.Draft.Model {
		t.Fatalf("want the native launcher with the original ID, got %+v", got)
	}

	in.Draft.Channel = gateway.Name
	got = domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Channel != gateway.Name || got.LegacyLauncher != "gateway-codex" || got.WireModel != in.Draft.Model {
		t.Fatalf("explicit gateway lost its passthrough model: %+v", got)
	}
	in = modelRouteInput("codex", "gpt-new", proto.ProtocolOpenAIResponses, gateway)
	got = domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Channel != gateway.Name || got.WireModel != in.Draft.Model {
		t.Fatalf("sole gateway no longer passes the ID through: %+v", got)
	}
}

// The minimized counterexample has two unread catalogs. It must hold both
// when every pair is deferred and when placement compares separate machines.
func TestExplicitModelUnknownCatalogs(t *testing.T) {
	pass := &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough}
	native := proto.ChannelSupply{Name: "native:codex", Kind: proto.ChannelNative, ModelPolicy: pass}
	gateway := proto.ChannelSupply{Name: "a-a", Kind: proto.ChannelManaged, ModelPolicy: pass}
	in := modelRouteInput("codex", "gpt-new", proto.ProtocolOpenAIResponses, gateway, native)
	got := domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Channel != native.Name {
		t.Fatalf("unknown catalogs selected %s", got.Channel)
	}
	in.Facts.DeferUnhealthyRefusal = true
	for _, ch := range in.Facts.Channels {
		in.Facts.Unhealthy = append(in.Facts.Unhealthy, assistantwire.LaunchMachineFlagInput{
			Machine: "alpha", Runtime: "codex", Channel: ch.Name, Deferrable: true,
		})
	}
	got = domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Channel != native.Name {
		t.Fatalf("deferred fallback selected %s", got.Channel)
	}

	in = modelRouteInput("codex", "gpt-new", proto.ProtocolOpenAIResponses, gateway, native)
	in.Draft.Machine = ""
	in.Facts.Machines[0].Channels = []string{gateway.Name}
	in.Facts.Machines = append(in.Facts.Machines, proto.MachineReadiness{
		Machine: "beta", Known: true, Online: true, Runtimes: []string{"codex"}, Channels: []string{native.Name},
	})
	in.Facts.PairCatalogs[1].Machine = "beta"
	got = domaintest.Ok(t, launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if got.Machine != "beta" || got.Channel != native.Name {
		t.Fatalf("flexible placement selected %s on %s", got.Channel, got.Machine)
	}
}

func TestExplicitModelRouteOrdering(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rt := rapid.SampledFrom([]struct {
			name, model string
			protocol    proto.WireProtocol
		}{
			{"codex", "gpt-new", proto.ProtocolOpenAIResponses},
			{"claude", "claude-new", proto.ProtocolAnthropicMessages},
			{"agy", "gemini-new", proto.ProtocolGeminiNative},
		}).Draw(t, "runtime")
		var channels []proto.ChannelSupply
		want := ""
		best := 5
		names := []string{
			proto.NativeChannel(rt.name),
			"a-" + rapid.StringMatching("[a-z]{1,8}").Draw(t, "early"),
			"z-" + rapid.StringMatching("[a-z]{1,8}").Draw(t, "late"),
		}
		for i, name := range names {
			if i != 1 && rapid.Bool().Draw(t, "absent") {
				continue
			}
			mode := rapid.SampledFrom([]proto.ModelPolicyMode{proto.ModelPolicyFixed, proto.ModelPolicyPassthrough}).Draw(t, "policy")
			ch := proto.ChannelSupply{Name: name, Kind: proto.ChannelManaged, ModelPolicy: &proto.ModelPolicy{Mode: mode}}
			if i == 0 {
				ch.Kind = proto.ChannelNative
			}
			id := rapid.SampledFrom([]string{"", "vendor/other", "vendor/" + rt.model + "-old", rt.model}).Draw(t, "offer")
			tiers := []proto.EdgeTier{proto.EdgeNative, proto.EdgeBridgedStable, proto.EdgeBridgedExperimental}
			edge := rapid.IntRange(0, 2).Draw(t, "edge")
			if id != "" {
				ch.Models = []proto.ChannelModel{{Canonical: id, Edges: []proto.ChannelEdge{{Tier: tiers[edge]}}}}
				if rapid.Bool().Draw(t, "declare family") {
					ch.Models[0].Family = strings.TrimSuffix(rt.model, "-new")
				}
			}
			channels = append(channels, ch)
			// Ordered classes: listed by protocol fidelity, then native and other
			// passthrough. Fixed misses cannot serve this ID.
			rank := edge
			if id != rt.model {
				if mode == proto.ModelPolicyFixed {
					continue
				}
				rank = 4
				if ch.Kind == proto.ChannelNative {
					rank = 3
				}
			}
			if rank < best || rank == best && name < want {
				best, want = rank, name
			}
		}
		for range 2 {
			in := modelRouteInput(rt.name, rt.model, rt.protocol, channels...)
			got, failure := outcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
			if want == "" {
				if failure == nil || launchadapt.InspectFailure(failure).Code != assistantwire.LaunchFailModelNotFound {
					t.Fatalf("expected a fixed catalog refusal, got %+v, %v", got, failure)
				}
			} else if failure != nil || got.Channel != want || got.Runtime != rt.name || got.WireModel != rt.model {
				t.Fatalf("want %s with %s, got %+v, %v", want, rt.model, got, failure)
			}
			slices.Reverse(channels)
		}
	})
}
