package taskcaps

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

// helloOracle is the pre-merge health/phone-tool rule: the module switch is off only when the marker is
// authoritative and neither the capability nor module.<id> flag is announced.
func helloOracle(connected, announced bool, caps, moduleFeatures []string, moduleID, capability string) bool {
	known := connected && announced
	return known && !ModuleSwitchAllowed(connected, caps, moduleFeatures, moduleID, capability)
}

// reportOracle is the pre-merge extension-report rule: an explicit On=false entry drops; without the marker or a
// matching report entry the extension is treated as on (report not arrived / still loading).
func reportOracle(connected, announced bool, moduleID string, providers []extwire.ModuleProvider) bool {
	if !connected || !announced {
		return false
	}
	for _, p := range providers {
		if string(p.ID) == moduleID {
			return !p.On
		}
	}
	return false
}

// TestModuleChoiceOffMatchesPreMergeRules randomizes the hello and report state and compares the merged rule to
// both implementations it replaced, each on its owning domain.
func TestModuleChoiceOffMatchesPreMergeRules(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		connected := rapid.Bool().Draw(rt, "connected")
		announced := rapid.Bool().Draw(rt, "announced")
		capsList := []string{"cap_a", "cap_b", "phone_health", "meeting_conversation"}
		capability := capsList[rapid.IntRange(0, len(capsList)-1).Draw(rt, "cap")]
		modules := []string{"health", "recording", "voice", "m"}
		moduleID := modules[rapid.IntRange(0, len(modules)-1).Draw(rt, "module")]
		extension := rapid.Bool().Draw(rt, "extension")

		var caps, flags []string
		for _, c := range []string{"cap_a", "cap_b", "phone_health", "meeting_conversation"} {
			if rapid.Bool().Draw(rt, "cap_"+c) {
				caps = append(caps, c)
			}
		}
		var providers []extwire.ModuleProvider
		for _, id := range []string{"health", "recording", "voice"} {
			if rapid.Bool().Draw(rt, "provider_"+id) {
				providers = append(providers, extwire.ModuleProvider{ID: extwire.ModuleID(id), On: rapid.Bool().Draw(rt, "on_"+id)})
			}
		}
		// Production projects approved providers into the module features and filters an off module's
		// capability from the hello; reproduce that projection so the two old rules share one state.
		for _, f := range []string{"module.health", "module.recording", "module.voice"} {
			if rapid.Bool().Draw(rt, "flag_"+f) {
				flags = append(flags, f)
			}
		}
		if announced && connected {
			flags = append(flags, ModulesMarker)
		}
		if extension {
			for _, provider := range providers {
				flag := "module." + string(provider.ID)
				if provider.On {
					flags = append(flags, flag)
				} else {
					flags = slices.DeleteFunc(flags, func(f string) bool { return f == flag })
					if string(provider.ID) == moduleID {
						caps = slices.DeleteFunc(caps, func(c string) bool { return c == capability })
					}
				}
			}
		}

		state := NewModuleState(connected, caps, flags, announced)
		merged := state.ChoiceOff(capability, moduleID, extension, providers)

		if extension {
			if want := reportOracle(connected, announced, moduleID, providers); merged != want {
				rt.Fatalf("extension domain: merged=%v report-oracle=%v state=%+v providers=%+v", merged, want, state, providers)
			}
			return
		}
		if want := helloOracle(connected, announced, caps, flags, moduleID, capability); merged != want {
			rt.Fatalf("builtin domain: merged=%v hello-oracle=%v state=%+v", merged, want, state)
		}
	})
}

// TestModuleChoiceOffExtensionLoadingIsOn documents the one intentional divergence between the two old rules:
// for an extension module with no approved report yet, hello absence looks "off", but the merged report rule keeps
// the feature on because the provider may still be loading.
func TestModuleChoiceOffExtensionLoadingIsOn(t *testing.T) {
	state := NewModuleState(true, nil, nil, true)
	if state.ChoiceOff("meeting_conversation", "recording", true, nil) {
		t.Fatal("a missing extension report must be treated as loading/on, not off")
	}
	providers := []extwire.ModuleProvider{{ID: "recording", On: false}}
	if !state.ChoiceOff("meeting_conversation", "recording", true, providers) {
		t.Fatal("an explicit report On=false must be off")
	}
	providers[0].On = true
	if state.ChoiceOff("meeting_conversation", "recording", true, providers) {
		t.Fatal("report On=true while capabilities load must stay on")
	}
}

// TestModuleChoiceOffBuiltinHealthKeepsModuleFlag pins the water-reminder states: marker + module.health on,
// marker + another module off, no marker on.
func TestModuleChoiceOffBuiltinHealthStates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connected bool
		announced bool
		caps      []string
		flags     []string
		wantOff   bool
	}{
		{"explicitly disabled", true, true, nil, []string{"modules", "module.voice"}, true},
		{"module flag on", true, true, nil, []string{"modules", "module.health"}, false},
		{"capability on", true, true, []string{"phone_health"}, nil, false},
		{"no handshake", false, false, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewModuleState(tc.connected, tc.caps, tc.flags, tc.announced)
			if got := state.ChoiceOff("phone_health", "health", false, nil); got != tc.wantOff {
				t.Fatalf("ChoiceOff = %v, want %v", got, tc.wantOff)
			}
		})
	}
}
