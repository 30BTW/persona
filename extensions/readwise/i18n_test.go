package main

import (
	"fmt"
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
		"results":              {"%d": 1},
		"progress":             {"%.0f": 1},
		"activeProgressFilter": {"%s": 1, "%d": 2},
		"progressNoMatchesCap": {"%d": 1},
		"progressLoadedCap":    {"%d": 1},
		"markdownTruncated":    {"%d": 2},
		"listTruncated":        {"%d": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Readwise ブックマーク", "API キー", "設定 › 拡張機能で Readwise", "このページに %d件一致", "進捗 %.0f%%"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{"Markdownのメモとハイライト", "%d/%d行を表示しています。", "設定 › 拡張機能でReadwiseアクセストークンを追加してください。", "このページ%d/%d件", "進捗%.0f%%", "Markdownエクスポートを表示"} {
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
						t.Fatalf("%s.%s has %d %q, want %d: %q", locale, name, got, verb, count, value)
					}
				}
				for _, verb := range []string{"%s", "%d", "%.0f"} {
					if _, expected := want[verb]; !expected && strings.Contains(value, verb) {
						t.Fatalf("%s.%s has unexpected %s: %q", locale, name, verb, value)
					}
				}
				if name == "progress" && strings.Count(value, "%%") != 1 {
					t.Fatalf("%s.progress must escape one literal percent: %q", locale, value)
				}
			} else if strings.Contains(value, "%") {
				t.Fatalf("%s.%s has an unexpected placeholder: %q", locale, name, value)
			}
			if locale == "en" {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
						t.Fatalf("en.%s contains non-English rune %q: %q", name, r, value)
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
	scopeWords := map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}
	for locale, word := range scopeWords {
		if got := textFieldMap(textsFor(locale))["activeProgressFilter"]; !strings.Contains(got, word) {
			t.Fatalf("%s.activeProgressFilter lacks page scope %q: %q", locale, word, got)
		}
	}
	// The earlier Japanese strings are also free of mixed-script spaces.
	ja := textFieldMap(locales["ja"])
	for name, value := range ja {
		if match := spacedJa.FindString(value); match != "" {
			t.Fatalf("ja.%s has mixed-script spacing (%q): %q", name, match, value)
		}
	}
}

func TestTextsForResolvesRegionalAndVariantLocales(t *testing.T) {
	cases := map[string]string{
		"en":         "en",
		"en-US":      "en",
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh-CN":      "zh-Hans",
		"zh-TW":      "zh-Hans",
		"zh-Hant-TW": "zh-Hans",
		"zh_Hans_CN": "zh-Hans",
		"ja":         "ja",
		"ja-JP":      "ja",
		"fr-FR":      "en",
		"":           "en",
	}
	for locale, want := range cases {
		got := textsFor(locale)
		if got != locales[want] {
			t.Fatalf("textsFor(%q) resolved to %q, want %q", locale, got.results, locales[want].results)
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	f := newReaderFixture(t, map[string]listPage{"": {Count: 6, Results: progressDocs()}}, map[string]document{
		"p1": {ID: "p1", Title: "Quarter", Author: "Author", SourceURL: "https://example.com/p1", ReadingProgress: 0.25, Notes: "note line\nsecond", HTMLContent: "<p>Body.</p>"},
	}, map[string][]document{"p1": {{ID: "h1", ParentID: "p1", Content: "Highlight", Notes: "Note"}}})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, filter := range []string{"", "in_progress", "unread"} {
				v, err := a.page(t.Context(), uiRequestFor(locale, version), pageState{Progress: filter})
				if err != nil {
					t.Fatalf("%s v%d %q: %v", locale, version, filter, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %q CheckView: %v", locale, version, filter, err)
				}
				text := fmt.Sprint(v)
				for _, raw := range []string{"%s", "%d", "%.0f", "%%"} {
					if strings.Contains(text, raw) {
						t.Fatalf("%s v%d %q view has raw placeholder %q: %s", locale, version, filter, raw, text)
					}
				}
			}
			dv, err := detailViewWithToken(uiRequestFor(locale, version), pageState{Mode: "detail", DocumentID: "p1", DraftID: "d1", ShowMarkdown: true},
				document{ID: "p1", Title: "Quarter", Author: "Author", SourceURL: "https://example.com/p1", ReadingProgress: 0.25, Notes: "note line\nsecond", HTMLContent: "<p>Body.</p>"},
				[]document{{ID: "h1", ParentID: "p1", Content: "Highlight", Notes: "Note"}}, testToken)
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(dv); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			text := fmt.Sprint(dv)
			for _, raw := range []string{"%s", "%d", "%.0f", "%%"} {
				if strings.Contains(text, raw) {
					t.Fatalf("%s v%d detail has raw placeholder %q: %s", locale, version, raw, text)
				}
			}
		}
	}
}
