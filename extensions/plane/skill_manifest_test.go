package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPlaneManifestVersionSkillAndTierNeutralWording(t *testing.T) {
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
	for _, want := range []string{"到期", "Markdown", "筛选", "confirm_always", "运行时编排档位", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "plane" || skill.Dir != "skills/plane" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 2 {
		t.Fatalf("confirm_always must cover both write tools: %+v", m.Contributes.Connectors)
	}
	if strings.Join(m.Permissions.Network, ",") != "api.plane.so,config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: plane") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"plane_due", "plane_projects", "plane_work_items", "plane_work_item", "plane_create_work_item", "plane_update_work_item",
		"untrusted", "confirm_always", "runtime", "hub", "modify remote", "all", "overdue", "today", "upcoming",
		"pages", "days", "limit", "priority", "project_id", "workspace_slug", "target_date", "YYYY-MM-DD",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	forbidden := []string{
		"Ask the user first",
		"needs explicit user confirmation",
		"must get consent",
		"explicit confirmation",
		"explicit user confirmation",
		"require explicit confirmation",
		"ask the user for confirmation",
		"在手机上确认",
		"手机上确认",
		"on your phone",
	}
	checkNoHardcodedApproval := func(name, text string) {
		t.Helper()
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(text), strings.ToLower(unwanted)) {
				t.Fatalf("%s keeps hardcoded approval wording %q: %s", name, unwanted, text)
			}
		}
	}
	checkNoHardcodedApproval("SKILL.md", skillText)
	checkNoHardcodedApproval("manifest description", m.Description)

	var createDesc, updateDesc string
	for _, item := range actionTools {
		switch item.Name {
		case "plane_create_work_item":
			createDesc = item.Description
		case "plane_update_work_item":
			updateDesc = item.Description
		}
	}
	for name, desc := range map[string]string{"create": createDesc, "update": updateDesc} {
		for _, want := range []string{"confirm_always", "runtime", "hub", "modify remote"} {
			if !strings.Contains(desc, want) {
				t.Fatalf("%s tool description missing tier-neutral wording %q: %s", name, want, desc)
			}
		}
		checkNoHardcodedApproval(name+" tool description", desc)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"plane_due", "focus filter", "Markdown work item brief", "skills/plane/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded work items", "target date",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	checkNoHardcodedApproval("README", readmeText)
}
