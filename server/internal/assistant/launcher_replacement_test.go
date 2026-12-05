//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReplacementPriorityAndTaskClassification(t *testing.T) {
	if pAgy, pClaude, pWrapper, pPi, pCodex :=
		replacementPriority("agy", "agy"),
		replacementPriority("claude", "claude"),
		replacementPriority("gw-custom", ""),
		replacementPriority("pi", "pi"),
		replacementPriority("codex", "codex"); !(pAgy < pClaude && pClaude == pWrapper && pWrapper < pPi && pPi < pCodex) {
		t.Fatalf("unexpected priority order: agy=%d claude=%d wrapper=%d pi=%d codex=%d",
			pAgy, pClaude, pWrapper, pPi, pCodex)
	}

	cases := []struct {
		name string
		tier string
		desc string
		want bool
	}{
		{name: "dev tier", tier: "dev", desc: "Development, debugging and research", want: false},
		{name: "core tier", tier: "core", desc: "Core design and implementation", want: false},
		{name: "research tier", tier: "research", desc: "Long-context research", want: false},
		{name: "deploy tier", tier: "deploy", desc: "Follow a runbook", want: true},
		{name: "ops tier", tier: "ops", desc: "Routine operations", want: true},
		{name: "localized ops desc", tier: "custom", desc: "按手册执行运维部署", want: true},
		{name: "mixed dev and deploy stays non-ops", tier: "dev-deploy", desc: "Development and deployment", want: false},
	}
	for _, tc := range cases {
		if got := isRunbookOpsTier(tc.tier, tc.desc); got != tc.want {
			t.Errorf("%s: isRunbookOpsTier(%q, %q) = %v, want %v", tc.name, tc.tier, tc.desc, got, tc.want)
		}
	}
}

func TestLauncherInsteadPrefersAgyThenClaudeThenCodex(t *testing.T) {
	agy := proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy}
	claude := proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc"}
	wrapper := proto.Launcher{Name: "gw-claude", Agent: "claude", Source: "persona"}
	codex := proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"}
	codexApp := proto.Launcher{Name: "codex-app", Agent: "codex", Source: "codex_app"}

	cases := []struct {
		name string
		dev  Device
		list []proto.Launcher
		want string
	}{
		{
			name: "all three available picks agy first",
			dev:  Device{ClaudeVersion: "2.1.300"},
			list: []proto.Launcher{codex, claude, agy},
			want: "agy",
		},
		{
			name: "no agy falls back to claude instead of codex",
			dev:  Device{ClaudeVersion: "2.1.300"},
			list: []proto.Launcher{codex, wrapper},
			want: "claude",
		},
		{
			name: "no agy and no plain claude picks claude wrapper before codex",
			dev:  Device{},
			list: []proto.Launcher{codex, wrapper},
			want: "gw-claude",
		},
		{
			name: "only codex available uses codex as last resort",
			dev:  Device{},
			list: []proto.Launcher{codexApp, codex},
			want: "codex",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := launcherInstead(tc.dev, tc.list); got != tc.want {
				t.Fatalf("launcherInstead = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRetryLaunchersPriorityAndTaskTypeGuard(t *testing.T) {
	setup := func(t *testing.T) (*Service, Device) {
		t.Helper()
		f := newFakeHub().withMachine()
		f.sessions["box"] = nil
		f.devices = []Device{
			{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
			{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		}
		f.launcherList = []proto.Launcher{
			{Name: "cx", Agent: "codex", Source: "zshrc"},
			{Name: "work", Agent: "claude", Source: "zshrc"},
			{Name: "work2", Agent: "claude", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: proto.HostAgy},
		}
		f.hello.Agents.LauncherHealth.Enabled = new(true)
		// What agy runs when a start names no model, as a retry's alternative does: its quota failures name it (#19402).
		f.agentModels = map[string][]proto.AgentModel{"agy": {{ID: "agy-default", Default: true}, {ID: "agy-pro"}}}
		s := newTestService(t, f)
		putTierProfiles(t, s, "default", map[string]ModelTier{
			"dev":    {Launcher: "agy", Description: "Development, debugging and research"},
			"deploy": {Launcher: "agy", Description: "Follow a runbook"},
		}, nil)
		return s, f.devices[1]
	}

	ctx := context.Background()

	t.Run("all available for dev task prefers agy then claude and omits codex", func(t *testing.T) {
		s, m := setup(t)
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy usage limit falls back to claude without jumping to codex", func(t *testing.T) {
		s, m := setup(t)
		s.recordHealth(ctx, "box", "agy", healthResult{agent: "agy", model: "agy-default", err: "API Error: Individual quota reached. Resets in 12h.", source: healthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Debug memory leak"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy quota on a model it does not run by default keeps agy", func(t *testing.T) {
		s, m := setup(t)
		s.recordHealth(ctx, "box", "agy", healthResult{agent: "agy", model: "agy-pro", err: "API Error: Individual quota reached. Resets in 12h.", source: healthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy and claude all unavailable falls back to codex", func(t *testing.T) {
		s, m := setup(t)
		s.recordHealth(ctx, "box", "agy", healthResult{agent: "agy", model: "agy-default", err: "API Error: Individual quota reached. Resets in 12h.", source: healthSourceCheck})
		s.recordHealth(ctx, "box", "claude", healthResult{err: "You've hit your session limit", source: healthSourceCheck})
		s.recordHealth(ctx, "box", "work2", healthResult{err: "401 invalid api key", source: healthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"cx"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("runbook ops task keeps codex last behind agy and claude", func(t *testing.T) {
		s, m := setup(t)
		s.recordHealth(ctx, "box", "work2", healthResult{err: "401 invalid api key", source: healthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "deploy", Title: "Run release checklist"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "cx"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("readonly task excludes terminal agy without companion", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.sessions["box"] = nil
		f.devices = []Device{
			{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
			{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		}
		f.launcherList = []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: "zshrc"}, // terminal agy cannot enforce readonly
			{Name: "work", Agent: "claude", Source: "zshrc"},
			{Name: "cx", Agent: "codex", Source: "zshrc"},
		}
		s := newStorelessService(t, f)
		task := PlanTask{Machine: "box", Launcher: "work", Readonly: true, Title: "Inspect logs"}
		got := s.retryLaunchers(ctx, f.devices[1], task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"claude"}
		if !slices.Equal(got, want) {
			t.Fatalf("readonly retryLaunchers = %v, want %v", got, want)
		}
	})
}

func TestTierPickAutoSwitchAndMetadataAlignment(t *testing.T) {
	newRig := func(t *testing.T, tiers map[string]ModelTier) (*Service, *fleetDevs) {
		t.Helper()
		f := newFakeHub().withMachine()
		f.launcherList = []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "zshrc"},
			{Name: "claude", Agent: "claude", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: proto.HostAgy},
		}
		s := newTestService(t, f)
		d := newFleetDevs()
		s.devs = d
		ctx := context.Background()
		s.recordHealth(ctx, "server", "codex", healthResult{ok: true, agent: "codex", source: healthSourceCheck})
		s.recordHealth(ctx, "server", "claude", healthResult{ok: true, agent: "claude", source: healthSourceCheck})
		s.recordHealth(ctx, "server", "agy", healthResult{ok: true, agent: "agy", source: healthSourceCheck})
		putTierProfiles(t, s, "economy", tiers, nil)
		return s, d
	}

	devTier := ModelTier{
		Launcher:    "codex",
		Model:       "gpt-default",
		Description: "Development, debugging and research",
		Candidates: []TierCandidate{
			{Launcher: "codex", Model: "gpt-default"},
			{Launcher: "claude", Model: "claude-default"},
			{Launcher: "agy", Model: "agy-default"},
		},
	}
	deployTier := ModelTier{
		Launcher:    "codex",
		Model:       "gpt-ops",
		Description: "Follow a runbook",
		Candidates: []TierCandidate{
			{Launcher: "codex", Model: "gpt-ops"},
			{Launcher: "claude", Model: "claude-ops"},
			{Launcher: "agy", Model: "agy-ops"},
		},
	}

	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("all three available picks agy and aligns metadata presets", func(t *testing.T) {
		s, d := newRig(t, map[string]ModelTier{"dev": devTier, "deploy": deployTier})
		// Even with higher codex headroom (17pp) than claude (10pp) and agy (7pp), agy still wins.
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
		}
		pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "agy" || pick.Candidate != 2 {
			t.Fatalf("pick = %+v, want agy (candidate 2)", pick)
		}

		// Metadata views (start-defaults candidateSource and New Agent pickerTiers) agree on agy.
		cands, err := s.candidateSource().candidates(ctx, "server", []string{"dev"})
		if err != nil || !cands["dev"].Available || cands["dev"].Launcher != "agy" {
			t.Fatalf("candidateSource = %+v (%v), want agy", cands, err)
		}
		_, picker := s.pickerTiers(ctx, "server", []ConfiguredLauncher{
			{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"},
			{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
			{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy}, AgentType: "agy"},
		})
		var devPicker *pickerTier
		for i := range picker {
			if picker[i].Name == "dev" {
				devPicker = &picker[i]
			}
		}
		if devPicker == nil || devPicker.Launcher != "agy" || devPicker.Candidate != 2 {
			t.Fatalf("pickerTiers dev = %+v, want agy at candidate 2", devPicker)
		}
	})

	t.Run("agy exhausted or unhealthy falls back to claude and never jumps to codex", func(t *testing.T) {
		s, d := newRig(t, map[string]ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "claude" || pick.Candidate != 1 {
			t.Fatalf("agy quota exhausted picked %+v, want claude (candidate 1)", pick)
		}

		// Health failure on agy also aligns pickTierCandidate and metadata to claude.
		s.recordHealth(ctx, "server", "agy", healthResult{agent: "agy", model: "agy-default", err: "API Error: Individual quota reached. Resets in 24h.", source: healthSourceCheck})
		cands, err := s.candidateSource().candidates(ctx, "server", []string{"dev"})
		if err != nil || !cands["dev"].Available || cands["dev"].Launcher != "claude" {
			t.Fatalf("candidateSource with agy down = %+v (%v), want claude", cands, err)
		}
	})

	t.Run("agy and claude both exhausted falls back to codex as last resort", func(t *testing.T) {
		s, d := newRig(t, map[string]ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "codex" || pick.Candidate != 0 {
			t.Fatalf("all non-codex exhausted picked %+v, want codex fallback", pick)
		}
	})

	t.Run("all over pace still prefers agy over codex on dev tier", func(t *testing.T) {
		s, d := newRig(t, map[string]ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Reason != dispatchOverPace || pick.Tier.Launcher != "agy" {
			t.Fatalf("over_pace pick = %+v, want agy (over_pace)", pick)
		}
	})

	t.Run("continuation auto-switch follows agy > claude > codex", func(t *testing.T) {
		s, d := newRig(t, map[string]ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
		}
		// Previous claude hit rework limit -> switches to agy (not codex).
		keepClaude := &tierKeep{
			Prev:   TaskDispatch{Tier: "dev", Candidate: 1, Of: 3, Launcher: "claude", Model: "claude-default"},
			Rework: keepReworkRounds,
		}
		pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Keep: keepClaude})
		if err != nil || pick.Reason != dispatchSwitched || pick.Tier.Launcher != "agy" {
			t.Fatalf("rework switch from claude = %+v (%v), want switched to agy", pick, err)
		}

		// Previous agy hit rework limit -> switches to claude (not codex, even though codex has more headroom).
		keepAgy := &tierKeep{
			Prev:   TaskDispatch{Tier: "dev", Candidate: 2, Of: 3, Launcher: "agy", Model: "agy-default"},
			Rework: keepReworkRounds,
		}
		pick, err = s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Keep: keepAgy})
		if err != nil || pick.Reason != dispatchSwitched || pick.Tier.Launcher != "claude" {
			t.Fatalf("rework switch from agy = %+v (%v), want switched to claude", pick, err)
		}

		// Previous claude hit failed starts while agy is unhealthy -> falls back to codex.
		s.recordHealth(ctx, "server", "agy", healthResult{agent: "agy", model: "agy-default", err: "API Error: Individual quota reached. Resets in 24h.", source: healthSourceCheck})
		keepFailed := &tierKeep{
			Prev: TaskDispatch{Tier: "dev", Candidate: 1, Of: 3, Launcher: "claude", Model: "claude-default", Failed: keepFailStreak},
		}
		pick, err = s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Keep: keepFailed})
		if err != nil || pick.Reason != dispatchSwitched || pick.Tier.Launcher != "codex" {
			t.Fatalf("last-resort switch = %+v (%v), want switched to codex", pick, err)
		}
	})

	t.Run("runbook ops tier still prefers agy then claude and allows codex fallback", func(t *testing.T) {
		s, _ := newRig(t, map[string]ModelTier{"deploy": deployTier})
		pick, err := s.pickTierCandidate(ctx, "deploy", tierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "agy" {
			t.Fatalf("deploy pick = %+v (%v), want agy", pick, err)
		}
		s.recordHealth(ctx, "server", "agy", healthResult{agent: "agy", model: "agy-ops", err: "API Error: Individual quota reached. Resets in 24h.", source: healthSourceCheck})
		pick, err = s.pickTierCandidate(ctx, "deploy", tierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "claude" {
			t.Fatalf("deploy with agy down = %+v (%v), want claude", pick, err)
		}
		s.recordHealth(ctx, "server", "claude", healthResult{err: "You've hit your session limit", source: healthSourceCheck})
		pick, err = s.pickTierCandidate(ctx, "deploy", tierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "codex" {
			t.Fatalf("deploy with agy+claude down = %+v (%v), want codex", pick, err)
		}
	})
}

func TestExplicitUserConfigurationsPreserved(t *testing.T) {
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy},
	}
	s := newTestService(t, f)
	ctx := context.Background()
	s.recordHealth(ctx, "server", "codex", healthResult{ok: true, agent: "codex", source: healthSourceCheck})
	s.recordHealth(ctx, "server", "claude", healthResult{ok: true, agent: "claude", source: healthSourceCheck})
	s.recordHealth(ctx, "server", "agy", healthResult{ok: true, agent: "agy", source: healthSourceCheck})
	putTierProfiles(t, s, "economy", map[string]ModelTier{
		"dev": {
			Launcher:    "claude",
			Description: "Development",
			Candidates:  []TierCandidate{{Launcher: "claude"}, {Launcher: "agy"}, {Launcher: "codex"}},
		},
		"codex-only": {
			Launcher:    "codex",
			Model:       "gpt-explicit",
			Description: "Explicit single-candidate codex tier",
		},
		"strict-ordered": {
			Launcher:        "codex",
			Model:           "gpt-ordered",
			Description:     "Development with explicit ordered policy",
			CandidatePolicy: candidatePolicyOrdered,
			Candidates: []TierCandidate{
				{Launcher: "codex", Model: "gpt-ordered"},
				{Launcher: "claude", Model: "claude-ordered"},
				{Launcher: "agy", Model: "agy-ordered"},
			},
		},
	}, nil)

	// 1. Explicit launcher bypasses the tier instead of rewriting to agy/claude.
	pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Launcher: "codex"})
	if err != nil || !pick.Bypass {
		t.Fatalf("explicit launcher should bypass tier: %+v (%v)", pick, err)
	}

	// 2. Single-candidate Codex tier stays Codex untouched.
	pick, err = s.pickTierCandidate(ctx, "codex-only", tierFacts{Machine: "server"})
	if err != nil || pick.Reason != tierReasonOnly || pick.Tier.Launcher != "codex" || pick.Tier.Model != "gpt-explicit" {
		t.Fatalf("single-candidate codex tier = %+v (%v)", pick, err)
	}

	// 3. Explicit candidate_policy: "ordered" preserves declared order across pick, start-defaults, and picker metadata.
	pick, err = s.pickTierCandidate(ctx, "strict-ordered", tierFacts{Machine: "server"})
	if err != nil || pick.Candidate != 0 || pick.Tier.Launcher != "codex" || pick.Policy != candidatePolicyOrdered {
		t.Fatalf("ordered tier pick = %+v (%v), want codex at 0", pick, err)
	}
	cands, err := s.candidateSource().candidates(ctx, "server", []string{"strict-ordered"})
	if err != nil || !cands["strict-ordered"].Available || cands["strict-ordered"].Launcher != "codex" {
		t.Fatalf("ordered candidateSource = %+v (%v), want codex", cands, err)
	}
	_, picker := s.pickerTiers(ctx, "server", []ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"},
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy}, AgentType: "agy"},
	})
	var orderedPicker *pickerTier
	for i := range picker {
		if picker[i].Name == "strict-ordered" {
			orderedPicker = &picker[i]
		}
	}
	if orderedPicker == nil || orderedPicker.Launcher != "codex" || orderedPicker.Candidate != 0 {
		t.Fatalf("ordered pickerTier = %+v, want codex at 0", orderedPicker)
	}
}

func TestMachineFallbackLauncherOrder(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["backup"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "backup", Name: "backup", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.hello.Assistant.Launcher = "primary"
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc", SupervisionPolicy: true},
		{Name: "claude", Agent: "claude", Source: "zshrc", SupervisionPolicy: true},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, SupervisionPolicy: true},
	}
	f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		name, _ := p["launcher"].(string)
		if name == "primary" {
			return segmentTarget{Registered: false}, nil
		}
		return segmentTarget{Registered: true, Engine: replacementAgentKind(name, ""), SupervisionPolicy: true, Prepare: true}, nil
	})
	s := newTestService(t, f)
	ctx := context.Background()

	// When the primary launcher is unavailable on backup, auto-discovered candidates pick agy first.
	got, _ := s.machineFallbackLauncher(ctx, "backup", "primary", Settings{})
	if got != "agy" {
		t.Fatalf("auto-discovered machineFallbackLauncher = %q, want agy", got)
	}

	// With agy unhealthy, falls back to claude (not codex even though codex is listed first).
	s.recordHealth(ctx, "backup", "agy", healthResult{err: "API Error: Individual quota reached. Resets in 12h.", source: healthSourceCheck})
	got, _ = s.machineFallbackLauncher(ctx, "backup", "primary", Settings{})
	if got != "claude" {
		t.Fatalf("agy-unhealthy machineFallbackLauncher = %q, want claude", got)
	}

	// Explicit user limit_fallbacks remain respected ahead of auto-discovered launchers.
	got, _ = s.machineFallbackLauncher(ctx, "backup", "primary", Settings{LimitFallbacks: []string{"codex"}})
	if got != "codex" {
		t.Fatalf("explicit limit_fallbacks machineFallbackLauncher = %q, want codex", got)
	}
}

func TestReadonlyLaunchersOnIncludesAgyCompanionAndOrdersPriority(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
		{Name: "agy-term", Agent: "agy", Source: "zshrc"},
		{Name: "work", Agent: "claude", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy},
	}
	s := newStorelessService(t, f)
	got := s.readonlyLaunchersOn(context.Background(), f.devices[1])
	want := []string{"agy", "work", "claude", "codex"}
	if !slices.Equal(got, want) {
		t.Fatalf("readonlyLaunchersOn = %v, want %v", got, want)
	}
}
