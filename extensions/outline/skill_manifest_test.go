package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestVersionSkillContributionAndTierNeutralWording(t *testing.T) {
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
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.2.0" {
		t.Fatalf("version = %q, want 0.2.0", m.Version)
	}
	for _, want := range []string{"汇总", "筛选", "Markdown"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "outline" || skill.Dir != "skills/outline" || skill.Title != "Outline knowledge" {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 1 || m.Contributes.Connectors[0].ConfirmAlways[0] != "outline_create_document" {
		t.Fatalf("confirm_always changed: %+v", m.Contributes.Connectors)
	}
	if strings.Join(m.Permissions.Network, ",") != "app.getoutline.com,config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}

	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: outline") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	if err := validSkillFrontmatter(skillText); err != nil {
		t.Fatalf("SKILL.md frontmatter is not valid YAML: %v", err)
	}
	for _, want := range []string{
		"outline_search", "outline_document", "outline_collections", "outline_digest", "outline_create_document",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"read-only tools", "Never", "cannot publish, delete",
	} {
		if !strings.Contains(skillText, want) && !strings.Contains(strings.ToLower(skillText), strings.ToLower(want)) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	lowerSkill := strings.ToLower(skillText)
	for _, forbidden := range []string{
		"writes need explicit user confirmation",
		"ask the user first",
		"explicit user confirmation",
		"after explicit confirmation",
		"get the owner's agreement",
		"confirm with the user",
	} {
		if strings.Contains(lowerSkill, forbidden) {
			t.Fatalf("SKILL.md must use tier-neutral wording, found %q", forbidden)
		}
	}
	if strings.Contains(lowerSkill, "collection uuid or personal") || !strings.Contains(skillText, "collection UUID from `outline_collections`") {
		t.Fatal("SKILL.md outline_digest collection_id wording is not UUID-only")
	}

	lowerTools := strings.ToLower(string(actionTools[0].Description))
	if strings.Contains(lowerTools, "explicit confirmation") || !strings.Contains(lowerTools, "runtime orchestration tier") || !strings.Contains(lowerTools, "hub gate") || !strings.Contains(lowerTools, "confirm_always") {
		t.Fatalf("outline_create_document description is not tier-neutral: %s", actionTools[0].Description)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := string(readme)
	for _, want := range []string{"outline_digest", "status filter", "Markdown", "skills/outline/SKILL.md", "runtime orchestration tier", "hub gate"} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(readmeText), "explicit confirmation") {
		t.Fatal("README still uses explicit confirmation wording")
	}
	if strings.Contains(readmeText, "UUID or `personal`") || !strings.Contains(readmeText, "collection UUID from `outline_collections`") {
		t.Fatal("README outline_digest collection_id wording is not UUID-only")
	}
}

func validSkillFrontmatter(text string) error {
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || lines[0] != "---" {
		return errors.New("missing opening delimiter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return errors.New("missing closing delimiter")
	}
	for _, line := range lines[1:end] {
		if strings.ContainsRune(line, '\t') {
			return errors.New("tab in frontmatter")
		}
		key, value, ok := strings.Cut(line, ": ")
		if !ok || (key != "name" && key != "description") || strings.TrimSpace(value) == "" {
			return errors.New("invalid frontmatter line")
		}
		if strings.Contains(value, ": ") {
			return errors.New("unquoted colon-space in scalar")
		}
		if strings.ContainsAny(value[:1], "[{&*#?|>!%@`") {
			return errors.New("plain scalar starts with a YAML indicator")
		}
	}
	return nil
}
