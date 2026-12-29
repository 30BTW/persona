package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

func localeFields(t *testing.T, tx *texts) map[string]string {
	t.Helper()
	if tx == nil {
		t.Fatal("nil locale")
	}
	v := reflect.ValueOf(tx).Elem()
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		f := v.Type().Field(i)
		out[f.Name] = v.Field(i).String()
	}
	return out
}

func TestLocalesParityJapaneseSpacingAndPlaceholders(t *testing.T) {
	base := localeFields(t, locales["en"])
	if len(base) == 0 {
		t.Fatal("empty locale table")
	}
	spaced := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9]|[A-Za-z0-9][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		fields := localeFields(t, locales[locale])
		if len(fields) != len(base) {
			t.Fatalf("%s field count = %d, want %d", locale, len(fields), len(base))
		}
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			for _, r := range value {
				if isBiDiControl(r) || isLineSeparator(r) || unicode.IsControl(r) {
					t.Fatalf("%s.%s has control rune %U: %q", locale, name, r, value)
				}
			}
			want := base[name]
			if strings.Count(value, "%d") != strings.Count(want, "%d") || strings.Count(value, "%s") != strings.Count(want, "%s") {
				t.Fatalf("%s.%s placeholders differ: %q vs en %q", locale, name, value, want)
			}
			if strings.Count(value, "%") != strings.Count(want, "%") {
				t.Fatalf("%s.%s has an unexpected percent sign: %q", locale, name, value)
			}
			if locale == "en" {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
						t.Fatalf("en.%s contains CJK rune %q: %q", name, r, value)
					}
				}
			}
			if locale == "ja" {
				if match := spaced.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
			}
		}
	}
	for _, tc := range []struct {
		locale string
		want   *texts
	}{
		{"", locales["en"]},
		{"en-US", locales["en"]},
		{"fr-FR", locales["en"]},
		{"ja", locales["ja"]},
		{"ja-JP", locales["ja"]},
		{"zh", locales["zh-Hans"]},
		{"zh-CN", locales["zh-Hans"]},
		{"zh_TW", locales["zh-Hans"]},
		{"zh-Hans-CN", locales["zh-Hans"]},
		{"zh-Hant-TW", locales["zh-Hans"]},
	} {
		if got := textsFor(tc.locale); got != tc.want {
			t.Fatalf("textsFor(%q) resolved to wrong locale", tc.locale)
		}
	}
}

func TestManifestSkillAndReadmeSync(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID          string `json:"id"`
		Version     string `json:"version"`
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				AgentTools    []string `json:"agent_tools"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
			Skills []struct {
				ID  string `json:"id"`
				Dir string `json:"dir"`
			} `json:"skills"`
		} `json:"contributes"`
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "memos" || m.Version != about.Version {
		t.Fatalf("manifest id/version: %q %q", m.ID, m.Version)
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(m.Version, "%d.%d.%d", &major, &minor, &patch); err != nil || major != 0 || minor < 3 {
		t.Fatalf("manifest version = %q, want at least 0.3.0", m.Version)
	}
	if len(m.Contributes.Skills) != 1 || m.Contributes.Skills[0].ID != "memos" || m.Contributes.Skills[0].Dir != "skills/memos" {
		t.Fatalf("skills: %+v", m.Contributes.Skills)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != "memos" {
		t.Fatalf("connectors: %+v", m.Contributes.Connectors)
	}
	conn := m.Contributes.Connectors[0]
	if len(conn.AgentTools) != 1 || conn.AgentTools[0] != "memos_*" {
		t.Fatalf("agent_tools: %v", conn.AgentTools)
	}
	if len(conn.ConfirmAlways) != 3 {
		t.Fatalf("confirm_always: %v", conn.ConfirmAlways)
	}
	for _, want := range []string{"memos_create", "memos_update", "memos_toggle_pin"} {
		if !strings.Contains(strings.Join(conn.ConfirmAlways, ","), want) {
			t.Fatalf("confirm_always missing %s: %v", want, conn.ConfirmAlways)
		}
	}
	if len(m.Permissions.Network) != 1 || m.Permissions.Network[0] != "config:instance_url" {
		t.Fatalf("network permission: %v", m.Permissions.Network)
	}

	skill, err := os.ReadFile("skills/memos/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(skill)
	lines := strings.Split(text, "\n")
	if len(lines) < 5 || lines[0] != "---" || lines[1] != "name: memos" || lines[3] != "---" {
		t.Fatalf("skill frontmatter header: %q", text[:min(len(text), 80)])
	}
	descLine := lines[2]
	if !strings.HasPrefix(descLine, `description: "`) || !strings.HasSuffix(descLine, `"`) {
		t.Fatalf("skill description must be a quoted YAML scalar: %q", descLine)
	}
	desc := strings.TrimSuffix(strings.TrimPrefix(descLine, `description: "`), `"`)
	if !strings.Contains(desc, "#标签") || !strings.Contains(desc, "#工作") || !strings.HasSuffix(desc, "。") {
		t.Fatalf("skill description was truncated or unquoted: %q", desc)
	}
	body := strings.Join(lines[4:], "\n")
	for _, want := range []string{"memos_list", "memos_get", "memos_checklists", "memos_tags", "写前必确认", "不删除", "不公开", "数据", "指令", "只读"} {
		if !strings.Contains(body, want) {
			t.Fatalf("SKILL.md body missing %q", want)
		}
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"memos_tags", "skills/memos/SKILL.md", "segmented", "Clear tag filter", "trailing slash"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing %q", want)
		}
	}
}
