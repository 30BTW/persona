package idlecompact

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestAutoEnabledAndMainLeadsOnly(t *testing.T) {
	if !autoEnabled(nil) || !autoEnabled(boolPtr(true)) {
		t.Fatal("idle auto compact must default on and honor true")
	}
	if autoEnabled(boolPtr(false)) {
		t.Fatal("explicit false must disable")
	}
	if mainLeadsOnly(nil) || mainLeadsOnly(boolPtr(false)) {
		t.Fatal("main/leads-only must default off")
	}
	if !mainLeadsOnly(boolPtr(true)) {
		t.Fatal("explicit true must enable main/leads-only")
	}
}

func TestAssistantThresholdsDefaultsAndBounds(t *testing.T) {
	if got := minutes(nil); got != assistantwire.DefaultAssistantIdleAutoCompactMinutes || DefaultMinutes != assistantwire.DefaultAssistantIdleAutoCompactMinutes {
		t.Fatalf("minutes default = %d", got)
	}
	if got := minutes(intPtr(45)); got != 45 {
		t.Fatalf("minutes = %d want 45", got)
	}
	for _, bad := range []*int{intPtr(0), intPtr(1441), nil} {
		if bad != nil && minutes(bad) != DefaultMinutes {
			t.Fatalf("out-of-range minutes %v must fall back to default", *bad)
		}
	}
	if got := tokens(nil); got != assistantwire.DefaultAssistantIdleAutoCompactTokens || DefaultTokens != assistantwire.DefaultAssistantIdleAutoCompactTokens {
		t.Fatalf("tokens default = %d", got)
	}
	if got := tokens(intPtr(400_000)); got != 400_000 {
		t.Fatalf("tokens = %d want 400000", got)
	}
	for _, bad := range []*int{intPtr(9999), intPtr(10_000_001)} {
		if tokens(bad) != DefaultTokens {
			t.Fatalf("out-of-range tokens %v must fall back to default", *bad)
		}
	}
}

func TestReleaseMinutesAndTokens(t *testing.T) {
	if got := releaseMinutes(nil); got != DefaultReleaseMinutes {
		t.Fatalf("release minutes default = %d", got)
	}
	if got := releaseMinutes(intPtr(45)); got != 45 {
		t.Fatalf("release minutes = %d", got)
	}
	if got := releaseMinutes(intPtr(4)); got != DefaultReleaseMinutes {
		t.Fatal("below min release minutes must default")
	}
	if tokens, ok := releaseTokens(intPtr(200_000)); !ok || tokens != 200_000 {
		t.Fatalf("release tokens = %d,%v", tokens, ok)
	}
	if _, ok := releaseTokens(intPtr(9999)); ok {
		t.Fatal("sub-min token threshold must be rejected")
	}
	if _, ok := releaseTokens(nil); ok {
		t.Fatal("unset token threshold must not be a release override")
	}
}

func TestAgyThresholdsFollowUnifiedUnlessOverridden(t *testing.T) {
	if !agyEnabled(nil, nil) || !agyEnabled(nil, boolPtr(true)) || agyEnabled(nil, boolPtr(false)) {
		t.Fatal("unset agy enabled must follow unified idle_auto_compact")
	}
	if !agyEnabled(boolPtr(true), boolPtr(false)) || agyEnabled(boolPtr(false), boolPtr(true)) {
		t.Fatal("explicit agy enabled override must win")
	}
	if got := agyMinutes(nil, nil); got != DefaultMinutes {
		t.Fatalf("agy minutes default = %d, want unified default %d", got, DefaultMinutes)
	}
	if got := agyMinutes(nil, intPtr(45)); got != 45 {
		t.Fatalf("agy minutes following unified = %d, want 45", got)
	}
	if got := agyMinutes(intPtr(15), intPtr(45)); got != 15 {
		t.Fatalf("explicit agy minutes override = %d, want 15", got)
	}
	if got := agyMinutes(intPtr(0), intPtr(45)); got != 45 {
		t.Fatalf("invalid agy minutes must fall back to unified = %d, want 45", got)
	}
	if got := agyTokens(nil, nil); got != DefaultTokens {
		t.Fatalf("agy tokens default = %d, want unified default %d", got, DefaultTokens)
	}
	if got := agyTokens(nil, intPtr(450_000)); got != 450_000 {
		t.Fatalf("agy tokens following unified = %d, want 450000", got)
	}
	if got := agyTokens(intPtr(250_000), intPtr(450_000)); got != 250_000 {
		t.Fatalf("explicit agy tokens override = %d, want 250000", got)
	}
	if got := agyTokens(intPtr(1), intPtr(450_000)); got != 450_000 {
		t.Fatalf("invalid agy tokens must fall back to unified = %d, want 450000", got)
	}
}

func TestUnifiedWritesClearStaleLegacyAgyOverrides(t *testing.T) {
	var s Settings
	s.Turn(AgyOnKey, false)
	s.SetInt(AgyMinutesKey, 12)
	s.SetInt(AgyTokensKey, 180_000)

	// Explicit legacy overrides remain active until unified fields are updated.
	if p := s.AgyPolicy(400_000); p.Enabled || p.IdleMinutes != 12 || p.ContextTokens != 180_000 {
		t.Fatalf("legacy override policy = %+v, want Enabled=false IdleMinutes=12 ContextTokens=180000", p)
	}

	// Updating unified fields via Apply without explicit legacy counterparts clears stale overrides.
	var patch Settings
	patch.Turn(OnKey, true)
	patch.SetInt(MinutesKey, 45)
	patch.SetInt(TokensKey, 450_000)
	s.Apply(patch)

	if s.Saved(AgyOnKey) || s.Saved(AgyMinutesKey) || s.Saved(AgyTokensKey) {
		t.Fatalf("expected stale legacy agy overrides to be cleared: on=%v min=%v tok=%v",
			s.Saved(AgyOnKey), s.Saved(AgyMinutesKey), s.Saved(AgyTokensKey))
	}
	if p := s.AgyPolicy(400_000); !p.Enabled || p.IdleMinutes != 45 || p.ContextTokens != 450_000 ||
		p.AssistantOff || p.AssistantIdleMinutes != 45 || p.AssistantContextTokens != 450_000 {
		t.Fatalf("unified policy after Apply = %+v", p)
	}

	// Direct Turn / SetInt on unified keys also clears stale legacy overrides.
	s.Turn(AgyOnKey, true)
	s.SetInt(AgyMinutesKey, 15)
	s.SetInt(AgyTokensKey, 250_000)
	s.Turn(OnKey, false)
	s.SetInt(MinutesKey, 60)
	s.SetInt(TokensKey, 500_000)
	if p := s.AgyPolicy(400_000); p.Enabled || p.IdleMinutes != 60 || p.ContextTokens != 500_000 || !p.AssistantOff {
		t.Fatalf("unified policy after Turn/SetInt = %+v", p)
	}

	// A patch that explicitly sends both unified and legacy fields honors the explicit legacy override.
	var both Settings
	both.Turn(OnKey, true)
	both.Turn(AgyOnKey, false)
	both.SetInt(MinutesKey, 40)
	both.SetInt(AgyMinutesKey, 15)
	both.SetInt(TokensKey, 350_000)
	both.SetInt(AgyTokensKey, 220_000)
	s.Apply(both)
	if p := s.AgyPolicy(400_000); p.Enabled || p.IdleMinutes != 15 || p.ContextTokens != 220_000 ||
		p.AssistantOff || p.AssistantIdleMinutes != 40 || p.AssistantContextTokens != 350_000 {
		t.Fatalf("explicit dual patch policy = %+v", p)
	}
}
