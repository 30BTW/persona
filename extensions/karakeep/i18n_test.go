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

var pageMarker = map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}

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
		"results":           {"%d": 1},
		"activeTag":         {"%s": 1, "%d": 1},
		"markdownTruncated": {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Karakeep ブックマーク", "API キー", "設定 › 拡張機能で Karakeep"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{"Markdownのハイライトとメモを表示", "%d/%d件のハイライト", "Karakeepブックマーク", "設定 › 拡張機能でKarakeepインスタンスURLとAPIキーを設定してください。"} {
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
		for _, name := range []string{"activeTag", "noTagBookmarks"} {
			if !strings.Contains(fields[name], pageMarker[locale]) {
				t.Fatalf("%s.%s must mark the current page with %q: %q", locale, name, pageMarker[locale], fields[name])
			}
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	bookmarks := append(sampleTaggedBookmarks(), pageTestBookmark("bm-plain", nil, false, false))
	bookmarks[len(bookmarks)-1].Note = ""
	bookmarks[len(bookmarks)-1].Summary = ""
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: bookmarks},
	})
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{ID: fmt.Sprintf("h%d", i), BookmarkID: "bm-1", Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("q", 80)), Note: "note"})
	}
	f.setHighlights("bm-1", hs)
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
			if version < minEmptyUIVersion && first.Type != wire.ComponentText {
				t.Fatalf("%s v%d missing config used %q below UI version %d", locale, version, first.Type, minEmptyUIVersion)
			}
			if version >= minEmptyUIVersion && first.Type != wire.ComponentEmpty {
				t.Fatalf("%s v%d missing config used %q on modern UI", locale, version, first.Type)
			}

			for _, st := range []pageState{
				{Mode: "list"},
				{Mode: "list", Tag: "reading"},
				{Mode: "list", Tag: "missing"},
				{Mode: "detail", BookmarkID: "bm-1", DraftID: "draft-1"},
				{Mode: "detail", BookmarkID: "bm-1", DraftID: "draft-1", ShowMarkdown: true},
				{Mode: "detail", BookmarkID: "bm-plain", DraftID: "draft-2"},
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
				if st.Mode == "" || st.Mode == "list" {
					if v.Sections[0].Title != fmt.Sprintf(tx.results, len(rowKeys(v.Sections[0]))) {
						t.Fatalf("%s v%d list title = %q", locale, version, v.Sections[0].Title)
					}
					if len(v.Sections) == 2 && v.Sections[1].Title != tx.tagFilter {
						t.Fatalf("%s v%d tag section title = %q", locale, version, v.Sections[1].Title)
					}
					if st.Tag == "reading" {
						active := findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, "reading")
						})
						if active == nil || !strings.Contains(active.Text, "3") || !strings.Contains(active.Text, pageMarker[locale]) {
							t.Fatalf("%s v%d active tag text missing current-page count: %+v", locale, version, v.Sections[1].Items)
						}
					}
					if st.Tag == "missing" {
						empty := findComponent(v, func(c wire.Component) bool {
							return (c.Type == wire.ComponentEmpty && c.Title == tx.noTagBookmarks) ||
								(c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noTagBookmarks))
						})
						if empty == nil {
							t.Fatalf("%s v%d no-tag empty state missing: %+v", locale, version, v.Sections[0].Items)
						}
						if version < minEmptyUIVersion && empty.Type != wire.ComponentText {
							t.Fatalf("%s v%d no-tag empty state used %q below UI version %d", locale, version, empty.Type, minEmptyUIVersion)
						}
					}
				} else {
					if st.ShowMarkdown {
						if markdownSection(v) == nil || markdownSection(v).Title != tx.markdownTitle {
							t.Fatalf("%s v%d markdown section title missing", locale, version)
						}
						if findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
						}) == nil {
							t.Fatalf("%s v%d truncation notice missing: %+v", locale, version, v.Sections)
						}
					}
					if st.BookmarkID == "bm-plain" {
						if findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
							t.Fatalf("%s v%d bookmark without highlights or note exposed markdown toggle", locale, version)
						}
					}
				}
				if version < minSegmentedUIVersion && findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
					t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
				}
				if version < minEmptyUIVersion && findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
					t.Fatalf("%s v%d used empty component below UI version %d", locale, version, minEmptyUIVersion)
				}
				if version < minCodeUIVersion && findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
					t.Fatalf("%s v%d used code component below UI version %d", locale, version, minCodeUIVersion)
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
