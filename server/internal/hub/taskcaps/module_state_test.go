package taskcaps

import "testing"

// A fictional feature declaration must pass through the same ModuleState gate as Health: the Hub's wiring calls
// Allowed without naming the feature, so a new family takes effect from its declaration alone.
func TestModuleStateAllowedGenericDeclaration(t *testing.T) {
	fictional := PhoneToolPolicy{module: "fictional", switchCapability: "fictional_switch"}
	for _, tc := range []struct {
		name  string
		state ModuleState
		want  bool
	}{
		{"offline", NewModuleState(false, nil, nil, false), false},
		{"capability on", NewModuleState(true, []string{"fictional_switch"}, nil, true), true},
		{"module flag on", NewModuleState(true, nil, []string{"module.fictional"}, true), true},
		{"off", NewModuleState(true, nil, nil, true), false},
		{"no gate declared", NewModuleState(false, nil, nil, false), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := fictional
			if tc.name == "no gate declared" {
				policy = PhoneToolPolicy{skipIPad: true}
			}
			if got := tc.state.Allowed(policy); got != tc.want {
				t.Fatalf("Allowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModuleStateSwitchKnownAndAllowed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connected bool
		features  []string
		caps      []string
		known     bool
		allowed   bool
	}{
		{"explicit off with marker", true, []string{"modules", "module.voice"}, nil, true, false},
		{"old built-in health on", true, []string{"modules", "module.health"}, nil, true, true},
		{"current switch capability", true, []string{"modules"}, []string{"phone_health"}, true, true},
		{"old manager without marker unknown", true, []string{"legacy_flag"}, nil, false, false},
		{"offline unknown", false, nil, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewModuleState(tc.connected, tc.caps, ModuleFeatures(tc.features), ModulesAnnounced(tc.features))
			if state.SwitchKnown() != tc.known {
				t.Fatalf("SwitchKnown = %v, want %v", state.SwitchKnown(), tc.known)
			}
			if got := state.SwitchAllowed("health", "phone_health"); got != tc.allowed {
				t.Fatalf("SwitchAllowed = %v, want %v", got, tc.allowed)
			}
		})
	}
}
