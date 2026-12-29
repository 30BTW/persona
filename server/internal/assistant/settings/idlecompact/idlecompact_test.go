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

func TestAgyThresholds(t *testing.T) {
	if !agyEnabled(nil) || !agyEnabled(boolPtr(true)) || agyEnabled(boolPtr(false)) {
		t.Fatal("agy enabled semantics wrong")
	}
	if got := agyMinutes(nil); got != assistantwire.DefaultAgyIdleAutoCompactMinutes {
		t.Fatalf("agy minutes default = %d", got)
	}
	if got := agyMinutes(intPtr(15)); got != 15 {
		t.Fatalf("agy minutes = %d", got)
	}
	if got := agyMinutes(intPtr(0)); got != assistantwire.DefaultAgyIdleAutoCompactMinutes {
		t.Fatal("invalid agy minutes must default")
	}
	if got := agyTokens(nil); got != assistantwire.DefaultAgyIdleAutoCompactTokens {
		t.Fatalf("agy tokens default = %d", got)
	}
	if got := agyTokens(intPtr(250_000)); got != 250_000 {
		t.Fatalf("agy tokens = %d", got)
	}
	if got := agyTokens(intPtr(1)); got != assistantwire.DefaultAgyIdleAutoCompactTokens {
		t.Fatal("invalid agy tokens must default")
	}
}
