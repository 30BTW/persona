package main

import (
	"encoding/json"
	"errors"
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
		t.Fatalf("manifest failed SDK schema validation: %v", err)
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
	if m.Version != "0.3.0" {
		t.Fatalf("version = %q, want 0.3.0", m.Version)
	}
	for _, want := range []string{"Markdown", "筛选", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	for _, forbidden := range []string{"在手机上确认", "手机上确认", "explicit confirmation", "ask the user first"} {
		if strings.Contains(strings.ToLower(m.Description), strings.ToLower(forbidden)) {
			t.Fatalf("manifest description still contains non-neutral wording %q: %s", forbidden, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "readwise" || skill.Dir != "skills/readwise" || skill.Title != "Readwise reading" {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: readwise") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	if err := validSkillFrontmatter(skillText); err != nil {
		t.Fatalf("SKILL.md frontmatter is not valid YAML: %v", err)
	}
	for _, want := range []string{
		"readwise_digest", "readwise_documents", "readwise_read", "readwise_session",
		"readwise_save", "readwise_update",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"read-only tools", "never",
	} {
		if !strings.Contains(strings.ToLower(skillText), strings.ToLower(want)) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	lowerSkill := strings.ToLower(skillText)
	for _, forbidden := range []string{
		"ask the user first",
		"explicit confirmation",
		"explicit user confirmation",
		"writes need explicit user confirmation",
		"get the owner's agreement",
		"confirm with the user",
		"on the user's phone",
		"在手机上确认",
	} {
		if strings.Contains(lowerSkill, forbidden) {
			t.Fatalf("SKILL.md must use tier-neutral wording, found %q", forbidden)
		}
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 ||
		m.Contributes.Connectors[0].ConfirmAlways[0] != "readwise_save" ||
		m.Contributes.Connectors[0].ConfirmAlways[1] != "readwise_update" {
		t.Fatalf("confirm_always must still cover both write actions: %+v", m.Contributes.Connectors)
	}
	for _, action := range actionTools {
		if action.Name != "readwise_save" && action.Name != "readwise_update" {
			continue
		}
		desc := strings.ToLower(action.Description)
		for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate"} {
			if !strings.Contains(desc, want) {
				t.Fatalf("%s description missing %q: %s", action.Name, want, action.Description)
			}
		}
		for _, forbidden := range []string{"explicit confirmation", "after confirmation", "ask the user", "phone"} {
			if strings.Contains(desc, forbidden) {
				t.Fatalf("%s description has non-neutral wording %q: %s", action.Name, forbidden, action.Description)
			}
		}
	}
	var rawManifest struct {
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &rawManifest); err != nil {
		t.Fatal(err)
	}
	if len(rawManifest.Permissions.Network) != 1 || rawManifest.Permissions.Network[0] != "readwise.io" {
		t.Fatalf("permissions changed: %+v", rawManifest.Permissions)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"readwise_digest", "Markdown", "progress filter", "skills/readwise/SKILL.md", "confirm_always", "runtime orchestration tier"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
}

// validSkillFrontmatter checks the simple YAML frontmatter used by skills: a
// closing delimiter, name/description scalar lines, no tabs, and no unquoted
// colon-space inside the description value.
func validSkillFrontmatter(text string) error {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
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
