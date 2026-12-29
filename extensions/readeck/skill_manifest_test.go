package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestVersionAndSkillContribution(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("Manifest", raw); err != nil {
		t.Fatalf("manifest schema: %v", err)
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
	if skill.ID != "readeck" || skill.Dir != "skills/readeck" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: readeck") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"readeck_labels", "readeck_bookmarks", "readeck_bookmark",
		"readeck_save_bookmark", "readeck_update_reading",
		"untrusted", "confirm_always", "runtime", "hub", "delete", "share", "download", "unarchived",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	for _, unwanted := range []string{"archived and favorite counts", "archived:", "unread, archived"} {
		if strings.Contains(skillText, unwanted) {
			t.Fatalf("SKILL.md keeps archived count wording %q", unwanted)
		}
	}
	for _, unwanted := range []string{
		"Writes need explicit user confirmation",
		"Ask the user first",
		"require explicit confirmation from the user before calling",
	} {
		if strings.Contains(skillText, unwanted) {
			t.Fatalf("SKILL.md keeps hardcoded confirmation wording %q", unwanted)
		}
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 {
		t.Fatalf("confirm_always must still cover both write actions: %+v", m.Contributes.Connectors)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"readeck_labels", "Markdown", "label filter", "skills/readeck/SKILL.md", "confirm_always", "runtime orchestration tier", "hub gate", "unarchived reading queue"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	for _, unwanted := range []string{"archived and favorite counts", "archived:", "unread, archived"} {
		if strings.Contains(string(readme), unwanted) {
			t.Fatalf("README keeps archived count wording %q", unwanted)
		}
	}
	for _, unwanted := range []string{"explicit confirmation required before writes", "save a webpage with confirmation"} {
		if strings.Contains(string(readme), unwanted) {
			t.Fatalf("README keeps hardcoded confirmation wording %q", unwanted)
		}
	}
}
