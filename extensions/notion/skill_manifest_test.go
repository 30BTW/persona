package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var hardcodedApprovalPhrases = []string{
	"ask the user first",
	"needs explicit user confirmation",
	"must get consent",
	"require explicit confirmation",
	"hub confirmation flow",
	"after confirmation",
	"before confirmation",
	"after the user confirms",
	"在手机上确认",
}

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
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.2.0" {
		t.Fatalf("version = %q, want 0.2.0", m.Version)
	}
	for _, want := range []string{"最近编辑时间", "Markdown", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	for _, banned := range hardcodedApprovalPhrases {
		if strings.Contains(strings.ToLower(m.Description), banned) {
			t.Fatalf("manifest description keeps hardcoded confirmation wording %q", banned)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "notion" || skill.Dir != "skills/notion" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %+v", m.Contributes.Connectors)
	}
	confirm := m.Contributes.Connectors[0].ConfirmAlways
	if len(confirm) != 2 || confirm[0] != "notion_append" || confirm[1] != "notion_create" {
		t.Fatalf("confirm_always = %v", confirm)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "api.notion.com" {
		t.Fatalf("network permissions changed: %v", m.Permissions.Network)
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != "integration_secret" {
		t.Fatalf("secrets changed: %+v", m.Secrets)
	}

	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: notion") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	frontmatter := strings.TrimPrefix(skillText, "---\n")
	if end := strings.Index(frontmatter, "\n---\n"); end <= 0 {
		t.Fatal("SKILL.md frontmatter has no closing fence")
	}
	for _, want := range []string{
		"notion_search", "notion_read", "notion_recent",
		"notion_append", "notion_create",
		"days", "pages", "limit", "Markdown", "time filter",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"read-only tools",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"notion_recent", "Markdown", "time filter", "clear action", "skills/notion/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate",
	} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	for _, banned := range hardcodedApprovalPhrases {
		if strings.Contains(strings.ToLower(skillText), banned) {
			t.Fatalf("SKILL.md keeps hardcoded confirmation wording %q", banned)
		}
		if strings.Contains(strings.ToLower(string(readme)), banned) {
			t.Fatalf("README keeps hardcoded confirmation wording %q", banned)
		}
	}
	for _, tool := range actionTools {
		for _, banned := range hardcodedApprovalPhrases {
			if strings.Contains(strings.ToLower(tool.Description), banned) {
				t.Fatalf("%s description keeps hardcoded confirmation wording %q", tool.Name, banned)
			}
		}
	}
}
