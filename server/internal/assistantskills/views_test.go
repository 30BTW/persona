package assistantskills

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPersonaViewSkillExamplesAreValid(t *testing.T) {
	raw, err := fs.ReadFile(builtin, "persona-views/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	blocks := wire.AssistantViewBlocks(text)
	if len(blocks) != 1 { // one card that chooses, opens a detail page and submits a form
		t.Fatalf("skill has %d examples, want 1", len(blocks))
	}
	for _, block := range blocks {
		if _, err := block.Parse(); err != nil {
			t.Fatalf("skill teaches an invalid view: %v", err)
		}
	}
	for _, want := range []string{
		"view_show", "view_update", "view_get", "submit=true", "ask_user", "fallback", "自动运行", "getBoundingClientRect",
		"## Module: chart", "## Module: diagram", "## Module: interactive", "## Module: matrix", "## Module: form", "## Module: html_fallback",
		"Seamless", "UI v14", "Action.set", "control_bar",
		"v3.5", "Borderless Seamless Flat", "90 / 8 / 2", "Slate-Indigo", "Warm Ochre", "Botanical Teal-Sage", "Muted Iris", "Terracotta",
		"tabular-nums", "#2563eb", "nested boxes", "dividing lines",
		// All 25 mandatory --p-* semantic CSS variables.
		"--p-page", "--p-canvas", "--p-surface", "--p-inset", "--p-hover",
		"--p-ink", "--p-ink-2", "--p-ink-3", "--p-border", "--p-border-strong",
		"--p-accent", "--p-accent-ink", "--p-accent-tint",
		"--p-green", "--p-green-tint", "--p-orange", "--p-orange-tint",
		"--p-red", "--p-red-tint", "--p-ai", "--p-ai-tint",
		"--p-font-sans", "--p-font-mono", "--p-radius-card", "--p-radius-control",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("skill lost rich view guidance: %s", want)
		}
	}
}

func TestPersonaViewSkillFrontmatterProactiveTriggers(t *testing.T) {
	raw, err := fs.ReadFile(builtin, "persona-views/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(raw), "---\n", 3)
	if len(parts) < 3 {
		t.Fatalf("missing YAML frontmatter in persona-views/SKILL.md")
	}
	frontmatter := parts[1]
	var desc string
	for _, line := range strings.Split(frontmatter, "\n") {
		if strings.HasPrefix(line, "description:") {
			desc = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
			break
		}
	}
	if desc == "" {
		t.Fatalf("frontmatter missing description: %q", frontmatter)
	}
	for _, want := range []string{
		"Use before constructing persona-view",
		"proactively",
		"mechanisms",
		"algorithms",
		"memory",
		"formulas",
		"interactive parameter calculators",
		"comparisons",
		"choices",
		"forms",
		"dashboards",
		"text_only",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("persona-views frontmatter description missing %q: %q", want, desc)
		}
	}
}
