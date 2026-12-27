package proto

import (
	"testing"
)

// The hub advertises tiered cross-computer Base URLs (remote_base_url and machine_base_urls) as one feature,
// appended from the domain file so the frozen Features literal in proto.go stays unchanged. The hub's hello and
// /api/v1/health publish proto.Features as-is, so this entry is what clients gate those fields on.
func TestLauncherRemoteBaseURLsFeatureAdvertised(t *testing.T) {
	const feature = "launcher_remote_base_urls"
	seen := 0
	for _, f := range Features {
		if f == feature {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("Features lists %q %d time(s), want exactly once: %v", feature, seen, Features)
	}
}
