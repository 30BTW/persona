package models

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// BriefingHintsSnapshot projects only canonical explicit styles onto the direct snapshot; the assistant root package
// keeps the wiring one-line and the projection test lives here to keep its line counts shrink-guarded.
func TestBriefingHintsSnapshot(t *testing.T) {
	s, _ := defaultsHubSR(t)
	ctx := context.Background()
	saveTiersSR(t, s, map[string]ModelTier{
		"core":  {Launcher: "gateway", Model: "gw-core", BriefingStyle: "outcome"},
		"guard": {Launcher: "claude", Model: "m-guard", BriefingStyle: "guided"},
		"plain": {Launcher: "claude"},
	})
	got := BriefingHintsSnapshot(ctx, s, prompts.Snapshot{Language: "English"})
	if len(got.BriefingHints) != 2 {
		t.Fatalf("hints = %+v, want core outcome + guard guided only", got.BriefingHints)
	}
	if got.BriefingHints[0] != (prompts.BriefingHint{Handle: "core", Style: "outcome"}) ||
		got.BriefingHints[1] != (prompts.BriefingHint{Handle: "guard", Style: "guided"}) {
		t.Fatalf("hints order/content = %+v", got.BriefingHints)
	}
	rendered := prompts.RenderSnapshotDirect(got, "English")
	for _, want := range []string{"@core outcome", "@guard guided"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("direct render missing %q:\n%s", want, rendered)
		}
	}

	// A catalog with no explicit style leaves the snapshot untouched (no hint line).
	saveTiersSR(t, s, map[string]ModelTier{"plain": {Launcher: "claude"}})
	empty := BriefingHintsSnapshot(ctx, s, prompts.Snapshot{Language: "English"})
	if len(empty.BriefingHints) != 0 || strings.Contains(prompts.RenderSnapshotDirect(empty, "English"), "brief") {
		t.Fatalf("default-only catalog must add no hint: %+v", empty.BriefingHints)
	}
}
