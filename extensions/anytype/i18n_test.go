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
		"objects":           {"%d": 1},
		"activeType":        {"%s": 1, "%d": 1},
		"listTruncated":     {"%d": 1},
		"markdownTruncated": {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のオブジェクト", "Anytype ナレッジ", "API キー", "Markdown 本文"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	if spacedJa.MatchString("Markdownエクスポートを表示") || spacedJa.MatchString("%d/%d行のみエクスポートしました。") || spacedJa.MatchString("オブジェクトID") {
		t.Fatal("Japanese spacing regex flags a clean string")
	}
	if len(locales) != 3 || locales["en"] == nil || locales["zh-Hans"] == nil || locales["ja"] == nil {
		t.Fatalf("locale set = %v, want en, zh-Hans and ja", len(locales))
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		fields := textFieldMap(tx)
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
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
}

func checkNoRawPlaceholders(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Note one", "note", "Note"),
		typedObject("obj-3", "Secret one", "secret", "Page "+testToken),
		typedObject("obj-4", "Marker one", "marker", "[REDACTED] type"),
	}
	item := sampleObject()
	item.Markdown = "line one\nline two\nline three"
	f := newFilteredAnytype(t, append(objects, item))
	a := f.app()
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
			if text != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, text, tx.missingConfig)
			}

			spaces, err := a.page(t.Context(), r, pageState{})
			if err != nil {
				t.Fatalf("%s v%d spaces: %v", locale, version, err)
			}
			if err := wire.CheckView(spaces); err != nil {
				t.Fatalf("%s v%d spaces CheckView: %v", locale, version, err)
			}
			if spaces.Title != tx.knowledge || spaces.Sections[0].Title != tx.spaces {
				t.Fatalf("%s v%d spaces labels = %q / %q", locale, version, spaces.Title, spaces.Sections[0].Title)
			}

			for _, st := range []pageState{
				{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"},
				{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Page"},
				{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "missing"},
				{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: "object-1"},
				{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: "object-1", ShowMarkdown: true},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v: CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				checkNoRawPlaceholders(t, locale, version, v.Title)
				for _, s := range v.Sections {
					checkNoRawPlaceholders(t, locale, version, s.Title)
					checkNoRawPlaceholders(t, locale, version, s.Footer)
					for _, c := range s.Items {
						checkNoRawPlaceholders(t, locale, version, c.Title)
						checkNoRawPlaceholders(t, locale, version, c.Text)
						checkNoRawPlaceholders(t, locale, version, c.Detail)
						checkNoRawPlaceholders(t, locale, version, c.Subtitle)
						for _, ch := range c.Choices {
							checkNoRawPlaceholders(t, locale, version, ch.Title)
						}
					}
				}
				switch st.Mode {
				case "objects":
					rows := 0
					for _, c := range v.Sections[0].Items {
						if c.Type == wire.ComponentRow {
							rows++
						}
					}
					if v.Sections[0].Title != fmt.Sprintf(tx.objects, rows) {
						t.Fatalf("%s v%d list title = %q, rows=%d", locale, version, v.Sections[0].Title, rows)
					}
					sec := findSectionByTitle(v, tx.typeFilter)
					if sec == nil {
						t.Fatalf("%s v%d type filter section missing", locale, version)
					}
					if v.Sections[len(v.Sections)-1].Title != tx.actions {
						t.Fatalf("%s v%d actions title = %q", locale, version, v.Sections[len(v.Sections)-1].Title)
					}
					switch st.TypeFilter {
					case "Page":
						wantActive := fmt.Sprintf(tx.activeType, "Page", 2)
						if active := findComponentIn(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && c.Text == wantActive
						}); active == nil {
							t.Fatalf("%s v%d active type text = %+v, want %q", locale, version, sec.Items, wantActive)
						}
						if clear := findComponentIn(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == clearTypeFilterAction
						}); clear == nil || clear.Title != tx.clearTypeFilter {
							t.Fatalf("%s v%d clear button = %+v, want %q", locale, version, clear, tx.clearTypeFilter)
						}
					case "missing":
						if empty := findComponentIn(v, func(c wire.Component) bool {
							return (c.Type == wire.ComponentEmpty && c.Title == tx.noTypeObjects) ||
								(c.Type == wire.ComponentText && c.Text == tx.noTypeObjects)
						}); empty == nil {
							t.Fatalf("%s v%d missing-filter empty state = %+v", locale, version, v.Sections)
						}
					}
				case "detail":
					if v.Sections[0].Title != tx.details {
						t.Fatalf("%s v%d detail title = %q", locale, version, v.Sections[0].Title)
					}
					mdTitle := tx.showMarkdown
					if st.ShowMarkdown {
						mdTitle = tx.hideMarkdown
					}
					if btn := findComponentIn(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
					}); btn == nil || btn.Title != mdTitle {
						t.Fatalf("%s v%d markdown button = %+v, want %q", locale, version, btn, mdTitle)
					}
					if st.ShowMarkdown && findSectionByTitle(v, tx.markdownTitle) == nil {
						t.Fatalf("%s v%d markdown section title missing", locale, version)
					}
				}
			}
		}
	}
}

func TestLocalesFooterCopyAcrossLanguages(t *testing.T) {
	sparse := make([]knowledgeObject, 0, 51)
	for i := 0; i < 50; i++ {
		sparse = append(sparse, typedObject(fmt.Sprintf("sparse-%02d", i+1), "Page", "page", "Page"))
	}
	sparse = append(sparse, typedObject("sparse-51", "Note", "note", "Note"))
	sf := newFilteredAnytype(t, sparse)
	sa := sf.app()
	truncated := make([]knowledgeObject, 0, 300)
	for i := 0; i < 300; i++ {
		truncated = append(truncated, typedObject(fmt.Sprintf("many-%03d", i+1), "Page", "page", "Page"))
	}
	tf := newFilteredAnytype(t, truncated)
	ta := tf.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiReq(locale, version)
			sparseView, err := sa.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Note"})
			if err != nil {
				t.Fatalf("%s v%d sparse: %v", locale, version, err)
			}
			if err := wire.CheckView(sparseView); err != nil {
				t.Fatalf("%s v%d sparse CheckView: %v", locale, version, err)
			}
			if sparseView.Sections[0].Footer != tx.noTypeObjectsMore {
				t.Fatalf("%s v%d sparse footer = %q, want %q", locale, version, sparseView.Sections[0].Footer, tx.noTypeObjectsMore)
			}
			truncView, err := ta.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", Offset: 200})
			if err != nil {
				t.Fatalf("%s v%d truncated: %v", locale, version, err)
			}
			if err := wire.CheckView(truncView); err != nil {
				t.Fatalf("%s v%d truncated CheckView: %v", locale, version, err)
			}
			if want := fmt.Sprintf(tx.listTruncated, maxViewObjects); truncView.Sections[0].Footer != want {
				t.Fatalf("%s v%d truncated footer = %q, want %q", locale, version, truncView.Sections[0].Footer, want)
			}
			emptyView, err := ta.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", Offset: 200, TypeFilter: "Note"})
			if err != nil {
				t.Fatalf("%s v%d truncated empty: %v", locale, version, err)
			}
			if err := wire.CheckView(emptyView); err != nil {
				t.Fatalf("%s v%d truncated empty CheckView: %v", locale, version, err)
			}
			if emptyView.Sections[0].Footer != tx.listTruncatedEmpty {
				t.Fatalf("%s v%d truncated empty footer = %q, want %q", locale, version, emptyView.Sections[0].Footer, tx.listTruncatedEmpty)
			}
		}
	}
}

func TestLocaleResolutionFallback(t *testing.T) {
	cases := map[string]string{
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh-CN":      "zh-Hans",
		"zh_Hans_CN": "zh-Hans",
		"zh":         "zh-Hans",
		"ja":         "ja",
		"ja-JP":      "ja",
		"en":         "en",
		"en-US":      "en",
		"fr":         "en",
		"de-DE":      "en",
		"":           "en",
		"ZH-hans-cn": "zh-Hans",
		"JA_jp":      "ja",
	}
	for input, want := range cases {
		if got := textsFor(input); got != textsFor(want) {
			t.Fatalf("textsFor(%q) did not resolve to %q", input, want)
		}
	}
}
