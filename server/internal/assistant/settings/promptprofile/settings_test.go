package promptprofile

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
)

// Every prompt switch resolves strictly from its own stored value and independent default; permission and orchestration
// tiers never override it, and persona_settings get reports source "default" or "setting" only.
func TestPromptSwitchesIndependentOfTier(t *testing.T) {
	const (
		def     = "source: default"
		setting = "source: setting"
	)
	for _, tc := range []struct {
		keys           []string
		unset, off, on bool
	}{
		{[]string{RuntimeSlimKey, ContextDedupKey}, true, false, true},
		{[]string{WorkerSlimKey, DirectKey}, false, false, true},
	} {
		for _, key := range tc.keys {
			for _, saved := range []struct {
				turn           func(*Settings)
				want           bool
				source, stored string
			}{
				{func(*Settings) {}, tc.unset, def, "unset"},
				{func(s *Settings) { s.Turn(key, false) }, tc.off, setting, "false"},
				{func(s *Settings) { s.Turn(key, true) }, tc.on, setting, "true"},
			} {
				var s Settings
				saved.turn(&s)
				on := "false"
				if saved.want {
					on = "true"
				}
				got := map[string]func() bool{RuntimeSlimKey: s.RuntimeSlim, ContextDedupKey: s.ContextDedup, WorkerSlimKey: s.WorkerSlim, DirectKey: s.Direct}[key]()
				status := on + " (effective: " + on + ", " + saved.source + ", stored: " + saved.stored + ")"
				if got != saved.want || s.Status(key) != status {
					t.Errorf("%s stored %s = %t, %q; want %q", key, saved.stored, got, s.Status(key), status)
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
	if s.Direct() || s.ContextDedup() || s.WorkGuide() || s.Saved(RuntimeSlimKey) {
		t.Fatalf("applied settings = %+v", s)
	}
}

// The catalog states each switch's own default and independence from permission/orchestration tiers.
func TestCatalogStatesTheDefaults(t *testing.T) {
	for key, want := range map[string][]string{
		RuntimeSlimKey:  {"on by default", "false", "default true", "independent"},
		ContextDedupKey: {"on by default", "false", "default true", "independent"},
		WorkerSlimKey:   {"off by default", "default false", "independent"},
		DirectKey:       {"off by default", "default false", "independent"},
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
