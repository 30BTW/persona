package prompts

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestRouterSystemPromptGolden(t *testing.T) {
	if !slices.Contains(Names(), "assistant/router_system_prompt") {
		t.Fatal("assistant/router_system_prompt missing from centralized prompt inventory")
	}

	header := RenderRouterSafetyBoundaryHeader()
	assertGoldenFile(t, filepath.Join("testdata", "router_system_prompt.header.golden"), header)

	framed := RenderRouterSystemPrompt(RouterSystemPrompt{Instructions: "  Focus strictly on energy triage.  "})
	assertGoldenFile(t, filepath.Join("testdata", "router_system_prompt.framed.golden"), framed)

	if got := RenderRouterSystemPrompt(RouterSystemPrompt{Instructions: " \t\n "}); got != "" {
		t.Fatalf("whitespace-only instructions rendered %q, want empty", got)
	}

	// Custom instructions are data and must never be re-parsed as template directives.
	literal := "Keep {{.Instructions}} intact."
	wantLiteral := header + "\n\n" + literal
	if got := RenderRouterSystemPrompt(RouterSystemPrompt{Instructions: literal}); got != wantLiteral {
		t.Fatalf("literal template syntax altered:\ngot:  %q\nwant: %q", got, wantLiteral)
	}
}
