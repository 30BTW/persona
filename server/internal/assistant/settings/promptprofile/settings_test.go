package promptprofile

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
)

// What each tier and saved value gives, and what persona_settings' get says about it. A retired or unknown tier reads as
// guided before it gets here.
func TestPromptSwitchesByTier(t *testing.T) {
	const (
		tier    = "source: orchestration_policy=autonomous"
		both    = "source: setting+orchestration_policy=autonomous"
		setting = "source: setting"
	)
	for _, tc := range []struct {
		keys              []string
		autonomous        bool
		unset, off, on    bool
		sUnset, sOff, sOn string
	}{
		{[]string{RuntimeSlimKey, ContextDedupKey}, false, true, false, true, "source: default", setting, setting},
		{[]string{RuntimeSlimKey, ContextDedupKey}, true, true, true, true, tier, tier, both},
		{[]string{WorkerSlimKey}, false, false, false, true, "source: default", setting, setting},
		{[]string{WorkerSlimKey}, true, true, true, true, tier, tier, both},
		{[]string{DirectKey}, false, false, false, false, "source: orchestration_policy=guided", "source: orchestration_policy=guided", "source: orchestration_policy=guided"},
		{[]string{DirectKey}, true, true, false, true, tier, setting, setting},
	} {
		for _, key := range tc.keys {
			for _, saved := range []struct {
				turn           func(*Settings)
				want           bool
				source, stored string
			}{
				{func(*Settings) {}, tc.unset, tc.sUnset, "unset"},
				{func(s *Settings) { s.Turn(key, false) }, tc.off, tc.sOff, "false"},
				{func(s *Settings) { s.Turn(key, true) }, tc.on, tc.sOn, "true"},
			} {
				var s Settings
				saved.turn(&s)
				on := "false"
				if saved.want {
					on = "true"
				}
				got := map[string]func(bool) bool{RuntimeSlimKey: s.RuntimeSlim, ContextDedupKey: s.ContextDedup, WorkerSlimKey: s.WorkerSlim, DirectKey: s.Direct}[key](tc.autonomous)
				status := on + " (effective: " + on + ", " + saved.source + ", stored: " + saved.stored + ")"
				if got != saved.want || s.Status(key, tc.autonomous) != status {
					t.Errorf("%s autonomous=%t stored %s = %t, %q; want %q", key, tc.autonomous, saved.stored, got, s.Status(key, tc.autonomous), status)
				}
			}
		}
	}
}

// The settings request never changes prompt_direct, and leaves a switch it does not carry alone.
func TestApplyLeavesPromptDirectAndUnsentSwitches(t *testing.T) {
	var s, patch Settings
	s.Turn(DirectKey, false)
	s.Turn(ContextDedupKey, false)
	patch.Turn(DirectKey, true)
	patch.Turn(WorkGuideKey, false)
	s.Apply(patch)
	if s.Direct(true) || s.ContextDedup(false) || s.WorkGuide() || s.Saved(RuntimeSlimKey) {
		t.Fatalf("applied settings = %+v", s)
	}
}

// The catalog states each switch's own default and how to opt out of the ones that are on.
func TestCatalogStatesTheDefaults(t *testing.T) {
	for key, want := range map[string][]string{
		RuntimeSlimKey: {"on by default", "false", "default true"}, ContextDedupKey: {"on by default", "false", "default true"},
		WorkerSlimKey: {"off by default"},
	} {
		entry, _, ok := describe.Lookup("assistant." + key)
		if !ok {
			t.Fatalf("%s is not described", key)
		}
		for _, text := range want {
			if !strings.Contains(strings.ToLower(entry.Meta.About+entry.Meta.Value), text) {
				t.Errorf("%s says %q, %q; want %q", key, entry.Meta.About, entry.Meta.Value, text)
			}
		}
	}
}
