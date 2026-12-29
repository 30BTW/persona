package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		out[v.Type().Field(i).Name] = v.Field(i).String()
	}
	return out
}

func TestLocalesCompleteAndJapaneseSpacing(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"tasks":                {"%d": 1},
		"activeLabel":          {"%s": 1, "%d": 1},
		"listTruncated":        {"%d": 1},
		"markdownTruncated":    {"%d": 2},
		"markdownHeading":      {"%s": 1},
		"markdownHeadingLabel": {"%s": 2},
		"markdownDue":          {"%s": 1},
		"markdownDueRecurring": {"%s": 1},
		"markdownProject":      {"%s": 1},
		"markdownSection":      {"%s": 1},
		"markdownLabels":       {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+[A-Za-z0-9%０-９Ａ-Ｚａ-ｚ]|[A-Za-z0-9%０-９Ａ-Ｚａ-ｚ][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Todoist で開く", "API トークン", "1 が最高", "Todoist\u3000で開く", "タスク\u3000１件"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{"Markdownチェックリストを表示", "%d/%d件のハイライト", "Todoistで開く", "優先度（1が最高）", "Todoistタスク：%s"} {
		if spacedJa.MatchString(clean) {
			t.Fatalf("Japanese spacing regex flags a clean string %q", clean)
		}
	}
	base := textFieldMap(locales["en"])
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		fields := textFieldMap(tx)
		if len(fields) != len(base) {
			t.Fatalf("%s has %d fields, want %d", locale, len(fields), len(base))
		}
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if _, ok := base[name]; !ok {
				t.Fatalf("%s.%s has no English counterpart", locale, name)
			}
			if want, ok := formatCounts[name]; ok {
				for verb, count := range want {
					if got := strings.Count(value, verb); got != count {
						t.Fatalf("%s.%s has %d %s, want %d: %q", locale, name, got, verb, count, value)
					}
				}
				for _, verb := range []string{"%s", "%d"} {
					if _, expected := want[verb]; !expected && strings.Contains(value, verb) {
						t.Fatalf("%s.%s has unexpected %s: %q", locale, name, verb, value)
					}
				}
			} else if strings.Contains(value, "%") {
				t.Fatalf("%s.%s has an unexpected placeholder: %q", locale, name, value)
			}
			for i := 0; i < len(value); i++ {
				if value[i] != '%' {
					continue
				}
				if i+1 >= len(value) || (value[i+1] != 'd' && value[i+1] != 's') {
					t.Fatalf("%s.%s has an unexpected format verb: %q", locale, name, value)
				}
			}
			if locale == "en" {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("en.%s contains Han rune %q: %q", name, r, value)
					}
				}
			}
			if locale == "ja" {
				if match := spacedJa.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
			}
		}
	}
	loadedWording := map[string]string{"en": "loaded tasks", "zh-Hans": "已加载任务", "ja": "読み込み済みタスク"}
	for locale, want := range loadedWording {
		fields := textFieldMap(locales[locale])
		for _, name := range []string{"activeLabel", "noLabelTasks"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded tasks (%q): %q", locale, name, want, fields[name])
			}
		}
	}
	zhFields, jaFields := textFieldMap(locales["zh-Hans"]), textFieldMap(locales["ja"])
	for _, name := range []string{
		"labelFilter", "allLabels", "activeLabel", "clearLabel", "noLabelTasks", "listTruncated",
		"showMarkdown", "hideMarkdown", "markdownTitle", "markdownTruncated", "markdownHeading", "markdownHeadingLabel",
		"markdownTask", "markdownDue", "markdownDueRecurring", "markdownProject", "markdownSection", "markdownLabels",
	} {
		if zhFields[name] == base[name] || jaFields[name] == base[name] {
			t.Fatalf("%s is not localized: zh=%q ja=%q en=%q", name, zhFields[name], jaFields[name], base[name])
		}
	}
	for _, name := range []string{"labelFilter", "allLabels", "activeLabel", "clearLabel", "noLabelTasks"} {
		if !strings.Contains(base[name], "label") && !strings.Contains(base[name], "Label") {
			t.Fatalf("en.%s missing label wording: %q", name, base[name])
		}
		if !strings.Contains(zhFields[name], "标签") {
			t.Fatalf("zh-Hans.%s missing 标签: %q", name, zhFields[name])
		}
		if !strings.Contains(jaFields[name], "ラベル") {
			t.Fatalf("ja.%s missing ラベル: %q", name, jaFields[name])
		}
	}
	for _, name := range []string{"showMarkdown", "hideMarkdown", "markdownTitle", "markdownTruncated"} {
		for locale, fields := range map[string]map[string]string{"en": base, "zh-Hans": zhFields, "ja": jaFields} {
			if !strings.Contains(fields[name], "Markdown") {
				t.Fatalf("%s.%s missing Markdown: %q", locale, name, fields[name])
			}
		}
	}
	for _, name := range []string{"markdownHeading", "markdownHeadingLabel"} {
		for locale, fields := range map[string]map[string]string{"en": base, "zh-Hans": zhFields, "ja": jaFields} {
			if !strings.Contains(fields[name], "Todoist") {
				t.Fatalf("%s.%s missing Todoist: %q", locale, name, fields[name])
			}
		}
	}
	for name, want := range map[string]string{"markdownTask": "任务", "markdownDue": "截止", "markdownDueRecurring": "截止", "markdownProject": "项目", "markdownSection": "分区", "markdownLabels": "标签"} {
		if !strings.Contains(zhFields[name], want) {
			t.Fatalf("zh-Hans.%s missing %q: %q", name, want, zhFields[name])
		}
	}
	for name, want := range map[string]string{"markdownTask": "タスク", "markdownDue": "期限", "markdownDueRecurring": "期限", "markdownProject": "プロジェクト", "markdownSection": "セクション", "markdownLabels": "ラベル"} {
		if !strings.Contains(jaFields[name], want) {
			t.Fatalf("ja.%s missing %q: %q", name, want, jaFields[name])
		}
	}
}

var rawFormatVerb = regexp.MustCompile(`%[a-zA-Z#+\-0-9.]`)

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || rawFormatVerb.MatchString(s) {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	a, _ := newSamplePageApp(t)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := pageUIRequest(locale, version)
			for _, st := range []pageState{
				{View: "all"},
				{View: "all", Label: "reading"},
				{View: "all", Label: "missing"},
				{View: "all", Label: "reading", ShowMarkdown: true},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v: CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				for _, s := range v.Sections {
					checkNoRawPlaceholder(t, locale, version, s.Title)
					checkNoRawPlaceholder(t, locale, version, s.Footer)
					for _, item := range s.Items {
						checkNoRawPlaceholder(t, locale, version, item.Title)
						checkNoRawPlaceholder(t, locale, version, item.Text)
						checkNoRawPlaceholder(t, locale, version, item.Detail)
						checkNoRawPlaceholder(t, locale, version, item.Subtitle)
						for _, ch := range item.Choices {
							checkNoRawPlaceholder(t, locale, version, ch.Title)
						}
					}
				}
				if len(v.Sections) < 2 || v.Sections[1].Title != tx.labelFilter {
					t.Fatalf("%s v%d %+v: label section title missing: %+v", locale, version, st, v.Sections)
				}
				if st.Label == "reading" {
					active := findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && strings.Contains(c.Text, "reading")
					})
					if active == nil || !strings.Contains(active.Text, "3") {
						t.Fatalf("%s v%d active label text missing: %+v", locale, version, v.Sections[1].Items)
					}
				}
				if st.Label == "missing" {
					if findComponent(v, func(c wire.Component) bool {
						return c.Title == tx.noLabelTasks || c.Text == tx.noLabelTasks
					}) == nil {
						t.Fatalf("%s v%d no-label empty state missing: %+v", locale, version, v.Sections[0].Items)
					}
				}
				if st.ShowMarkdown {
					sec := markdownSection(v)
					if sec == nil || sec.Title != tx.markdownTitle {
						t.Fatalf("%s v%d markdown section title missing", locale, version)
					}
				}
			}
		}
	}
}
