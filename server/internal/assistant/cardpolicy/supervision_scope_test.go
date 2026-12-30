package cardpolicy

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestSupervisionScopeKeepsTheOlderSwitch(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name, scope string
		toOwner     *bool
		want        string
	}{
		{"nothing set", "", nil, SupervisionMainOnly},
		{"the older switch is off", "", &off, SupervisionMainOnly},
		{"the older switch is on", "", &on, SupervisionOff},
		{"main_only wins over the older switch", SupervisionMainOnly, &on, SupervisionMainOnly},
		{"supervised wins over the older switch", SupervisionSupervised, &on, SupervisionSupervised},
		{"all wins over the older switch", SupervisionAll, &on, SupervisionAll},
		{"off wins over the older switch", SupervisionOff, &off, SupervisionOff},
		{"an unknown scope, the older switch on", "sometimes", &on, SupervisionOff},
		{"an unknown scope", "sometimes", nil, SupervisionMainOnly},
	} {
		if got := SupervisionScope(tc.scope, tc.toOwner); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestEffectiveSupervisionScopeCollapsesToOffWhenAutoSupervisionOff(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name, scope   string
		toOwner       *bool
		autoSupervise bool
		want          string
	}{
		{"default main_only with auto supervision on", "", nil, true, SupervisionMainOnly},
		{"default main_only with auto supervision off", "", nil, false, SupervisionOff},
		{"supervised with auto supervision on", SupervisionSupervised, &off, true, SupervisionSupervised},
		{"supervised with auto supervision off", SupervisionSupervised, &off, false, SupervisionOff},
		{"all with auto supervision on", SupervisionAll, &off, true, SupervisionAll},
		{"all with auto supervision off", SupervisionAll, &off, false, SupervisionOff},
		{"off stays off with auto supervision on", SupervisionOff, &on, true, SupervisionOff},
		{"off stays off with auto supervision off", SupervisionOff, &on, false, SupervisionOff},
		{"unknown scope with auto supervision off", "unexpected", nil, false, SupervisionOff},
	} {
		if got := EffectiveSupervisionScope(tc.scope, tc.toOwner, tc.autoSupervise); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestEffectiveSupervisionScopeProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scope := rapid.OneOf(
			rapid.SampledFrom(append(SupervisionScopes(), "", "unknown")),
			rapid.String(),
		).Draw(t, "scope")
		var toOwner *bool
		switch rapid.IntRange(0, 2).Draw(t, "toOwnerState") {
		case 1:
			v := false
			toOwner = &v
		case 2:
			v := true
			toOwner = &v
		}
		autoOn := rapid.Bool().Draw(t, "autoSupervisionOn")
		configured := SupervisionScope(scope, toOwner)
		effective := EffectiveSupervisionScope(scope, toOwner, autoOn)
		if !slices.Contains(SupervisionScopes(), effective) {
			t.Fatalf("effective scope %q is not a known scope", effective)
		}
		if !autoOn && effective != SupervisionOff {
			t.Fatalf("autoSupervisionOn=false must collapse effective scope to %q, got %q (configured=%q)", SupervisionOff, effective, configured)
		}
		if autoOn && effective != configured {
			t.Fatalf("autoSupervisionOn=true must match configured scope %q, got %q", configured, effective)
		}
	})
}

func TestProtectedInternalAndNonOwnerAgentCardSources(t *testing.T) {
	protected := []string{"confirm_outbound", "extension_approval", "tool_permission", "device_control"}
	ordinary := []string{"agent_permission", "agent_question", "agent_plan"}
	other := []string{"", "ask_user", "agent_cards_to_owner", "owner_irreversible", "outbound_write", "agent_secret_form", "owner_turn_question"}
	for _, src := range protected {
		if !ProtectedInternalCardSource(src) || IsNonOwnerAgentCardSource(src) {
			t.Fatalf("protected source %q misclassified", src)
		}
	}
	for _, src := range ordinary {
		if ProtectedInternalCardSource(src) || !IsNonOwnerAgentCardSource(src) {
			t.Fatalf("ordinary source %q misclassified", src)
		}
	}
	for _, src := range other {
		if ProtectedInternalCardSource(src) || IsNonOwnerAgentCardSource(src) {
			t.Fatalf("other source %q misclassified", src)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		src := rapid.OneOf(
			rapid.SampledFrom(slices.Concat(protected, ordinary, other)),
			rapid.String(),
		).Draw(t, "src")
		if ProtectedInternalCardSource(src) && IsNonOwnerAgentCardSource(src) {
			t.Fatalf("source %q cannot be both protected internal and ordinary agent", src)
		}
	})
}
