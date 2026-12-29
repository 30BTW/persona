package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestVersionAndSkillContribution(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Contributes struct {
			Skills []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Dir   string `json:"dir"`
			} `json:"skills"`
			Connectors []struct {
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.2.0" {
		t.Fatalf("version = %q, want 0.2.0", m.Version)
	}
	for _, want := range []string{"标签", "Markdown"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "karakeep" || skill.Dir != "skills/karakeep" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: karakeep") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"karakeep_bookmarks", "karakeep_read", "karakeep_lists", "karakeep_tags",
		"karakeep_save", "karakeep_update",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"idempotent", "partial update", "Never delete bookmarks", "read-only tools",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	for _, banned := range []string{
		"Writes need explicit user confirmation",
		"Ask the user first",
		"require explicit confirmation",
		"hub confirmation flow",
	} {
		if strings.Contains(skillText, banned) {
			t.Fatalf("SKILL.md keeps hardcoded confirmation wording %q", banned)
		}
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 {
		t.Fatalf("confirm_always must still cover both write actions: %+v", m.Contributes.Connectors)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"karakeep_tags", "Markdown", "tag filter", "skills/karakeep/SKILL.md"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
}
