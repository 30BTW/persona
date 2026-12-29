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
		"results":              {"%d": 1},
		"listTruncated":        {"%d": 1},
		"collectionsTruncated": {"%d": 1},
		"savedHere":            {"%s": 1},
		"activeTag":            {"%s": 1, "%d": 1},
		"markdownTruncated":    {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のリンク", "Raindrop に接続", "API トークン", "2000 文字"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{
		"Markdownハイライトを表示",
		"%d/%d件のハイライト",
		"設定 › 拡張機能でRaindropアクセストークンを追加してください。",
		"タグ：%s・%d件一致",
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
	if textsFor("ja-JP") != locales["ja"] || textsFor("fr") != locales["en"] {
		t.Fatal("locale fallback changed")
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, sampleTaggedBookmarks())
	detail := makeTagRaindrop(1, "One", []string{"reading", "later"}, true, "https://example.com/1")
	detail.Note = "Personal note"
	for i := range 40 {
		detail.Highlights = append(detail.Highlights, highlight{ID: fmt.Sprintf("h%d", i), Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("字", 40)), Note: "note"})
	}
	f.setDetail(detail)
	f.setDetail(makeTagRaindrop(2, "Two", nil, false, "https://example.com/2"))
	a := f.app(tagTestToken)
	noConfig := newApp()

	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiReq(locale, version)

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
			if text != tx.missingToken {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, text, tx.missingToken)
			}

			for _, st := range []pageState{
				{Mode: "list"},
				{Mode: "list", Tag: "reading"},
				{Mode: "list", Tag: "missing"},
				{Mode: "detail", Bookmark: 1, DraftID: "draft-1"},
				{Mode: "detail", Bookmark: 1, DraftID: "draft-1", ShowMarkdown: true},
				{Mode: "detail", Bookmark: 2, DraftID: "draft-2"},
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
					wantCount := 6
					switch st.Tag {
					case "reading":
						wantCount = 3
					case "missing":
						wantCount = 0
					}
					if v.Sections[0].Title != fmt.Sprintf(tx.results, wantCount) {
						t.Fatalf("%s v%d list title = %q, want %q", locale, version, v.Sections[0].Title, fmt.Sprintf(tx.results, wantCount))
					}
					if len(v.Sections) != 2 || v.Sections[1].Title != tx.tagFilter {
						t.Fatalf("%s v%d tag section = %+v", locale, version, v.Sections)
					}
					if st.Tag == "reading" {
						active := findComp(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, "reading")
						})
						if active == nil || !strings.Contains(active.Text, "3") {
							t.Fatalf("%s v%d active tag text missing: %+v", locale, version, v.Sections[1].Items)
						}
					}
				} else {
					if st.ShowMarkdown {
						if markdownSection(v) == nil || markdownSection(v).Title != tx.markdownTitle {
							t.Fatalf("%s v%d markdown section title missing", locale, version)
						}
						if findComp(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
						}) == nil {
							t.Fatalf("%s v%d truncation notice missing: %+v", locale, version, v.Sections)
						}
					}
					if st.Bookmark == 2 {
						empty := findComp(v, func(c wire.Component) bool {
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

func TestTagFilterCopyNamesLoadedBookmarks(t *testing.T) {
	phrases := map[string]string{
		"en":      "loaded bookmarks",
		"zh-Hans": "已加载书签",
		"ja":      "読み込み済みブックマーク",
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for locale, phrase := range phrases {
		tx := textsFor(locale)
		for name, value := range map[string]string{"activeTag": tx.activeTag, "noTagBookmarks": tx.noTagBookmarks} {
			if !strings.Contains(value, phrase) {
				t.Fatalf("%s.%s = %q, want %q", locale, name, value, phrase)
			}
			if locale == "ja" && spacedJa.MatchString(value) {
				t.Fatalf("ja.%s puts a space between Japanese and English/numbers: %q", name, value)
			}
		}
	}
}
