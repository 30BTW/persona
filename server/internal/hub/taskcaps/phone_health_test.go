package taskcaps

import (
	"testing"

	"pgregory.net/rapid"
)

func TestIsPhoneHealthTool(t *testing.T) {
	for _, name := range []string{"phone_health_summary", "phone_health_samples", "phone_health_write_sample", "phone_workouts_list", "phone_workout_detail", "phone_medications"} {
		if !IsPhoneHealthTool(name) {
			t.Errorf("IsPhoneHealthTool(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"phone_calendar_events", "phone_device_info", "phone_location_current"} {
		if IsPhoneHealthTool(name) {
			t.Errorf("IsPhoneHealthTool(%q) = true, want false", name)
		}
	}
}

func TestHealthModuleAllowed(t *testing.T) {
	cases := []struct {
		name         string
		connected    bool
		capabilities []string
		effective    []string
		want         bool
	}{
		{"unconnected before handshake", false, nil, nil, false},
		{"disconnected with a stale report", false, []string{"phone_health"}, []string{"modules", "module.health"}, false},
		{"switch on, unclaimed", true, []string{"config.own", "phone_health"}, []string{"modules", "module.voice"}, true},
		{"switch on, claimed", true, []string{"phone_health", "health_tell"}, []string{"modules", "module.health"}, true},
		{"switch off", true, []string{"config.own"}, []string{"modules", "module.voice"}, false},
		{"older manager with Health on", true, []string{"config.own"}, []string{"modules", "module.health"}, true},
		{"older manager without modules marker", true, []string{"config.own"}, nil, false},
	}
	for _, tc := range cases {
		if got := HealthModuleAllowed(tc.connected, tc.capabilities, tc.effective); got != tc.want {
			t.Errorf("%s: HealthModuleAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The gate opens only on a connected manager's word: whatever else it reports, exactly the switch capability or an
// older manager's module.health lets the tools through.
func TestHealthModuleAllowedRapid(t *testing.T) {
	names := []string{"config.own", "health_tell", "health_intake", "phone_health", "module.health", "module.healthy", "modules", "module.voice", "phone_health_v2"}
	rapid.Check(t, func(rt *rapid.T) {
		list := func(label string) []string {
			return rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(rt, label)
		}
		connected, capabilities, effective := rapid.Bool().Draw(rt, "connected"), list("capabilities"), list("effective")
		want := false
		for _, name := range capabilities {
			want = want || name == "phone_health"
		}
		for _, name := range effective {
			want = want || name == "module.health"
		}
		if got := HealthModuleAllowed(connected, capabilities, effective); got != (connected && want) {
			rt.Fatalf("connected=%t capabilities=%v effective=%v: allowed=%t", connected, capabilities, effective, got)
		}
	})
}
