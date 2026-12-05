//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func tierCatalogService(t *testing.T, models map[string][]proto.AgentModel) (*Service, *fakeHub) {
	t.Helper()
	s, f := pickerService(t, map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m0", Candidates: []TierCandidate{
			{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"},
		}},
	})
	f.agentModels = models
	return s, f
}

func TestTierCandidatesUseNonEmptyModelCatalogs(t *testing.T) {
	t.Run("a removed first model falls through to the next candidate", func(t *testing.T) {
		s, _ := tierCatalogService(t, map[string][]proto.AgentModel{
			"fast":   {{ID: "m0-removed"}},
			"claude": {{ID: "m1"}},
		})
		pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 1 || pick.Tier.Launcher != "claude" || pick.Tier.Model != "m1" ||
			!pick.Checks[0].ModelRejected || pick.Checks[0].Available || !pick.Checks[1].Available {
			t.Fatalf("pick: %+v", pick)
		}
	})

	t.Run("an alias is accepted under the launcher's resolved spelling", func(t *testing.T) {
		s, f := pickerService(t, map[string]ModelTier{
			"dev": {Launcher: "fast", Model: "m0[1m]", Candidates: []TierCandidate{
				{Launcher: "fast", Model: "m0[1m]"}, {Launcher: "claude", Model: "m1"},
			}},
		})
		f.agentModels = map[string][]proto.AgentModel{"fast": {{ID: "m0"}}, "claude": {{ID: "m1"}}}
		pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 0 || pick.Tier.Model != "m0" {
			t.Fatalf("pick: %+v", pick)
		}
	})

	t.Run("an empty catalog stays unknown", func(t *testing.T) {
		s, _ := tierCatalogService(t, nil)
		pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 0 || pick.Checks[0].ModelRejected {
			t.Fatalf("an unknown catalog became proof of removal: %+v", pick)
		}
	})

	t.Run("all configured models rejected gives a diagnostic", func(t *testing.T) {
		s, _ := tierCatalogService(t, map[string][]proto.AgentModel{
			"fast":   {{ID: "other"}},
			"claude": {{ID: "another"}},
		})
		_, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server"})
		if err == nil || !strings.Contains(err.Error(), "dev") || !strings.Contains(err.Error(), "fast/m0") ||
			!strings.Contains(err.Error(), "claude/m1") {
			t.Fatalf("diagnostic: %v", err)
		}
	})

	t.Run("a catalog refusal never falls back to the unlisted model", func(t *testing.T) {
		s, f := tierCatalogService(t, map[string][]proto.AgentModel{
			"fast": {{ID: "other"}},
		})
		f.launcherList = []proto.Launcher{{Name: "fast"}} // claude is absent: its refusal is health, not a catalog
		pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Candidate != 1 || !pick.Checks[0].ModelRejected || pick.Checks[1].ModelRejected {
			t.Fatalf("mixed exhaustion selected a refused model: %+v", pick)
		}
	})
}

func TestTierExplicitOverridesBeforeModelValidation(t *testing.T) {
	s, _ := tierCatalogService(t, map[string][]proto.AgentModel{
		"fast": {{ID: "canonical"}},
	})

	ctx, slot := withTierStart(context.Background(), "server")
	params := map[string]any{"tier": "dev", "model": "canonical"}
	if err := s.applyStartTier(ctx, params); err != nil {
		t.Fatal(err)
	}
	if params["model"] != "canonical" || slot.pick == nil || slot.pick.Candidate != 0 {
		t.Fatalf("explicit model was not applied through the catalog check: %v %+v", params, slot.pick)
	}

	ctx, slot = withTierStart(context.Background(), "server")
	params = map[string]any{"tier": "dev", "launcher": "other", "model": "not-catalogued"}
	if err := s.applyStartTier(ctx, params); err != nil {
		t.Fatal(err)
	}
	if slot.pick != nil || params["launcher"] != "other" || params["model"] != "not-catalogued" {
		t.Fatalf("an explicit launcher did not bypass the tier: %v %+v", params, slot.pick)
	}
}

func TestExplicitLauncherBypassesTierCatalogInAgentStarts(t *testing.T) {
	newService := func(t *testing.T) (*Service, *fakeHub) {
		t.Helper()
		s, f := pickerService(t, map[string]ModelTier{
			"dev": {Launcher: "fast", Model: "gone-0", Candidates: []TierCandidate{
				{Launcher: "fast", Model: "gone-0"}, {Launcher: "claude", Model: "gone-1"},
			}},
		})
		f.launcherList = []proto.Launcher{{Name: "fast"}, {Name: "claude"}, {Name: "own"}}
		f.agentModels = map[string][]proto.AgentModel{
			"fast": {{ID: "catalog-only"}}, "claude": {{ID: "catalog-other"}}, "own": {{ID: "own-model"}},
		}
		return s, f
	}

	t.Run("agent_start", func(t *testing.T) {
		s, f := newService(t)
		args := json.RawMessage(`{"machine":"server","cwd":"/code/app","prompt":"Inspect","tier":"dev","launcher":"own"}`)
		if _, err := s.runTool(context.Background(), "server", "conv1", "agent_start", args); err != nil {
			t.Fatalf("an explicit launcher was held to the tier's model catalog: %v", err)
		}
		starts := f.started()
		if len(starts) != 1 || starts[0]["launcher"] != "own" || starts[0]["model"] != nil {
			t.Fatalf("explicit-launcher start = %+v", starts)
		}
	})

	t.Run("agentStartTier", func(t *testing.T) {
		s, _ := newService(t)
		dev, ok := s.machineByName(context.Background(), "server")
		if !ok {
			t.Fatal("no server")
		}
		run, err := s.agentStartTier(context.Background(), dev, "dev", "own")
		if err != nil {
			t.Fatalf("an explicit launcher was held to the tier's model catalog: %v", err)
		}
		if run != (a2aRun{}) {
			t.Fatalf("a launcher of the caller's own took from the tier: %+v", run)
		}
	})
}

func TestTierGivesNothingLeavesTheCallersModelAlone(t *testing.T) {
	s, _ := pickerService(t, map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m0", Candidates: []TierCandidate{
			{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"},
		}},
	})
	s.tierRank = func(context.Context, tierRankInput) (int, string, bool) { return 1, "score", true }
	params := map[string]any{"tier": "dev", "launcher": "fast", "model": "m0[1m]"}
	if err := s.applyStartTier(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "fast" || params["model"] != "m0[1m]" || params["effort"] != "" || params["speed"] != "" {
		t.Fatalf("a tier that gives nothing changed the caller's fields: %v", params)
	}
}

func TestTierContinuationKeepsItsCandidateWhenAlternativesAreRejected(t *testing.T) {
	s, _ := tierCatalogService(t, map[string][]proto.AgentModel{
		"fast":   {{ID: "m0"}},
		"claude": {{ID: "other"}},
	})
	keep := &tierKeep{Prev: TaskDispatch{Tier: "dev", Candidate: 0, Of: 2, Launcher: "fast", Model: "m0", Reason: dispatchFirst}, Rework: 2}
	pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server", Keep: keep})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Reason != dispatchKept || pick.Tier.Model != "m0" ||
		pick.Args["no_alternative"] != true {
		t.Fatalf("continuation did not keep its usable candidate: %+v", pick)
	}
}

func TestTierContinuationMatchesAResolvedModelSpelling(t *testing.T) {
	s, f := pickerService(t, map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m0[1m]", Candidates: []TierCandidate{
			{Launcher: "fast", Model: "m0[1m]"}, {Launcher: "claude", Model: "m1"},
		}},
	})
	f.agentModels = map[string][]proto.AgentModel{"fast": {{ID: "m0"}}, "claude": {{ID: "m1"}}}
	keep := &tierKeep{Prev: TaskDispatch{Tier: "dev", Candidate: 0, Of: 2, Launcher: "fast", Model: "m0", Reason: dispatchFirst}}
	pick, err := s.pickTierCandidate(context.Background(), "dev", tierFacts{Machine: "server", Keep: keep})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Reason != dispatchKept || pick.Tier.Model != "m0" {
		t.Fatalf("a resolved spelling stopped the continuation from keeping its candidate: %+v", pick)
	}
}
