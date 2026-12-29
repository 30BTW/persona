package schedule

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
)

// Autonomous turns the relay and the fallback on whatever is saved, never the pause; under guided the saved value counts.
func TestScheduleSwitchesByTier(t *testing.T) {
	for _, key := range []string{ConclusionRelayKey, LauncherFallbackKey} {
		on := func(s RunSettings, autonomous bool) bool {
			if key == ConclusionRelayKey {
				return s.ConclusionRelay(autonomous)
			}
			return s.LauncherFallback(autonomous)
		}
		var unset, off, saved RunSettings
		off.Turn(key, false)
		saved.Turn(key, true)
		if on(unset, false) || on(off, false) || !on(saved, false) || !on(unset, true) || !on(off, true) || unset.Paused() {
			t.Errorf("%s: guided %t/%t/%t, autonomous %t/%t", key, on(unset, false), on(off, false), on(saved, false), on(unset, true), on(off, true))
		}
		if got, want := off.Status(key, true), "true (effective: true, source: orchestration_policy=autonomous, stored: false)"; got != want {
			t.Errorf("%s status = %q, want %q", key, got, want)
		}
		if entry, _, ok := describe.Lookup("assistant." + key); !ok || !strings.Contains(strings.ToLower(entry.Meta.About), "off by default") {
			t.Errorf("%s catalog entry = %+v", key, entry)
		}
	}
}
