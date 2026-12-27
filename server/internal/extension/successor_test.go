package extension

import (
	"testing"

	"pgregory.net/rapid"
)

// The first handoff accepts every non-empty market version regardless of
// ordering; after cutover only a strictly newer SemVer is accepted.
func TestRapidHandoffVersionOrdering(t *testing.T) {
	versions := rapid.SampledFrom([]string{"0.0.1", "1.0.0", "1.2.3", "2.0.0", "10.2.1", "0.9.9", "v1.2.3", "bad", ""})
	rapid.Check(t, func(rt *rapid.T) {
		market := versions.Draw(rt, "market")
		installed := versions.Draw(rt, "installed")
		first := rapid.Bool().Draw(rt, "firstHandoff")
		got := HandoffVersionAccepted(first, market, installed)
		if first {
			want := market != ""
			if got != want {
				rt.Fatalf("first handoff acceptance = %v, want %v (market=%q)", got, want, market)
			}
			return
		}
		// Post-cutover: for two parseable SemVer strings the oracle is an
		// independent strict comparison; the helper's own unparsable edge
		// conventions are pinned separately below.
		mv, mErr := ParseVersion(market)
		iv, iErr := ParseVersion(installed)
		if mErr == nil && iErr == nil {
			want := mv.Compare(iv) > 0
			if got != want {
				rt.Fatalf("post-cutover acceptance = %v, want strict Compare=%v (%s vs %s)", got, want, market, installed)
			}
		} else if market != "" {
			// The implementation delegates to NewerVersion for malformed input;
			// pin that delegation rather than inventing a new convention.
			if got != NewerVersion(market, installed) {
				rt.Fatalf("malformed pair must delegate to NewerVersion (%s vs %s)", market, installed)
			}
		} else if got {
			rt.Fatal("empty market version accepted after cutover")
		}
	})
}

// The malformed-version edge conventions are explicit contracts of
// NewerVersion, since the version gate reuses it after cutover.
func TestRapidHandoffVersionMalformedEdges(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		market := rapid.SampledFrom([]string{"bad", "", "v1"}).Draw(rt, "market")
		installed := rapid.SampledFrom([]string{"1.0.0", "bad", ""}).Draw(rt, "installed")
		got := HandoffVersionAccepted(false, market, installed)
		want := NewerVersion(market, installed)
		if got != want {
			rt.Fatalf("edge acceptance %v != NewerVersion %v for %q vs %q", got, want, market, installed)
		}
	})
}
