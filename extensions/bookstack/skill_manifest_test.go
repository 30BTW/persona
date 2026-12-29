package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestSkillContributionAndVersion(t *testing.T) {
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
				AgentTools    []string `json:"agent_tools"`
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
	for _, want := range []string{"最近更新", "Markdown"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "bookstack" || skill.Title != "BookStack wiki" || skill.Dir != "skills/bookstack" {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %+v", m.Contributes.Connectors)
	}
	for _, want := range []string{"confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing tier-neutral wording %q: %s", want, m.Description)
		}
	}
	conn := m.Contributes.Connectors[0]
	if len(conn.AgentTools) != 1 || conn.AgentTools[0] != "bookstack_*" {
		t.Fatalf("agent_tools = %v", conn.AgentTools)
	}
	if len(conn.ConfirmAlways) != 2 || conn.ConfirmAlways[0] != "bookstack_create_page" || conn.ConfirmAlways[1] != "bookstack_update_page" {
		t.Fatalf("confirm_always = %v", conn.ConfirmAlways)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("network permission changed: %v", m.Permissions.Network)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: bookstack") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"bookstack_books", "bookstack_pages", "bookstack_search", "bookstack_page", "bookstack_recent",
		"bookstack_create_page", "bookstack_update_page",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate",
		"Neither action moves or deletes pages", "read-only tools",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	lower := strings.ToLower(skillText)
	for _, banned := range []string{
		"ask the user first", "must ask the user", "require explicit confirmation",
		"requires explicit confirmation", "must confirm with the user", "必须先问用户确认",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("SKILL.md contains non-tier-neutral wording %q", banned)
		}
	}

	readNames := map[string]bool{}
	for _, tool := range readTools {
		readNames[tool.Name] = true
	}
	for _, want := range []string{"bookstack_books", "bookstack_pages", "bookstack_search", "bookstack_page", "bookstack_recent"} {
		if !readNames[want] {
			t.Fatalf("readTools missing %s", want)
		}
	}
	if len(actionTools) != 2 {
		t.Fatalf("actionTools changed: %+v", actionTools)
	}
	for _, action := range actionTools {
		for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate"} {
			if !strings.Contains(action.Description, want) {
				t.Fatalf("%s description missing tier-neutral wording %q: %s", action.Name, want, action.Description)
			}
		}
		for _, banned := range []string{"explicit confirmation", "ask the user first", "must ask the user"} {
			if strings.Contains(strings.ToLower(action.Description), banned) {
				t.Fatalf("%s description contains non-tier-neutral wording %q", action.Name, banned)
			}
		}
	}
	props, _ := recentTool.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"book_id", "include_drafts", "include_templates", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("bookstack_recent schema missing %s", key)
		}
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bookstack_recent", "Markdown source export", "All / Published / Draft", "2000", "skills/bookstack/SKILL.md", "confirm_always", "runtime orchestration tier", "hub gate"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	readmeLower := strings.ToLower(string(readme))
	for _, banned := range []string{"explicit confirmation", "ask the user first", "must ask the user", "must confirm with the user"} {
		if strings.Contains(readmeLower, banned) {
			t.Fatalf("README contains non-tier-neutral wording %q", banned)
		}
	}
	manifestLower := strings.ToLower(m.Description)
	for _, banned := range []string{"explicit confirmation", "在手机上确认", "必须先问用户确认"} {
		if strings.Contains(manifestLower, banned) {
			t.Fatalf("manifest description contains non-tier-neutral wording %q", banned)
		}
	}
}
