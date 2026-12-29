package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, v reflect.Value)
	walk = func(prefix string, v reflect.Value) {
		t := v.Type()
		for i := range v.NumField() {
			name := t.Field(i).Name
			if prefix != "" {
				name = prefix + "." + name
			}
			f := v.Field(i)
			if f.Kind() == reflect.Struct {
				walk(name, f)
				continue
			}
			out[name] = f.String()
		}
	}
	walk("", reflect.ValueOf(*tx))
	return out
}

func TestLocalesCompleteAndJapaneseSpacing(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"noteHeader":        {"%d": 5, "%s": 1},
		"activeKind":        {"%s": 1, "%d": 1},
		"listTruncated":     {"%d": 1},
		"markdownTruncated": {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+[A-Za-z0-9%０-９Ａ-Ｚａ-ｚ]|[A-Za-z0-9%０-９Ａ-Ｚａ-ｚ][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Nextcloud に接続", "API トークン", "2000 文字", "タスク　１件", "設定　Nextcloud"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{
		"Markdown抜粋を表示",
		"行を%d/%d件エクスポートしました。",
		"設定 › 拡張機能でNextcloudのインスタンスURL、ユーザー名、アプリパスワードを設定してください。",
		"種類：%s・読み込み済みファイルで%d件一致",
	} {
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
	if textsFor("ja-JP") != locales["ja"] || textsFor("zh-Hans-CN") != locales["zh-Hans"] || textsFor("fr") != locales["en"] {
		t.Fatal("locale fallback changed")
	}
}

func TestLocalesLocalizeKindFilterAndMarkdownExcerpt(t *testing.T) {
	en := textFieldMap(locales["en"])
	zh := textFieldMap(locales["zh-Hans"])
	ja := textFieldMap(locales["ja"])
	newFields := []string{
		"kindFilter", "allKinds", "kindMarkdown", "kindText", "activeKind", "clearKind", "noKindFiles",
		"listTruncated", "showMarkdown", "hideMarkdown", "markdownTitle", "markdownTruncated",
	}
	for _, name := range newFields {
		if en[name] == "" {
			t.Fatalf("en.%s missing", name)
		}
		if name == "kindMarkdown" {
			for locale, fields := range map[string]map[string]string{"en": en, "zh-Hans": zh, "ja": ja} {
				if fields[name] != "Markdown" {
					t.Fatalf("%s.%s = %q, want Markdown", locale, name, fields[name])
				}
			}
			continue
		}
		if zh[name] == en[name] {
			t.Fatalf("zh-Hans.%s is not localized: %q", name, zh[name])
		}
		if ja[name] == en[name] {
			t.Fatalf("ja.%s is not localized: %q", name, ja[name])
		}
	}
	loadedWording := map[string]string{"en": "loaded", "zh-Hans": "已加载", "ja": "読み込み済み"}
	for locale, want := range loadedWording {
		fields := map[string]map[string]string{"en": en, "zh-Hans": zh, "ja": ja}[locale]
		for _, name := range []string{"activeKind", "noKindFiles", "listTruncated"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded files (%q): %q", locale, name, want, fields[name])
			}
		}
	}
	for name, want := range map[string]string{"kindFilter": "kind", "clearKind": "kind", "kindText": "Text", "markdownTitle": "excerpt", "showMarkdown": "Markdown", "hideMarkdown": "Markdown"} {
		if !strings.Contains(en[name], want) {
			t.Fatalf("en.%s missing %q: %q", name, want, en[name])
		}
	}
	for name, want := range map[string]string{"kindFilter": "类型", "clearKind": "类型", "kindText": "文本", "markdownTitle": "摘录", "showMarkdown": "Markdown", "hideMarkdown": "Markdown"} {
		if !strings.Contains(zh[name], want) {
			t.Fatalf("zh-Hans.%s missing %q: %q", name, want, zh[name])
		}
	}
	for name, want := range map[string]string{"kindFilter": "種類", "clearKind": "種類", "kindText": "テキスト", "markdownTitle": "抜粋", "showMarkdown": "Markdown", "hideMarkdown": "Markdown"} {
		if !strings.Contains(ja[name], want) {
			t.Fatalf("ja.%s missing %q: %q", name, want, ja[name])
		}
	}
	if !strings.Contains(en["markdownTruncated"], "2000") || !strings.Contains(zh["markdownTruncated"], "2000") || !strings.Contains(ja["markdownTruncated"], "2000") {
		t.Fatal("markdown truncation notice must name the 2000 limit in all locales")
	}
}

func TestLocalesRenderWithoutRawPlaceholdersOrEnglishLabels(t *testing.T) {
	content := strings.Repeat("字", 600) + "\n" + strings.Repeat("字", 600)
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": content})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := pageUIRequest(locale, version)
			for _, st := range []pageState{
				{Query: "notes"},
				{Query: "notes", Kind: "markdown"},
				{Query: "notes", Kind: "text"},
				{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown"},
				{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown", ShowMarkdown: true},
				{Mode: "create", DraftID: "draft-1"},
				{Mode: "review-create", DraftID: "draft-1", Path: "Notes/new-note.md", Text: "body"},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := countPageComponents(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				for _, s := range v.Sections {
					checkNoRawDigestPlaceholder(t, locale, version, s.Title)
					checkNoRawDigestPlaceholder(t, locale, version, s.Footer)
					for _, item := range s.Items {
						checkNoRawDigestPlaceholder(t, locale, version, item.Title)
						checkNoRawDigestPlaceholder(t, locale, version, item.Text)
						checkNoRawDigestPlaceholder(t, locale, version, item.Detail)
						checkNoRawDigestPlaceholder(t, locale, version, item.Subtitle)
						for _, ch := range item.Choices {
							checkNoRawDigestPlaceholder(t, locale, version, ch.Title)
						}
					}
				}
				if st.Mode == "" || st.Mode == "detail" {
					raw, _ := json.Marshal(v)
					if locale != "en" {
						for _, hardcoded := range []string{
							"Filter by kind", "Clear kind filter", "matching loaded files", "No loaded files match this kind.",
							"Show Markdown excerpt", "Hide Markdown excerpt", "Markdown excerpt",
							"Exported ", "the Markdown export stops",
						} {
							if strings.Contains(string(raw), hardcoded) {
								t.Fatalf("%s v%d %+v contains hardcoded English label %q", locale, version, st, hardcoded)
							}
						}
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := markdownSectionOf(v, tx.markdownTitle)
					if sec == nil || len(sec.Items) != 2 {
						t.Fatalf("%s v%d truncated markdown section = %+v", locale, version, sec)
					}
					notice := sec.Items[1]
					if want := fmt.Sprintf(tx.markdownTruncated, 1, 2); notice.Text != want {
						t.Fatalf("%s v%d notice = %q, want %q", locale, version, notice.Text, want)
					}
				}
				if st.Mode == "" && st.Kind != "" {
					label := tx.kindMarkdown
					if st.Kind == "text" {
						label = tx.kindText
					}
					want := fmt.Sprintf(tx.activeKind, label, 2)
					active := findPageComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && c.Text == want
					})
					if active == nil {
						t.Fatalf("%s v%d active kind text %q missing: %+v", locale, version, want, v.Sections)
					}
				}
			}
		}
	}
}
