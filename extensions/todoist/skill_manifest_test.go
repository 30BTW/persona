package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

var forbiddenApprovalWording = regexp.MustCompile(`(?i)(ask the user first|explicit confirmation|explicit user confirmation|needs explicit|require explicit confirmation|must get consent|get the user'?s approval|confirm with the user before|obtain user approval|user approval before)`)

func TestManifestVersionAndSkillContribution(t *testing.T) {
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
	for _, want := range []string{"标签", "Markdown", "confirm_always"} {
		if !strings.Contains(m.Description, want) {
			t.Fatalf("manifest description missing %q: %s", want, m.Description)
		}
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skill := m.Contributes.Skills[0]
	if skill.ID != "todoist" || skill.Dir != "skills/todoist" || strings.TrimSpace(skill.Title) == "" || len([]rune(skill.Title)) > 40 {
		t.Fatalf("skill contribution = %+v", skill)
	}
	skillPath := filepath.Join(skill.Dir, "SKILL.md")
	skillRaw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	skillText := string(skillRaw)
	if !strings.HasPrefix(skillText, "---\n") || !strings.Contains(skillText, "name: todoist") || !strings.Contains(skillText, "description:") {
		t.Fatalf("SKILL.md frontmatter missing: %s", skillText[:min(len(skillText), 200)])
	}
	for _, want := range []string{
		"todoist_labels", "todoist_tasks", "todoist_task", "todoist_projects", "todoist_outline",
		"todoist_create", "todoist_update", "todoist_complete",
		"untrusted", "confirm_always", "runtime orchestration tier", "hub gate", "modify data",
	} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	if bad := forbiddenApprovalWording.FindString(skillText); bad != "" {
		t.Fatalf("SKILL.md keeps hardcoded confirmation wording %q", bad)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %+v", m.Contributes.Connectors)
	}
	confirm := append([]string(nil), m.Contributes.Connectors[0].ConfirmAlways...)
	sort.Strings(confirm)
	if !slices.Equal(confirm, []string{"todoist_complete", "todoist_create", "todoist_update"}) {
		t.Fatalf("confirm_always = %v, want all three write actions", confirm)
	}
	for _, at := range actionTools {
		for _, want := range []string{"confirm_always", "runtime orchestration tier", "hub gate", "remote Todoist"} {
			if !strings.Contains(at.Description, want) {
				t.Fatalf("%s description missing %q: %s", at.Name, want, at.Description)
			}
		}
		if bad := forbiddenApprovalWording.FindString(at.Description); bad != "" {
			t.Fatalf("%s description keeps hardcoded approval wording %q", at.Name, bad)
		}
	}
	if bad := forbiddenApprovalWording.FindString(m.Description); bad != "" {
		t.Fatalf("manifest description keeps hardcoded approval wording %q", bad)
	}

	// l10n files translate the manifest for all three languages.
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		raw, err := os.ReadFile(filepath.Join("l10n", locale+".json"))
		if err != nil {
			t.Fatalf("missing l10n/%s.json: %v", locale, err)
		}
		var tr struct {
			Name        string            `json:"name"`
			Description string            `json:"description"`
			Tags        []string          `json:"tags"`
			UI          map[string]string `json:"ui"`
			Secrets     map[string]struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"secrets"`
		}
		if err := json.Unmarshal(raw, &tr); err != nil {
			t.Fatalf("l10n/%s.json: %v", locale, err)
		}
		if strings.TrimSpace(tr.Name) == "" || len([]rune(tr.Name)) > 40 || strings.TrimSpace(tr.Description) == "" ||
			len(tr.Tags) == 0 || strings.TrimSpace(tr.UI["todoist"]) == "" ||
			strings.TrimSpace(tr.Secrets["api_token"].Title) == "" || strings.TrimSpace(tr.Secrets["api_token"].Description) == "" {
			t.Fatalf("l10n/%s.json incomplete: %+v", locale, tr)
		}
		if bad := forbiddenApprovalWording.FindString(tr.Description); bad != "" {
			t.Fatalf("l10n/%s.json keeps hardcoded approval wording %q", locale, bad)
		}
		switch locale {
		case "en":
			if !strings.Contains(tr.Description, "label") || !strings.Contains(tr.Description, "Markdown") {
				t.Fatalf("en l10n description missing label/Markdown: %s", tr.Description)
			}
			for _, b := range raw {
				if b >= 0x80 {
					t.Fatalf("en l10n file is not ASCII")
				}
			}
		case "ja":
			if !strings.Contains(tr.Description, "ラベル") || !strings.Contains(tr.Description, "Markdown") {
				t.Fatalf("ja l10n description missing ラベル/Markdown: %s", tr.Description)
			}
		case "zh-Hans":
			if !strings.Contains(tr.Description, "标签") || !strings.Contains(tr.Description, "Markdown") {
				t.Fatalf("zh-Hans l10n description missing 标签/Markdown: %s", tr.Description)
			}
		}
	}

	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeText := string(readme)
	for _, want := range []string{
		"todoist_labels", "Markdown", "label filter", "skills/todoist/SKILL.md", "confirm_always",
		"runtime orchestration tier", "hub gate", "90000", "2000", "UI version 2", "UI version 4",
		"clear label filter", "redaction", "confirm_always",
	} {
		if !strings.Contains(readmeText, want) {
			t.Fatalf("README missing %q", want)
		}
	}
	if bad := forbiddenApprovalWording.FindString(readmeText); bad != "" {
		t.Fatalf("README keeps hardcoded confirmation wording %q", bad)
	}
}
