package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

var forbiddenApprovalWording = regexp.MustCompile(`(?i)(ask the user first|explicit confirmation|explicit user confirmation|needs explicit|require explicit confirmation|must get consent|get the user'?s approval|confirm with the user before|obtain user approval|user approval before)`)

func TestManifestVersionSkillAndDigestTool(t *testing.T) {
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
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.4.0" {
		t.Fatalf("version = %q, want 0.4.0", m.Version)
	}
	for _, want := range []string{"Markdown", "confirm_always", "只读", "摘录", "hub gate"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if bad := forbiddenApprovalWording.FindString(m.Description); bad != "" {
		t.Fatalf("manifest description keeps hardcoded approval wording %q", bad)
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "nextcloud" || skill.Dir != "skills/nextcloud" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillRaw, err := os.ReadFile(filepath.Join(skill.Dir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skillText := strings.ReplaceAll(string(skillRaw), "\r\n", "\n")
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: nextcloud") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"nextcloud_search", "nextcloud_read_file", "nextcloud_digest", "nextcloud_compare_folders",
		"nextcloud_prepare_note", "nextcloud_note_review_status", "nextcloud_create_note",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate", "confirmation", "modify",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	if bad := forbiddenApprovalWording.FindString(skillText); bad != "" {
		t.Fatalf("SKILL.md keeps hardcoded confirmation wording %q", bad)
	}
	if len(m.Contributes.Connectors) != 1 ||
		!slices.Equal(m.Contributes.Connectors[0].ConfirmAlways, []string{"nextcloud_create_note"}) ||
		!slices.Equal(m.Contributes.Connectors[0].AgentTools, []string{"nextcloud_*"}) {
		t.Fatalf("connector contribution changed: %+v", m.Contributes.Connectors)
	}
	if !slices.Equal(m.Permissions.Network, []string{"config:instance_url"}) {
		t.Fatalf("network permission changed: %v", m.Permissions.Network)
	}
	if len(m.Secrets) != 2 || m.Secrets[0].Name != "username" || m.Secrets[1].Name != "app_password" {
		t.Fatalf("secrets changed: %+v", m.Secrets)
	}

	for _, at := range actionTools {
		for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate", "Nextcloud"} {
			if !strings.Contains(at.Description, want) {
				t.Fatalf("%s description missing %q: %s", at.Name, want, at.Description)
			}
		}
		if bad := forbiddenApprovalWording.FindString(at.Description); bad != "" {
			t.Fatalf("%s description keeps hardcoded approval wording %q", at.Name, bad)
		}
	}
	for _, rt := range readTools {
		if bad := forbiddenApprovalWording.FindString(rt.Description); bad != "" {
			t.Fatalf("%s description keeps hardcoded approval wording %q", rt.Name, bad)
		}
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := string(readme)
	for _, want := range []string{
		"nextcloud_digest", "Markdown", "kind filter", "skills/nextcloud/SKILL.md", "confirm_always",
		"runtime orchestration tier", "hub gate", "90000", "2000", "UI version 2", "UI version 4",
		"clear-kind-filter", "redaction", "raise limit to see more.", "narrow query, kind or days",
		"TZ",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	if bad := forbiddenApprovalWording.FindString(readmeText); bad != "" {
		t.Fatalf("README keeps hardcoded confirmation wording %q", bad)
	}

	// The connector exposes nextcloud_digest with the documented strict schema
	// and keeps the write action out of the read-only tool list.
	a := newApp()
	toolsOut, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := toolsOut.(connectorToolsResponse).Tools
	var names []string
	var digest *tool
	for i := range listed {
		names = append(names, listed[i].Name)
		if listed[i].Name == "nextcloud_digest" {
			digest = &listed[i]
		}
	}
	if !slices.Contains(names, "nextcloud_digest") || slices.Contains(names, "nextcloud_create_note") {
		t.Fatalf("read tools = %v", names)
	}
	if digest == nil {
		t.Fatal("nextcloud_digest missing from tools.list")
	}
	if digest.InputSchema["additionalProperties"] != false || digest.InputSchema["type"] != "object" {
		t.Fatalf("digest schema = %+v", digest.InputSchema)
	}
	required, ok := digest.InputSchema["required"].([]string)
	if !ok || !slices.Equal(required, []string{"query"}) {
		t.Fatalf("digest required = %+v", digest.InputSchema["required"])
	}
	props := digest.InputSchema["properties"].(map[string]any)
	queryProp := props["query"].(map[string]any)
	if queryProp["type"] != "string" || queryProp["minLength"] != 1 || queryProp["maxLength"] != maxDigestQueryRunes {
		t.Fatalf("query schema = %+v", queryProp)
	}
	kindProp := props["kind"].(map[string]any)
	if kindProp["type"] != "string" || !slices.Equal(kindProp["enum"].([]string), []string{"all", "markdown", "text", "other"}) || kindProp["default"] != "all" {
		t.Fatalf("kind schema = %+v", kindProp)
	}
	daysProp := props["days"].(map[string]any)
	if daysProp["type"] != "integer" || daysProp["minimum"] != 1 || daysProp["maximum"] != maxDigestDays {
		t.Fatalf("days schema = %+v", daysProp)
	}
	limitProp := props["limit"].(map[string]any)
	if limitProp["type"] != "integer" || limitProp["minimum"] != 1 || limitProp["maximum"] != maxDigestLimit || limitProp["default"] != defaultDigestLimit {
		t.Fatalf("limit schema = %+v", limitProp)
	}

	actionsOut, err := a.connector(t.Context(), "actions.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	actions := actionsOut.(connectorToolsResponse).Tools
	if len(actions) != 1 || actions[0].Name != "nextcloud_create_note" {
		t.Fatalf("action tools = %+v", actions)
	}
}
