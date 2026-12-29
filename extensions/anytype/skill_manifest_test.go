package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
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
	for _, want := range []string{"类型", "Markdown", "confirm_always", "编排"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if strings.Contains(m.Description, "在手机上确认") {
		t.Fatalf("manifest description is not tier-neutral: %s", m.Description)
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "anytype" || skill.Dir != "skills/anytype" || strings.TrimSpace(skill.Title) == "" || utf8.RuneCountInString(skill.Title) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: anytype") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"anytype_spaces", "anytype_objects", "anytype_search", "anytype_object", "anytype_types", "anytype_create_object",
		"confirm_always", "runtime orchestration tier", "hub gate", "untrusted", "delete",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(skillText), "explicit confirmation") {
		t.Fatal("SKILL.md must describe write confirmation tier-neutrally")
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 1 || m.Contributes.Connectors[0].ConfirmAlways[0] != "anytype_create_object" {
		t.Fatalf("confirm_always must still cover the write action: %+v", m.Contributes.Connectors)
	}

	createDesc := ""
	for _, action := range actionTools {
		if action.Name == "anytype_create_object" {
			createDesc = action.Description
		}
	}
	for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate"} {
		if !strings.Contains(createDesc, want) {
			t.Fatalf("create tool description missing %q: %s", want, createDesc)
		}
	}
	if strings.Contains(strings.ToLower(createDesc), "explicit confirmation") {
		t.Fatalf("create tool description is not tier-neutral: %s", createDesc)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"anytype_types", "Markdown", "type filter", "skills/anytype/SKILL.md", "confirm_always"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
}
