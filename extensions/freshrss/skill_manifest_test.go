package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestVersionSkillAndReadOnlySurface(t *testing.T) {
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
	for _, want := range []string{"订阅源", "OPML"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "freshrss" || skill.Dir != "skills/freshrss" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %+v", m.Contributes.Connectors)
	}
	conn := m.Contributes.Connectors[0]
	if len(conn.AgentTools) != 1 || conn.AgentTools[0] != "freshrss_*" {
		t.Fatalf("agent_tools = %+v", conn.AgentTools)
	}
	if len(conn.ConfirmAlways) != 1 || conn.ConfirmAlways[0] != "freshrss_mark_read" {
		t.Fatalf("confirm_always = %+v", conn.ConfirmAlways)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("network permissions = %+v", m.Permissions.Network)
	}
	if len(m.Secrets) != 2 {
		t.Fatalf("secrets = %+v", m.Secrets)
	}

	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: freshrss") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"freshrss_articles", "freshrss_article", "freshrss_feeds", "freshrss_subscriptions",
		"freshrss_mark_read", "untrusted", "confirm", "delete", "bulk", "never",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"freshrss_feeds", "freshrss_article", "OPML", "feed filter", "skills/freshrss/SKILL.md", "2000"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}

	// The declared read tools cover the skill's read tools and no write tool was added.
	names := map[string]bool{}
	for _, tool := range readTools {
		names[tool.Name] = true
	}
	for _, want := range []string{"freshrss_articles", "freshrss_article", "freshrss_feeds", "freshrss_subscriptions"} {
		if !names[want] {
			t.Fatalf("read tool %s missing from tools.list", want)
		}
	}
	if len(actionTools) != 1 || actionTools[0].Name != "freshrss_mark_read" {
		t.Fatalf("action tools changed: %+v", actionTools)
	}
}
