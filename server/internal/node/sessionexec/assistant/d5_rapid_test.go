package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidIdleThresholdIsThreeQuarters pins the compaction trigger to 75% of
// the effective window for every positive window.
func TestRapidIdleThresholdIsThreeQuarters(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		window := rapid.IntRange(1, 1_000_000).Draw(t, "window")
		got := IdleThreshold(window)
		if got != window/4*3 {
			t.Fatalf("IdleThreshold(%d) = %d", window, got)
		}
		if got > window {
			t.Fatalf("threshold %d above window %d", got, window)
		}
	})
}

// TestRapidSmallerCapacityKeepsConservativeBound verifies the smallest
// positive declaration always wins and zero means "not declared".
func TestRapidSmallerCapacityKeepsConservativeBound(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := rapid.IntRange(0, 1_000_000).Draw(t, "a")
		b := rapid.IntRange(0, 1_000_000).Draw(t, "b")
		got := SmallerCapacity(a, b)
		switch {
		case b > 0 && (a <= 0 || b < a):
			if got != b {
				t.Fatalf("SmallerCapacity(%d,%d)=%d want %d", a, b, got, b)
			}
		default:
			if got != a {
				t.Fatalf("SmallerCapacity(%d,%d)=%d want %d", a, b, got, a)
			}
		}
	})
}

// TestRapidCheckGuestToolsAdmissionBounds covers the 1..limit and identifier
// grammar invariants across every guest kind.
func TestRapidCheckGuestToolsAdmissionBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{GuestMeeting, "larkx_dm", GuestBotGroup, GuestDefault, "extension", ""}).Draw(t, "kind")
		limit := GuestMaxTools
		if kind == GuestMeeting || kind == "larkx_dm" || kind == GuestBotGroup {
			limit = GuestMaxMeetingTools
		}
		// Empty and over-limit lists are always rejected.
		if err := CheckGuestToolsForKind(kind, nil); err == nil {
			t.Fatalf("empty tools accepted for kind %q", kind)
		}
		over := make([]string, limit+1)
		for i := range over {
			over[i] = "tool_name"
		}
		if err := CheckGuestToolsForKind(kind, over); err == nil {
			t.Fatalf("%d tools accepted above limit %d for kind %q", len(over), limit, kind)
		}
		// A single well-formed identifier is accepted for every kind.
		if err := CheckGuestToolsForKind(kind, []string{"a1_b"}); err != nil {
			t.Fatalf("valid tool rejected for kind %q: %v", kind, err)
		}
		// Any identifier with an uppercase, dash or leading digit is rejected.
		bad := rapid.SampledFrom([]string{"Bad", "a-b", "1abc", "a b", "a.b", "tool!"}).Draw(t, "bad")
		if err := CheckGuestToolsForKind(kind, []string{bad}); err == nil {
			t.Fatalf("invalid tool %q accepted for kind %q", bad, kind)
		}
	})
}

// TestRapidGuestPathContainmentSymmetry checks the prefix relation against
// lexical nesting for generated paths.
func TestRapidGuestPathContainmentSymmetry(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		root := rapid.SampledFrom([]string{
			"/home/u/.persona/guest-meeting",
			"/home/u/" + compat.StateDir + "/guest",
			"/data/state/guest-meeting",
		}).Draw(t, "root")
		segments := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9-]{1,12}`), 0, 4).Draw(t, "segments")
		child := root
		for _, s := range segments {
			child += "/" + s
		}
		if !PathEqualOrUnder(child, root) {
			t.Fatalf("nested %q not under %q", child, root)
		}
		if PathEqualOrUnder(root, child) && child != root {
			t.Fatalf("root %q reported under child %q", root, child)
		}
		// A sibling with a shared prefix but different next component is not under.
		sibling := root + "-evil/child"
		if PathEqualOrUnder(sibling, root) {
			t.Fatalf("prefix sibling %q wrongly under %q", sibling, root)
		}
	})
}

// TestRapidAutomaticCompactOriginTagging verifies only a bound auto boundary
// for the current history is tagged, other boundaries stay manual, and the
// input slice is not mutated.
func TestRapidAutomaticCompactOriginTagging(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		history := rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "history")
		boundary := rapid.StringMatching(`[a-f0-9-]{36}`).Draw(t, "boundary")
		records := []recordwire.AutomaticCompact{{AfterSeq: 10, History: history, Boundary: boundary}}
		items := []proto.Item{
			{ID: boundary, Seq: 11, Compact: &proto.Compact{Trigger: "manual"}},
			{ID: "later-manual", Seq: 12, Compact: &proto.Compact{Trigger: "manual"}},
		}
		tagged := TagAutomaticCompactItems(items, records, history)
		if tagged[0].Compact.Trigger != "auto" {
			t.Fatalf("bound boundary not tagged: %+v", tagged[0].Compact)
		}
		if tagged[1].Compact.Trigger != "manual" {
			t.Fatalf("unbound boundary gained auto trigger: %+v", tagged[1].Compact)
		}
		if items[0].Compact.Trigger != "manual" {
			t.Fatal("tagging mutated the input slice")
		}
		// A replaced history does not inherit the attribution.
		other := TagAutomaticCompactItems(items[:1], records, history+"-replacement")
		if other[0].Compact.Trigger != "manual" {
			t.Fatalf("replacement history inherited attribution: %+v", other[0].Compact)
		}
	})
}

// TestRapidReportedWindowPicksMostRead checks the reported-window selection
// invariant over generated model usage.
func TestRapidReportedWindowPicksMostRead(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		usage := map[string]ModelUsage{}
		models := rapid.SliceOfN(rapid.StringMatching(`[a-z]{3}-[0-9]`), 1, 5).Draw(t, "models")
		target := models[0]
		for _, m := range models {
			usage[m] = ModelUsage{
				Input:         rapid.IntRange(0, 1_000_000).Draw(t, "input"),
				CacheRead:     rapid.IntRange(0, 1_000_000).Draw(t, "cache"),
				ContextWindow: rapid.SampledFrom([]int{128000, 200000, 1000000}).Draw(t, "window"),
			}
		}
		got := ReportedWindow(usage, target)
		want := usage[target].ContextWindow
		if got != want {
			t.Fatalf("ReportedWindow(target=%q)=%d want %d", target, got, want)
		}
		if strings.TrimSpace(target) == "" {
			t.Fatal("target must be non-empty")
		}
	})
}
