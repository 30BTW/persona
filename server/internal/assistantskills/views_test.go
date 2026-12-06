package assistantskills

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPersonaViewSkillExamplesMatchWireSchema(t *testing.T) {
	raw, err := fs.ReadFile(builtin, "persona-views/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := wire.FencedBlocks(string(raw), "persona-view")
	if len(blocks) == 0 {
		t.Fatal("persona-views/SKILL.md has no persona-view examples")
	}
	for i, block := range blocks {
		t.Run(fmt.Sprintf("example_%d", i+1), func(t *testing.T) {
			if _, err := block.Parse(); err != nil {
				t.Fatalf("invalid persona-view example: %v", err)
			}
		})
	}
}

func TestPersonaViewSkillGuidance(t *testing.T) {
	raw, err := fs.ReadFile(builtin, "persona-views/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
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
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	var desc string
	for _, skill := range List(t.TempDir(), Selection{}) {
		if skill.Name == viewsGuideName && skill.Source == "builtin" {
			desc = skill.Description
			break
		}
	}
	if desc == "" {
		t.Fatal("built-in persona-views skill has no catalog description")
	}
	for _, want := range []string{
		"Use before constructing persona-view",
		"proactively",
		"mechanisms",
		"algorithms",
		"memory",
		"formulas",
		"interactive parameter calculators",
		"quantitative comparisons",
		"multi-dimensional metrics",
		"statistical summaries",
		"distributions",
		"breakdowns",
		"structured data analysis",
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
