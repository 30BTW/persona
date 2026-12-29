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
		"listTruncated":     {"%d": 1},
		"activeLabel":       {"%s": 1, "%d": 1},
		"markdownTruncated": {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Readeck リーディング", "API トークン"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	if spacedJa.MatchString("Markdownハイライトを表示") || spacedJa.MatchString("%d/%d件のハイライト") {
		t.Fatal("Japanese spacing regex flags a clean string")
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
	pageWording := map[string]string{"en": "on this page", "zh-Hans": "本页", "ja": "このページ"}
	for locale, want := range pageWording {
		fields := textFieldMap(locales[locale])
		for _, name := range []string{"activeLabel", "noLabelBookmarks"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention the current page (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{
			ID:   fmt.Sprintf("h%d", i),
			Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("q", 80)),
			Note: "note",
		})
	}
	f.highlights["bm_1"] = hs
	a := f.app()
	noConfig := newApp()

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiRequest(locale, version)

			missing, err := noConfig.render(t.Context(), r)
			if err != nil {
				t.Fatalf("%s v%d missing config: %v", locale, version, err)
			}
			if err := wire.CheckView(missing); err != nil {
				t.Fatalf("%s v%d missing config CheckView: %v", locale, version, err)
			}
			first := missing.Sections[0].Items[0]
			text := first.Title
			if first.Type == wire.ComponentText {
				text = first.Text
			}
			if text != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, text, tx.missingConfig)
			}

			for _, st := range []pageState{
				{View: "unread"},
				{View: "unread", Label: "reading"},
				{View: "unread", Label: "missing"},
				{Mode: "detail", ID: "bm_1", DraftID: "draft-1"},
				{Mode: "detail", ID: "bm_1", DraftID: "draft-1", ShowMarkdown: true},
				{Mode: "detail", ID: "bm_6", DraftID: "draft-2"},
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
				if st.Mode == "" {
					if v.Sections[0].Title != tx.results {
						t.Fatalf("%s v%d list title = %q", locale, version, v.Sections[0].Title)
					}
					if len(v.Sections) < 3 || v.Sections[1].Title != tx.labelFilter {
						t.Fatalf("%s v%d label section title missing: %+v", locale, version, v.Sections)
					}
					if st.Label == "reading" {
						active := findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, "reading")
						})
						if active == nil || !strings.Contains(active.Text, "3") {
							t.Fatalf("%s v%d active label text missing: %+v", locale, version, v.Sections[1].Items)
						}
					}
				} else {
					if st.ShowMarkdown {
						if markdownSection(v) == nil || markdownSection(v).Title != tx.markdownTitle {
							t.Fatalf("%s v%d markdown section title missing", locale, version)
						}
						if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) == nil {
							t.Fatalf("%s v%d truncation notice missing: %+v", locale, version, v.Sections)
						}
					}
					if st.ID == "bm_6" {
						empty := findComponent(v, func(c wire.Component) bool {
							return (c.Type == wire.ComponentEmpty && c.Title == tx.noHighlights) ||
								(c.Type == wire.ComponentText && c.Text == tx.noHighlights)
						})
						if empty == nil {
							t.Fatalf("%s v%d no-highlights state missing: %+v", locale, version, v.Sections)
						}
					}
				}
			}
		}
	}
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}
