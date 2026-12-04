//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Gap 1: launcherProvider recognizes custom ANTHROPIC_BASE_URL in launchers.zshrc, plain "claude",
// and managed Claude launchers whose Agent field defaults to "" (including channel Claude aliases).
func TestCapacityGap1_LauncherProviderAnthropicBaseURLAndManagedDefault(t *testing.T) {
	s, _ := routingRig(t)
	ctx := context.Background()

	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "managed-claude", BaseURL: "https://gateway-a.example.com", Model: "claude-opus-5-5"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "direct-api", Kind: "api", API: "messages", BaseURL: "https://gateway-a.example.com", Model: "claude-opus-5-5"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "opaque-managed", Agent: ""}},
	)
	putRcLaunchers(t, s, map[string][]proto.Launcher{
		"m1": {
			{Name: "gw-claude", BaseURL: "https://gateway-a.example.com", Source: "zshrc"},
			{Name: "claude", Source: "zshrc"},
			{Name: "opaque-wrapper", Source: "zshrc"},
		},
	})

	for _, tc := range []struct {
		machine, launcher, want string
	}{
		{"m1", "gw-claude", "claude"},
		{"m1", "claude", "claude"},
		{"m1", "managed-claude", "claude"},
		{"m1", "direct-api", ""},
		{"m1", "opaque-managed", ""},
		{"m1", "opaque-wrapper", ""},
		{"m2", "gw-claude", ""},
	} {
		if got := s.launcherProvider(ctx, tc.machine, tc.launcher); got != tc.want {
			t.Errorf("launcherProvider(%q, %q) = %q, want %q", tc.machine, tc.launcher, got, tc.want)
		}
	}
}

// Gap 1: a launchers.zshrc launcher with custom ANTHROPIC_BASE_URL maps to its gateway quota pool
// (via usage gateway URL, channel BaseURL, or admission group sibling BaseURL) without leaking local
// subscriptions or official api.anthropic.com endpoints.
func TestCapacityGap1_AnthropicBaseURLMapsToGatewayPool(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("maps via usage gateway source URL and works through dispatchHeadroom with quota scope", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		putRcLaunchers(t, s, map[string][]proto.Launcher{
			"m1": {
				{Name: "gw-claude", BaseURL: "https://gateway-a.example.com/v1", Source: "zshrc"},
				{Name: "official-claude", BaseURL: "https://api.anthropic.com", Source: "zshrc"},
			},
		})
		d.gatewayURLs = map[string]string{
			"gateway-a": "https://gateway-a.example.com",
			"gateway-b": "https://gateway-b.example.com",
		}
		d.accounts = []proto.UsageAccount{
			{ID: "local-1", Provider: "claude", Local: true, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "gw-a-1", Provider: "claude", Ref: "gateway-a:acct-1", Sources: []string{"Gateway A"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
			{ID: "gw-b-1", Provider: "claude", Ref: "gateway-b:acct-1", Sources: []string{"Gateway B"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
		}

		// gw-claude maps strictly to gateway-a (12pp = 0.12), ignoring exhausted local and gateway-b.
		got := s.dispatchHeadroom(ctx, TierCandidate{Launcher: "gw-claude", Model: "claude-opus-5-5"}, "scope-1", d.accounts, "m1", now, candidatePolicyPace)
		if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.12) > 1e-9 {
			t.Fatalf("gw-claude headroom = %+v, want known 1 account H=0.12", got)
		}

		// Official api.anthropic.com is never bound to a third-party gateway pool.
		if _, ok := s.gatewayPoolFor(ctx, "m1", "official-claude"); ok {
			t.Fatal("official api.anthropic.com must not map to a gateway pool")
		}
	})

	t.Run("maps via channel BaseURL and falls back to gateway inventory when windows are absent", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		if err := s.saveChannel(ctx, proto.ChannelConfig{
			Name:      "gateway-a",
			BaseURL:   "https://gateway-a.example.com",
			Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			Quota:     &proto.ChannelQuota{Source: "gateway-a", Provider: "auto"},
		}, nil); err != nil {
			t.Fatal(err)
		}
		putRcLaunchers(t, s, map[string][]proto.Launcher{
			"m1": {{Name: "alias-claude", BaseURL: "https://gateway-a.example.com/v1/messages", Source: "zshrc"}},
		})
		d.gateways = proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
			{Source: "gateway-a", AccountID: "acct-1", Provider: "claude", Status: "active", Schedulable: true},
			{Source: "gateway-a", AccountID: "acct-2", Provider: "codex", Status: "active", Schedulable: true},
		}}

		got := s.candidateHeadroomAt(ctx, nil, "m1", "alias-claude", "claude-opus-5-5", now)
		if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.17) > 1e-9 {
			t.Fatalf("channel BaseURL headroom = %+v, want known 1 claude account H=0.17", got)
		}
	})

	t.Run("maps via admission group sibling launcher BaseURL", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "managed-gw", BaseURL: "https://gateway-a.example.com", Model: "claude-opus-5-5",
		}})
		putRcLaunchers(t, s, map[string][]proto.Launcher{
			"m1": {{Name: "shell-gw", BaseURL: "https://gateway-a.example.com/v1", Source: "zshrc"}},
		})
		withLauncherGroups(s, LauncherGroup{
			Name:      "gw-group",
			Launchers: []string{"managed-gw"},
			Cap:       2,
			QuotaPool: &GatewayQuotaPool{Source: "gateway-a", Provider: "claude"},
		})
		d.accounts = []proto.UsageAccount{
			{ID: "acct-1", Provider: "claude", Ref: "gateway-a:acct-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "")}},
		}

		got := s.candidateHeadroomAt(ctx, d.accounts, "m1", "shell-gw", "claude-opus-5-5", now)
		if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.10) > 1e-9 {
			t.Fatalf("admission sibling BaseURL headroom = %+v, want known 1 account H=0.10", got)
		}
	})
}

// Gap 2: unused windows (used=0%) with nil, zero, or epoch-zero resets_at are valid readings
// rather than unknown, under both pace and ordered policies; used windows or expired past resets stay unknown.
func TestCapacityGap2_UnusedWindowWithoutResetTime(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	zeroTime := time.Time{}
	epochZero := time.Unix(0, 0).UTC()
	pastReal := now.Add(-15 * time.Minute)

	cases := []struct {
		name   string
		policy string
		w      proto.UsageWindow
		wantOK bool
		wantPP float64
	}{
		{"pace 5h nil reset", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 0}, true, 17},
		{"pace 7d nil reset", candidatePolicyPace, proto.UsageWindow{Label: "7d", WindowMinutes: 10080, UsedPercent: 0}, true, 90.0 / 7},
		{"pace 5h zero time reset", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 0, ResetsAt: &zeroTime}, true, 17},
		{"pace 5h epoch-zero reset", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 0, ResetsAt: &epochZero}, true, 17},
		{"ordered 5h nil reset", candidatePolicyOrdered, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 0}, true, 85},
		{"ordered 7d epoch-zero reset", candidatePolicyOrdered, proto.UsageWindow{Label: "7d", WindowMinutes: 10080, UsedPercent: 0, ResetsAt: &epochZero}, true, 90},
		{"used > 0 with nil reset stays unknown", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 1}, false, 0},
		{"used > 0 with epoch-zero reset stays unknown", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 1, ResetsAt: &epochZero}, false, 0},
		{"used == 0 with real expired reset stays unknown", candidatePolicyPace, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 0, ResetsAt: &pastReal}, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pp, _, ok := windowHeadroomFor(tc.w, now, tc.policy)
			if ok != tc.wantOK || (ok && math.Abs(pp-tc.wantPP) > 1e-9) {
				t.Fatalf("windowHeadroomFor = (pp=%.6f, ok=%v), want (pp=%.6f, ok=%v)", pp, ok, tc.wantPP, tc.wantOK)
			}
		})
	}
}

// Gap 3: gateway Claude and Codex readings are strictly decoupled on shared multi-provider gateways
// (both window readings and inventory fallback), including Provider=="auto", bridged models, and mismatch guards.
func TestCapacityGap3_GatewayClaudeAndCodexDecoupled(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("shared auto channel splits claude, codex, and bridged antigravity windows", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		if err := s.saveChannel(ctx, proto.ChannelConfig{
			Name:    "gateway-a",
			BaseURL: "https://gateway-a.example.com",
			Endpoints: []proto.ChannelEndpoint{
				{Protocol: proto.ProtocolAnthropicMessages},
				{Protocol: proto.ProtocolOpenAIResponses},
			},
			Quota: &proto.ChannelQuota{Source: "gateway-a", Provider: "auto"},
			Models: []proto.ChannelModel{
				{Canonical: "claude-opus-5-5", QuotaPool: "claude"},
				{Canonical: "gpt-5", QuotaPool: "codex"},
				{Canonical: "gemini-4-neon", QuotaPool: "antigravity"},
			},
			LegacyBindings: []proto.LegacyChannelBinding{
				{Runtime: "claude", Alias: "gw-claude"},
				{Runtime: "codex", Alias: "gw-codex"},
			},
		}, nil); err != nil {
			t.Fatal(err)
		}

		d.accounts = []proto.UsageAccount{
			{ID: "c1", Provider: "claude", Ref: "gateway-a:acct-claude-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 90, "")}}, // exhausted
			{ID: "x1", Provider: "codex", Ref: "gateway-a:acct-codex-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 2, "")}}, // 15pp headroom
			{ID: "g1", Provider: "antigravity", Ref: "gateway-a:acct-agy-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "Gemini models")}}, // 10pp headroom
		}

		claudeH := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-claude", "claude-opus-5-5", now)
		if !claudeH.Known || claudeH.Accounts != 1 || claudeH.H != 0 || claudeH.RecoversAt == nil {
			t.Fatalf("gw-claude headroom = %+v, want known exhausted claude account", claudeH)
		}

		codexH := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-5", now)
		if !codexH.Known || codexH.Accounts != 1 || math.Abs(codexH.H-0.15) > 1e-9 {
			t.Fatalf("gw-codex headroom = %+v, want known codex account H=0.15", codexH)
		}

		bridgedH := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-claude", "gemini-4-neon", now)
		if !bridgedH.Known || bridgedH.Accounts != 1 || math.Abs(bridgedH.H-0.10) > 1e-9 {
			t.Fatalf("bridged antigravity headroom = %+v, want known antigravity account H=0.10", bridgedH)
		}
	})

	t.Run("shared auto gateway inventory fallback isolates claude from codex", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		if err := s.saveChannel(ctx, proto.ChannelConfig{
			Name:    "gateway-a",
			BaseURL: "https://gateway-a.example.com",
			Endpoints: []proto.ChannelEndpoint{
				{Protocol: proto.ProtocolAnthropicMessages},
				{Protocol: proto.ProtocolOpenAIResponses},
			},
			Quota: &proto.ChannelQuota{Source: "gateway-a", Provider: "auto"},
			LegacyBindings: []proto.LegacyChannelBinding{
				{Runtime: "claude", Alias: "gw-claude"},
				{Runtime: "codex", Alias: "gw-codex"},
			},
		}, nil); err != nil {
			t.Fatal(err)
		}
		cool := now.Add(30 * time.Minute)
		// Codex has windows while Claude has only inventory accounts (none schedulable).
		d.accounts = []proto.UsageAccount{
			{ID: "x1", Provider: "codex", Ref: "gateway-a:acct-codex-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
		}
		d.gateways = proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
			{Source: "gateway-a", AccountID: "acct-claude-1", Provider: "claude", Status: "cooldown", CooldownUntil: &cool},
			{Source: "gateway-a", AccountID: "acct-codex-1", Provider: "codex", Status: "active", Schedulable: true},
		}}

		claudeH := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-claude", "claude-opus-5-5", now)
		if !claudeH.Known || claudeH.Accounts != 1 || claudeH.H != 0 || claudeH.RecoversAt == nil || !claudeH.RecoversAt.Equal(cool) {
			t.Fatalf("gw-claude inventory headroom = %+v, want exhausted until %v", claudeH, cool)
		}
		codexH := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-5", now)
		if !codexH.Known || codexH.Accounts != 1 || math.Abs(codexH.H-0.17) > 1e-9 {
			t.Fatalf("gw-codex window headroom = %+v, want known 0.17", codexH)
		}
	})

	t.Run("explicit provider quota never cross-contaminates another runtime on the same channel", func(t *testing.T) {
		s, d := routingRig(t)
		ctx := context.Background()
		if err := s.saveChannel(ctx, proto.ChannelConfig{
			Name:    "gateway-a",
			BaseURL: "https://gateway-a.example.com",
			Endpoints: []proto.ChannelEndpoint{
				{Protocol: proto.ProtocolAnthropicMessages},
				{Protocol: proto.ProtocolOpenAIResponses},
			},
			Quota: &proto.ChannelQuota{Source: "gateway-a", Provider: "codex"},
			LegacyBindings: []proto.LegacyChannelBinding{
				{Runtime: "claude", Alias: "gw-claude"},
				{Runtime: "codex", Alias: "gw-codex"},
			},
		}, nil); err != nil {
			t.Fatal(err)
		}
		d.accounts = []proto.UsageAccount{
			{ID: "x1", Provider: "codex", Ref: "gateway-a:acct-codex-1", SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
		}

		// gw-claude MUST NOT read gateway-a's codex accounts.
		if got := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-claude", "claude-opus-5-5", now); got.Known {
			t.Fatalf("gw-claude read codex quota: %+v", got)
		}
		// gw-codex still reads its codex accounts.
		if got := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-5", now); !got.Known || math.Abs(got.H-0.17) > 1e-9 {
			t.Fatalf("gw-codex headroom = %+v, want known 0.17", got)
		}
	})
}

// Gap 4 + end-to-end: cold-start n=0 candidate is never locked out behind a tried candidate,
// and combining all four fixes routes a real multi-gateway tier by known headroom without cross-contamination.
func TestCapacityGap4_ColdStartAndAllFourGapsEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s, d := routingRig(t)
	ctx := context.Background()

	// Two launchers.zshrc Claude gateways with custom ANTHROPIC_BASE_URL.
	putRcLaunchers(t, s, map[string][]proto.Launcher{
		"m1": {
			{Name: "gw-a-claude", BaseURL: "https://gateway-a.example.com/v1", Source: "zshrc"},
			{Name: "gw-b-claude", BaseURL: "https://gateway-b.example.com", Source: "zshrc"},
		},
	})
	d.gatewayURLs = map[string]string{
		"gateway-a": "https://gateway-a.example.com",
		"gateway-b": "https://gateway-b.example.com",
	}

	// gateway-a: Claude is tight (12% used -> 5pp headroom), while Codex is completely unused (must NOT pollute Claude).
	// gateway-b: Claude is unused (used=0%, resets_at=nil -> 17pp start share).
	d.accounts = []proto.UsageAccount{
		{ID: "a-claude", Provider: "claude", Ref: "gateway-a:acct-1", SampledAt: now,
			Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 12, "")}},
		{ID: "a-codex", Provider: "codex", Ref: "gateway-a:acct-2", SampledAt: now,
			Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
		{ID: "b-claude", Provider: "claude", Ref: "gateway-b:acct-1", SampledAt: now,
			Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 0}}},
	}

	hA := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-a-claude", "claude-opus-5-5", now)
	hB := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-b-claude", "claude-opus-5-5", now)
	if !hA.Known || math.Abs(hA.H-0.05) > 1e-9 {
		t.Fatalf("gw-a-claude headroom = %+v, want known 0.05", hA)
	}
	if !hB.Known || math.Abs(hB.H-0.17) > 1e-9 {
		t.Fatalf("gw-b-claude headroom = %+v, want known 0.17", hB)
	}

	// gw-a-claude already has 3 samples; gw-b-claude is cold-start (n=0).
	// With shortagePenalty(0, t) == 0 and higher known headroom on gateway-b, gw-b-claude wins its first sample.
	prior := candidateStats{N: 3, MinutesP50: 40, FirstPass: 1}
	choice := scoreCandidatesWithOptions([]scoreInput{
		{Index: 0, Launcher: "gw-a-claude", Agent: "claude", Model: "claude-opus-5-5", Usable: true, Headroom: hA, Stats: prior},
		{Index: 1, Launcher: "gw-b-claude", Agent: "claude", Model: "claude-opus-5-5", Usable: true, Headroom: hB},
	}, prior, candidatePolicyPace, scoreOptions{CodexFallbackOnly: true, PreferReplacementOrder: true})

	if choice.Index != 1 || choice.Reason != dispatchScore {
		t.Fatalf("choice = index %d (%s), want index 1 (%s): %+v", choice.Index, choice.Reason, dispatchScore, choice.Scores)
	}
	if shortagePenalty(0, 40) != 0 {
		t.Fatalf("shortagePenalty(0, 40) = %v, want 0", shortagePenalty(0, 40))
	}
}
