package spacework

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestHealthWriteDisabledAndCapabilityFilters(t *testing.T) {
	ctx := context.Background()
	sessions := map[string]proto.Session{
		"sleep-1": {SessionID: "sleep-1", Space: identity.SpaceHealth, Cwd: "/home/me/.persona/health", Assistant: true},
		"main-1":  {SessionID: "main-1", Cwd: "/home/me/.persona/assistant", Assistant: true},
	}
	lookup := func(_ context.Context, _ string, sid string) (proto.Session, bool) {
		c, ok := sessions[sid]
		return c, ok
	}
	selfSpace := func(_ context.Context, sid string) (string, bool) {
		if sid == "noted-health" {
			return identity.SpaceHealth, true
		}
		return "", false
	}
	noted := func(_ context.Context, ids []string) (map[string]string, error) {
		return map[string]string{"offline-health": identity.SpaceHealth}, nil
	}

	if !HealthWriteDisabled(ctx, false, "server", "sleep-1", lookup, selfSpace, noted) {
		t.Fatal("live Health session must be write-disabled when health is off")
	}
	if !HealthWriteDisabled(ctx, false, "server", "noted-health", lookup, selfSpace, noted) {
		t.Fatal("selfSpace Health session must be write-disabled when health is off")
	}
	if !HealthWriteDisabled(ctx, false, "server", "offline-health", lookup, selfSpace, noted) {
		t.Fatal("noted Health session must be write-disabled when health is off")
	}
	if HealthWriteDisabled(ctx, false, "server", "main-1", lookup, selfSpace, noted) {
		t.Fatal("ordinary non-Health session must stay writable when health is off")
	}
	if HealthWriteDisabled(ctx, true, "server", "sleep-1", lookup, selfSpace, noted) {
		t.Fatal("Health session must be writable when health is on")
	}

	hCaps := FilterHealthCapabilities([]string{
		assistantwire.CapabilityConfigOwn,
		assistantwire.CapabilityHealthTell,
		assistantwire.CapabilityHealthIntake,
		assistantwire.CapabilityHealthItems,
		assistantwire.CapabilityHealthStrength,
		assistantwire.CapabilityPhoneHealth,
	}, false, false)
	if !slices.Equal(hCaps, []string{assistantwire.CapabilityConfigOwn}) {
		t.Fatalf("FilterHealthCapabilities(off) = %v", hCaps)
	}

	rCaps := FilterRecordingCapabilities([]string{
		assistantwire.CapabilityConfigOwn,
		assistantwire.CapabilityMeetingAttendance,
		assistantwire.CapabilityRecordingDay,
	}, false)
	if !slices.Equal(rCaps, []string{assistantwire.CapabilityConfigOwn}) {
		t.Fatalf("FilterRecordingCapabilities(off) = %v", rCaps)
	}
}

// Each capability follows its own fact: the claimed extension's four are reported together, by the claim alone, and the
// phone's health tools by the owner's switch alone. Nothing else is touched and the order stays.
func TestFilterHealthCapabilitiesRapid(t *testing.T) {
	claimed := []string{assistantwire.CapabilityHealthTell, assistantwire.CapabilityHealthIntake, assistantwire.CapabilityHealthItems, assistantwire.CapabilityHealthStrength}
	names := append([]string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilityRecordingDay, assistantwire.CapabilityPhoneHealth}, claimed...)
	rapid.Check(t, func(rt *rapid.T) {
		in := rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(rt, "capabilities")
		healthOn, switchOn := rapid.Bool().Draw(rt, "healthOn"), rapid.Bool().Draw(rt, "switchOn")
		var want []string
		for _, name := range in {
			if slices.Contains(claimed, name) && !healthOn || name == assistantwire.CapabilityPhoneHealth && !switchOn {
				continue
			}
			want = append(want, name)
		}
		if got := FilterHealthCapabilities(slices.Clone(in), healthOn, switchOn); !slices.Equal(got, want) {
			rt.Fatalf("%v with healthOn=%t switchOn=%t = %v, want %v", in, healthOn, switchOn, got, want)
		}
	})
}
