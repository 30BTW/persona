package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestVersionSkillAndTierNeutralWording(t *testing.T) {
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
	if skill.ID != "redmine" || skill.Dir != "skills/redmine" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	if len(m.Contributes.Connectors) != 1 || len(m.Contributes.Connectors[0].ConfirmAlways) != 1 || m.Contributes.Connectors[0].ConfirmAlways[0] != "redmine_create_issue" {
		t.Fatalf("confirm_always must cover redmine_create_issue: %+v", m.Contributes.Connectors)
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("permissions changed: %+v", m.Permissions)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: redmine") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"redmine_due", "redmine_issues", "redmine_issue", "redmine_projects",
		"redmine_create_issue", "untrusted", "confirm_always", "runtime", "hub",
		"modify remote", "project_id", "priority", "all", "overdue", "today", "upcoming",
		"pages", "days", "limit", "UTC",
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
		"confirmed on the user's phone",
		"confirm on the phone",
		"在手机上确认",
	}
	for _, text := range []string{skillText, m.Description} {
		for _, unwanted := range forbidden {
			if strings.Contains(strings.ToLower(text), strings.ToLower(unwanted)) {
				t.Fatalf("text keeps hardcoded approval wording %q", unwanted)
			}
		}
	}

	var createDesc string
	for _, item := range actionTools {
		if item.Name == "redmine_create_issue" {
			createDesc = item.Description
		}
	}
	if createDesc == "" {
		t.Fatal("redmine_create_issue missing from actionTools")
	}
	if !strings.Contains(createDesc, "confirm_always") || !strings.Contains(createDesc, "runtime") || !strings.Contains(createDesc, "hub") || !strings.Contains(createDesc, "modify remote") {
		t.Fatalf("create tool description missing tier-neutral wording: %s", createDesc)
	}
	for _, unwanted := range forbidden {
		if strings.Contains(strings.ToLower(createDesc), strings.ToLower(unwanted)) {
			t.Fatalf("create tool description keeps hardcoded approval wording %q: %s", unwanted, createDesc)
		}
	}

	var due *tool
	for i := range readTools {
		if readTools[i].Name == "redmine_due" {
			due = &readTools[i]
		}
	}
	if due == nil {
		t.Fatal("redmine_due missing from readTools")
	}
	if due.InputSchema["additionalProperties"] != false {
		t.Fatalf("redmine_due schema additionalProperties = %v, want false", due.InputSchema["additionalProperties"])
	}
	props, _ := due.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"project_id", "priority", "bucket", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("redmine_due schema missing property %q", key)
		}
	}
	if strings.Contains(due.Description, "confirm_always") || strings.Contains(due.Description, "approval prompt") {
		t.Fatalf("redmine_due description suggests a write: %s", due.Description)
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := strings.ReplaceAll(string(readme), "\r\n", "\n")
	for _, want := range []string{
		"redmine_due", "due filter", "Markdown issue brief", "skills/redmine/SKILL.md",
		"confirm_always", "runtime orchestration tier", "hub gate", "loaded issues",
		"UTC calendar dates", "clear-due-filter", "No new endpoints are used.",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	for _, unwanted := range forbidden {
		if strings.Contains(strings.ToLower(readmeText), strings.ToLower(unwanted)) {
			t.Fatalf("README keeps hardcoded approval wording %q", unwanted)
		}
	}
}
