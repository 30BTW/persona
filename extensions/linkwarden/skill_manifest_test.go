package main

import (
	"encoding/json"
	"errors"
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
	if skill.ID != "linkwarden" || skill.Dir != "skills/linkwarden" || skill.Title != "Linkwarden bookmarks" {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: linkwarden") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	if err := validSkillFrontmatter(skillText); err != nil {
		t.Fatalf("SKILL.md frontmatter is not valid YAML: %v", err)
	}
	for _, want := range []string{
		"linkwarden_search", "linkwarden_read", "linkwarden_collections", "linkwarden_tags",
		"linkwarden_save", "linkwarden_archive",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"read-only tools", "Never", "cannot delete bookmarks",
	} {
		if !strings.Contains(skillText, want) && !strings.Contains(skillText, strings.ToLower(want)) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	lowerSkill := strings.ToLower(skillText)
	for _, forbidden := range []string{
		"writes need explicit user confirmation",
		"ask the user first",
		"explicit user confirmation",
		"get the owner's agreement",
		"confirm with the user",
	} {
		if strings.Contains(lowerSkill, forbidden) {
			t.Fatalf("SKILL.md must use tier-neutral wording, found %q", forbidden)
		}
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 ||
		m.Contributes.Connectors[0].ConfirmAlways[0] != "linkwarden_save" ||
		m.Contributes.Connectors[0].ConfirmAlways[1] != "linkwarden_archive" {
		t.Fatalf("confirm_always must still cover both write actions: %+v", m.Contributes.Connectors)
	}
	var rawManifest struct {
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &rawManifest); err != nil {
		t.Fatal(err)
	}
	if len(rawManifest.Permissions.Network) != 1 || rawManifest.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("permissions changed: %+v", rawManifest.Permissions)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"linkwarden_tags", "Markdown", "tag filter", "skills/linkwarden/SKILL.md"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
}

// validSkillFrontmatter checks the simple YAML frontmatter used by skills: a
// closing delimiter, name/description scalar lines, no tabs, and no unquoted
// colon-space inside the description value.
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
