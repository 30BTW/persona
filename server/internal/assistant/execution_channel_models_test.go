//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func syntheticMultiProtocolChannel() storedChannel {
	return storedChannel{
		Name:        "relaygate",
		DisplayName: "RelayGate",
		BaseURL:     "https://relaygate.example.test",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages, API: true},
			{Protocol: proto.ProtocolOpenAIResponses},
			{Protocol: proto.ProtocolGeminiNative},
		},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{
			{
				Canonical:     "claude-opus-5-5",
				Name:          "Claude Opus 5.5",
				Family:        "claude",
				Efforts:       []string{"low", "medium", "high", "xhigh", "max"},
				DefaultEffort: "high",
				Edges:         []proto.ChannelEdge{{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative}},
			},
			{
				Canonical:     "claude-sonnet-5-5",
				Name:          "Claude Sonnet 5.5",
				Family:        "claude",
				Efforts:       []string{"low", "medium", "high"},
				DefaultEffort: "high",
				Edges: []proto.ChannelEdge{
					{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative},
					{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeBridgedExperimental},
				},
			},
			{
				Canonical:     "gpt-6.2-sol",
				Name:          "GPT-6.2 Sol",
				Family:        "gpt",
				Efforts:       []string{"low", "medium", "high", "xhigh"},
				DefaultEffort: "high",
				Edges:         []proto.ChannelEdge{{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeNative}},
			},
			{
				Canonical:     "gemini-4-neon",
				Name:          "Gemini 4 Neon",
				Family:        "gemini",
				Efforts:       []string{"low", "medium", "high", "xhigh"},
				DefaultEffort: "high",
				Edges: []proto.ChannelEdge{
					{Protocol: proto.ProtocolGeminiNative, Tier: proto.EdgeNative},
					{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeBridgedStable},
				},
			},
			{
				Canonical: "gemini-4-argon",
				Name:      "Gemini 4 Argon",
				Family:    "gemini",
				Edges:     []proto.ChannelEdge{{Protocol: proto.ProtocolGeminiNative, Tier: proto.EdgeNative}},
			},
		},
		AliasNames: []channelAliasName{
			{Runtime: "claude", Name: "relaygate"},
			{Runtime: "codex", Name: "relaygate-codex"},
			{Runtime: "agy", Name: "agy-relaygate"},
			{API: "messages", Name: "relaygate_api"},
		},
	}
}

func TestStoredChannelAliasFiltersProviderModelsByProtocol(t *testing.T) {
	ch := syntheticMultiProtocolChannel()
	caps := mergeRuntimeCaps(builtinRuntimeCaps(), nil)
	byAlias := map[string][]string{}
	for _, run := range ch.runs(caps) {
		al := ch.alias(run)
		ids := make([]string, 0, len(al.Models))
		for _, m := range al.Models {
			ids = append(ids, m.ID)
		}
		byAlias[al.Name] = ids
	}

	want := map[string][]string{
		"relaygate":       {"claude-opus-5-5", "claude-sonnet-5-5", "gemini-4-neon"},
		"relaygate-codex": {"claude-sonnet-5-5", "gpt-6.2-sol"},
		"agy-relaygate":   {"gemini-4-neon", "gemini-4-argon"},
		"relaygate_api":   {"claude-opus-5-5", "claude-sonnet-5-5", "gemini-4-neon"},
	}
	for name, wantIDs := range want {
		if !slices.Equal(byAlias[name], wantIDs) {
			t.Errorf("alias %q models = %v, want %v", name, byAlias[name], wantIDs)
		}
	}
}

func TestAskLauncherModelsFiltersAndMarksChannelEdges(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	ch := syntheticMultiProtocolChannel()
	if err := s.store().PutSetting(ctx, execChannelsKey, []storedChannel{ch}); err != nil {
		t.Fatalf("seed channel catalog: %v", err)
	}

	// Simulate a node whose Codex CLI returns cross-protocol models from the gateway's /v1/models
	// and whose Claude CLI returns its default + native rows before the hub appends channel models.
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		switch req.Name {
		case "relaygate":
			return proto.LauncherModels{
				Agent: "claude",
				Models: []proto.AgentModel{
					{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
					{ID: "claude-opus-5-5", Name: "Opus 5.5"},
					{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol"},
					{ID: "gemini-4-argon", Name: "Gemini 4 Argon"},
				},
			}, nil
		case "relaygate-codex":
			return proto.LauncherModels{
				Agent: "codex",
				Models: []proto.AgentModel{
					{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Default: true},
					{ID: "claude-opus-5-5", Name: "claude-opus-5-5", Description: "Served through the RelayGate gateway."},
					{ID: "claude-sonnet-5-5", Name: "claude-sonnet-5-5", Description: "Served through the RelayGate gateway."},
					{ID: "gemini-4-neon", Name: "gemini-4-neon", Description: "Served through the RelayGate gateway."},
					{ID: "gemini-4-argon", Name: "gemini-4-argon", Description: "Served through the RelayGate gateway."},
				},
			}, nil
		default:
			t.Fatalf("unexpected launcher %q", req.Name)
			return nil, nil
		}
	})

	claudeRes, err := s.askLauncherModels(ctx, "server", "relaygate", false)
	if err != nil {
		t.Fatalf("askLauncherModels(relaygate): %v", err)
	}
	claudeByID := map[string]proto.AgentModel{}
	for _, m := range claudeRes.Models {
		claudeByID[m.ID] = m
	}
	if _, ok := claudeByID["gpt-6.2-sol"]; ok {
		t.Errorf("claude alias leaked incompatible GPT model: %+v", claudeRes.Models)
	}
	if _, ok := claudeByID["gemini-4-argon"]; ok {
		t.Errorf("claude alias leaked incompatible Gemini model: %+v", claudeRes.Models)
	}
	if got := claudeByID["claude-opus-5-5"].EdgeTier; got != "" {
		t.Errorf("native claude-opus-5-5 EdgeTier = %q, want empty", got)
	}
	if got := claudeByID["gemini-4-neon"].EdgeTier; got != proto.EdgeBridgedStable {
		t.Errorf("bridged gemini-4-neon EdgeTier = %q, want %q", got, proto.EdgeBridgedStable)
	}
	if _, ok := claudeByID["default"]; !ok {
		t.Errorf("default entry should be preserved")
	}

	codexRes, err := s.askLauncherModels(ctx, "server", "relaygate-codex", false)
	if err != nil {
		t.Fatalf("askLauncherModels(relaygate-codex): %v", err)
	}
	codexByID := map[string]proto.AgentModel{}
	for _, m := range codexRes.Models {
		codexByID[m.ID] = m
	}
	for _, forbidden := range []string{"claude-opus-5-5", "gemini-4-neon", "gemini-4-argon"} {
		if _, ok := codexByID[forbidden]; ok {
			t.Errorf("codex alias leaked incompatible model %q: %+v", forbidden, codexRes.Models)
		}
	}
	if got := codexByID["gpt-6.2-sol"].EdgeTier; got != "" {
		t.Errorf("native gpt-6.2-sol EdgeTier = %q, want empty", got)
	}
	if got := codexByID["claude-sonnet-5-5"].EdgeTier; got != proto.EdgeBridgedExperimental {
		t.Errorf("bridged claude-sonnet-5-5 EdgeTier = %q, want %q", got, proto.EdgeBridgedExperimental)
	}
}

func TestApplyChannelModelEdgesUpgradesLegacyBindingsChannel(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	legacy := storedChannel{
		Name:        "legacy-relay",
		DisplayName: "Legacy Relay",
		BaseURL:     "https://legacy-relay.example.invalid",
		LegacyBindings: []proto.LegacyChannelBinding{
			{Runtime: "claude", Alias: "legacy-relay"},
		},
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5", Name: "Claude Opus 5.5", Family: "claude"},
		},
	}
	if err := s.store().PutSetting(ctx, execChannelsKey, []storedChannel{legacy}); err != nil {
		t.Fatalf("seed legacy channel catalog: %v", err)
	}
	res := s.applyChannelModelEdges(ctx, "legacy-relay", proto.LauncherModels{
		Agent: "claude",
		Models: []proto.AgentModel{
			{ID: "default", Name: "Default (recommended)", Resolved: "claude-opus-5-5", Default: true},
			{ID: "claude-opus-5-5", Name: "Opus 5.5"},
		},
	})
	found := false
	for _, m := range res.Models {
		if m.ID == "claude-opus-5-5" {
			found = true
			if m.EdgeTier != "" {
				t.Errorf("legacy native claude-opus-5-5 EdgeTier = %q, want empty", m.EdgeTier)
			}
		}
	}
	if !found {
		t.Fatalf("legacy bindings-only channel dropped listed model: %+v", res.Models)
	}
}
