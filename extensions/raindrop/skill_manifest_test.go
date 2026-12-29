package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManifestVersionSkillAndTools(t *testing.T) {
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
	for _, want := range []string{"标签", "Markdown"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "raindrop" || skill.Title != "Raindrop bookmarks" || skill.Dir != "skills/raindrop" {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: raindrop") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"raindrop_search", "raindrop_read", "raindrop_collections", "raindrop_tags", "raindrop_save",
		"untrusted", "confirm", "delete", "confirmation",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"Ask the user first", "needs explicit user confirmation",
		"must give explicit consent", "requires explicit confirmation",
	} {
		if strings.Contains(skillText, forbidden) {
			t.Fatalf("SKILL.md hardcodes approval instruction %q", forbidden)
		}
	}
	for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate"} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing tier-neutral wording %q", want)
		}
	}
	if len(m.Contributes.Connectors) != 1 ||
		!slices.Equal(m.Contributes.Connectors[0].ConfirmAlways, []string{"raindrop_save"}) ||
		!slices.Equal(m.Contributes.Connectors[0].AgentTools, []string{"raindrop_*"}) {
		t.Fatalf("connector contribution changed: %+v", m.Contributes.Connectors)
	}
	if !slices.Equal(m.Permissions.Network, []string{"api.raindrop.io"}) {
		t.Fatalf("network permission changed: %v", m.Permissions.Network)
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != "access_token" {
		t.Fatalf("secrets changed: %+v", m.Secrets)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"raindrop_tags", "Markdown", "tag filter", "skills/raindrop/SKILL.md", "confirm_always"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"Ask the user first", "needs explicit user confirmation",
		"must give explicit consent", "requires explicit confirmation",
	} {
		if strings.Contains(string(readme), forbidden) {
			t.Fatalf("README hardcodes approval instruction %q", forbidden)
		}
	}

	// The connector exposes raindrop_tags with the documented schema and keeps
	// raindrop_save out of the read-only tool list.
	a := newApp()
	toolsOut, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := toolsOut.(map[string]any)["tools"].([]tool)
	names := make([]string, 0, len(listed))
	for _, item := range listed {
		names = append(names, item.Name)
	}
	if !slices.Equal(names, []string{"raindrop_search", "raindrop_read", "raindrop_collections", "raindrop_tags"}) {
		t.Fatalf("read tools = %v", names)
	}
	var tags *tool
	for i := range listed {
		if listed[i].Name == "raindrop_tags" {
			tags = &listed[i]
		}
	}
	if tags == nil {
		t.Fatal("raindrop_tags missing from tools.list")
	}
	props := tags.InputSchema["properties"].(map[string]any)
	tagProp := props["tag"].(map[string]any)
	if tagProp["type"] != "string" || tagProp["minLength"] != 1 || tagProp["maxLength"] != maxTagRunes {
		t.Fatalf("tag schema = %+v", tagProp)
	}
	colProp := props["collection"].(map[string]any)
	if colProp["type"] != "string" || colProp["minLength"] != 1 || colProp["maxLength"] != maxCollectionRunes {
		t.Fatalf("collection schema = %+v", colProp)
	}
	pagesProp := props["pages"].(map[string]any)
	if pagesProp["type"] != "integer" || pagesProp["minimum"] != 1 || pagesProp["maximum"] != maxTagScanPages {
		t.Fatalf("pages schema = %+v", pagesProp)
	}
	limitProp := props["limit"].(map[string]any)
	if limitProp["type"] != "integer" || limitProp["minimum"] != 1 || limitProp["maximum"] != maxTagLimit {
		t.Fatalf("limit schema = %+v", limitProp)
	}
	if props["important_only"].(map[string]any)["type"] != "boolean" {
		t.Fatalf("important_only schema = %+v", props["important_only"])
	}

	actionsOut, err := a.connector(t.Context(), "actions.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	actions := actionsOut.(map[string]any)["tools"].([]tool)
	if len(actions) != 1 || actions[0].Name != "raindrop_save" {
		t.Fatalf("action tools = %+v", actions)
	}
}
