package permissions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func state(tier, mode, policy string, reversible *bool) Settings {
	return Settings{v: stored{PermissionTier: tier, DefaultPermissionMode: mode, OrchestrationPolicy: policy, AutoApproveReversibleSettings: reversible}}
}

func TestValidatePermissionTierHTTP(t *testing.T) {
	yes := true
	no := false

	// Escalating to bypassPermissions or legacy autonomous requires confirm_autonomous: true.
	for _, raw := range []string{`"bypassPermissions"`, `"autonomous"`} {
		for _, confirm := range []*bool{nil, &no} {
			var out string
			code, err := ValidatePermissionTierHTTP(json.RawMessage(raw), confirm, &out)
			if err == nil || code != CodeFullAccessConfirmRequired || out != "" {
				t.Fatalf("raw=%s confirm=%v: got code=%q err=%v out=%q, want %s", raw, confirm, code, err, out, CodeFullAccessConfirmRequired)
			}
		}
		var out string
		code, err := ValidatePermissionTierHTTP(json.RawMessage(raw), &yes, &out)
		if err != nil || code != "" || out != proto.ModeBypass {
			t.Fatalf("raw=%s confirm=true: got code=%q err=%v out=%q", raw, code, err, out)
		}
	}

	// Downgrades and legacy values succeed without confirm_autonomous and normalize safely.
	cases := []struct {
		raw  string
		want string
	}{
		{`"default"`, proto.ModeDefault},
		{`"acceptEdits"`, dispatchcap.TierAcceptEdits},
		{`"auto"`, "auto"},
		{`"plan"`, proto.ModeDefault},
		{`"guided"`, proto.ModeDefault},
		{`"model_led"`, proto.ModeDefault},
	}
	for _, tc := range cases {
		var out string
		code, err := ValidatePermissionTierHTTP(json.RawMessage(tc.raw), nil, &out)
		if err != nil || code != "" || out != tc.want {
			t.Fatalf("raw=%s: got code=%q err=%v out=%q, want %q", tc.raw, code, err, out, tc.want)
		}
	}

	// Invalid payloads fail closed.
	for _, bad := range []string{`""`, `null`, `true`, `42`, `"invalid"`, `{}`} {
		var out string
		if _, err := ValidatePermissionTierHTTP(json.RawMessage(bad), &yes, &out); err == nil {
			t.Fatalf("raw=%s: expected error, got out=%q", bad, out)
		}
	}
}

func TestPermissionTierToolChange(t *testing.T) {
	// Escalation to full access stamps DecisionInPerson so only the owner can approve.
	tier, summary, unchanged, class, cardFn, err := PermissionTierChange(json.RawMessage(`"bypassPermissions"`), dispatchcap.TierDefault, true)
	if err != nil || unchanged || tier != dispatchcap.TierFullAccess || class != proto.DecisionInPerson || cardFn == nil {
		t.Fatalf("escalation: tier=%q unchanged=%v class=%q err=%v", tier, unchanged, class, err)
	}
	if !strings.Contains(summary, "bypassPermissions") {
		t.Fatalf("summary = %q", summary)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if text := cardFn(lang); !strings.Contains(text, "default") || !strings.Contains(text, "bypassPermissions") {
			t.Fatalf("cardFn(%q) = %q", lang, text)
		}
	}

	// Unchanged legacy alias reports unchanged without store write.
	tier, summary, unchanged, class, _, err = PermissionTierChange(json.RawMessage(`"plan"`), dispatchcap.TierDefault, false)
	if err != nil || !unchanged || tier != dispatchcap.TierDefault || class != "" || !strings.Contains(summary, "unchanged") {
		t.Fatalf("unchanged legacy: tier=%q unchanged=%v class=%q summary=%q err=%v", tier, unchanged, class, summary, err)
	}

	// acceptEdits is a first-class canonical tier (not a legacy alias).
	tier, summary, unchanged, class, _, err = PermissionTierChange(json.RawMessage(`"acceptEdits"`), dispatchcap.TierDefault, true)
	if err != nil || unchanged || tier != dispatchcap.TierAcceptEdits || class != "" || strings.Contains(summary, "legacy") {
		t.Fatalf("acceptEdits change: tier=%q unchanged=%v class=%q summary=%q err=%v", tier, unchanged, class, summary, err)
	}

	// Missing store fails closed on actual change.
	if _, _, _, _, _, err := PermissionTierChange(json.RawMessage(`"auto"`), dispatchcap.TierDefault, false); err == nil {
		t.Fatal("expected error when store is absent")
	}

	// Unsynced persisted state (e.g. legacy profile without explicit permission_tier or mismatched derived fields)
	// must NOT be treated as unchanged even when target == before; escalating to bypassPermissions still stamps DecisionInPerson.
	if state("", proto.ModeBypass, OrchestrationGuided, nil).InSync(nil) {
		t.Fatal("empty explicit permission_tier must not report persistedInSync=true")
	}
	yes, no := true, false
	if !state(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &yes).InSync(&yes) {
		t.Fatal("fully synchronized bypassPermissions state should report persistedInSync=true")
	}
	if state(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationGuided, &yes).InSync(&yes) ||
		state(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &no).InSync(&yes) ||
		state(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &yes).InSync(nil) {
		t.Fatal("mismatched derived fields must report persistedInSync=false")
	}
	tier, _, unchanged, class, cardFn, err = PermissionTierChangeWithSync(json.RawMessage(`"bypassPermissions"`), dispatchcap.TierFullAccess, false, true)
	if err != nil || unchanged || tier != dispatchcap.TierFullAccess || class != proto.DecisionInPerson || cardFn == nil {
		t.Fatalf("unsynced re-save to bypassPermissions: tier=%q unchanged=%v class=%q cardFn=%v err=%v", tier, unchanged, class, cardFn != nil, err)
	}
}

func TestTierAndPolicyWritesStayInSync(t *testing.T) {
	statePool := []string{
		"", " ", "default", "acceptEdits", "auto", "bypassPermissions",
		"plan", "guided", "model_led", "autonomous", "AUTONOMOUS",
		"bypass", "danger", "unknown",
	}
	validToolTargets := []string{
		"default", "acceptEdits", "auto", "bypassPermissions",
		"plan", "guided", "model_led", "autonomous",
	}
	drawOptBool := func(t *rapid.T, name string) *bool {
		switch rapid.IntRange(0, 2).Draw(t, name) {
		case 0:
			return nil
		case 1:
			v := false
			return &v
		default:
			v := true
			return &v
		}
	}

	rapid.Check(t, func(t *rapid.T) {
		explicitTier := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "explicitTier")
		defaultMode := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "defaultMode")
		orchPolicy := rapid.OneOf(rapid.SampledFrom(statePool), rapid.String()).Draw(t, "orchPolicy")
		reversible := drawOptBool(t, "reversible")
		parkWatch := drawOptBool(t, "parkWatch")
		hasStore := rapid.Bool().Draw(t, "hasStore")

		inSync := state(explicitTier, defaultMode, orchPolicy, reversible).InSync(parkWatch)
		parsedTier, parsedOK := dispatchcap.ParsePermissionTier(explicitTier)
		if !parsedOK && inSync {
			t.Fatalf("PermissionTierPersistedInSync reported true for non-canonical explicitTier=%q", explicitTier)
		}
		if inSync {
			eff := dispatchcap.DeriveGlobalEffects(parsedTier)
			if strings.TrimSpace(defaultMode) != eff.DefaultPermissionMode() ||
				NormalizeOrchestrationPolicy(orchPolicy) != eff.OrchestrationPolicy() ||
				reversible == nil || *reversible != eff.AutoApproveReversibleSettings() ||
				parkWatch == nil || *parkWatch != eff.ParkWatchAutoApprove() {
				t.Fatalf("inSync=true despite field mismatch: tier=%q mode=%q orch=%q rev=%v watch=%v eff=%+v",
					explicitTier, defaultMode, orchPolicy, reversible, parkWatch, eff)
			}
		}

		// PermissionTierChangeWithSync never skips an unsynced persisted state as unchanged,
		// and always stamps DecisionInPerson whenever writing bypassPermissions.
		resolvedBefore := dispatchcap.ResolveGlobalTier(explicitTier, defaultMode, orchPolicy)
		rawTarget := rapid.SampledFrom(validToolTargets).Draw(t, "target")
		rawJSON, _ := json.Marshal(rawTarget)
		wantTier := dispatchcap.NormalizePermissionTier(rawTarget)

		gotTier, _, unchanged, class, cardFn, err := PermissionTierChangeWithSync(rawJSON, resolvedBefore, inSync, hasStore)
		if wantTier == resolvedBefore && inSync {
			if err != nil || !unchanged || gotTier != wantTier || class != "" || cardFn != nil {
				t.Fatalf("expected unchanged for synced identical tier=%q: got tier=%q unchanged=%v class=%q err=%v",
					wantTier, gotTier, unchanged, class, err)
			}
		} else if !hasStore {
			if err == nil || unchanged {
				t.Fatalf("expected missing-store error for non-unchanged write: unchanged=%v err=%v", unchanged, err)
			}
		} else {
			if err != nil || unchanged || gotTier != wantTier || cardFn == nil {
				t.Fatalf("expected active write for target=%q (before=%q inSync=%v): got tier=%q unchanged=%v err=%v",
					wantTier, resolvedBefore, inSync, gotTier, unchanged, err)
			}
			wantClass := PermissionTierDecisionClass(wantTier)
			if class != wantClass {
				t.Fatalf("DecisionClass(%q) = %q, want %q", wantTier, class, wantClass)
			}
			// Applying the tier from any initial drifted state must leave the stored state strictly in sync.
			s, watch := state(explicitTier, defaultMode, orchPolicy, reversible), parkWatch
			if s.SetTier(gotTier, &watch); !s.InSync(watch) || s.Tier() != gotTier {
				t.Fatalf("SetTier(%q) left %+v, watch %v", gotTier, s, watch)
			}
		}

		// Writing autonomous always reaches full access, in sync.
		s, watch := state(explicitTier, defaultMode, orchPolicy, reversible), parkWatch
		if s.SetPolicy(OrchestrationAutonomous, &watch); s.SavedTier() != dispatchcap.TierFullAccess || !s.InSync(watch) {
			t.Fatalf("autonomous left %+v, watch %v", s, watch)
		}
		// Writing guided ends full access, in sync, and is what is stored from any state.
		s, watch = state(explicitTier, defaultMode, orchPolicy, reversible), parkWatch
		s.SetPolicy(OrchestrationGuided, &watch)
		if s.SavedPolicy() != OrchestrationGuided || explicitTier == dispatchcap.TierFullAccess && (s.SavedTier() != dispatchcap.TierDefault || !s.InSync(watch) || s.Autonomous()) {
			t.Fatalf("guided left %+v, watch %v", s, watch)
		}
		// A tier in a request decides alone, in sync.
		s, watch = state(explicitTier, defaultMode, orchPolicy, reversible), parkWatch
		if err := s.Patch(&wantTier, new(OrchestrationAutonomous), new(proto.ModeBypass), false, &watch); err != nil || !s.InSync(watch) || s.Tier() != wantTier {
			t.Fatalf("Patch(%q) left %+v, watch %v, err %v", wantTier, s, watch, err)
		}
		// An older client's bypassPermissions on a lower tier is refused unconfirmed, and changes nothing.
		if parsedOK && parsedTier != dispatchcap.TierFullAccess {
			confirmed := rapid.Bool().Draw(t, "confirmed")
			before := state(parsedTier, defaultMode, orchPolicy, reversible)
			s, watch = before, parkWatch
			err := s.Patch(nil, nil, new(proto.ModeBypass), confirmed, &watch)
			if !confirmed && (err != ErrConfirmRequired || s != before || watch != parkWatch) {
				t.Fatalf("unconfirmed bypass on %q: %+v, err %v", parsedTier, s, err)
			}
			if confirmed && (err != nil || s.SavedTier() != dispatchcap.TierFullAccess || !s.InSync(watch)) {
				t.Fatalf("confirmed bypass on %q: %+v, err %v", parsedTier, s, err)
			}
		}
	})
}
