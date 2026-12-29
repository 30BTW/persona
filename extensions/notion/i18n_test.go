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
		"activeTimeFilter":  {"%s": 1, "%d": 1},
		"markdownTruncated": {"%d": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のページ", "Notion ページ", "Notion で開く", "設定 › 拡張機能で Notion"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{
		"Markdownノートを表示",
		"%d/%d行をエクスポートしました。",
		"Notionページ",
		"設定 › 拡張機能でNotion integration secretを追加してください。",
		"絞り込み：%s・このページで%d件一致",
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
		for _, name := range []string{"activeTimeFilter", "noTimeFilterPages"} {
			if !strings.Contains(fields[name], pageMarker[locale]) {
				t.Fatalf("%s.%s must mark the current page with %q: %q", locale, name, pageMarker[locale], fields[name])
			}
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	f.setPage("page-recent", testPage("page-recent", "Recent", "2026-12-28T00:00:00Z", "https://www.notion.so/recent"))
	f.setBlocks("page-recent", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Line one")}})
	a := f.app()
	a.now = fixedTestNow()
	emptyFake := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{
		testPage("page-old", "Old", "2026-10-01T00:00:00Z", "https://www.notion.so/old"),
	}}})
	emptyApp := emptyFake.app()
	emptyApp.now = fixedTestNow()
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
			if missing.Sections[0].Items[0].Title != tx.missingToken {
				t.Fatalf("%s v%d missing config = %q", locale, version, missing.Sections[0].Items[0].Title)
			}
			for _, st := range []pageState{
				{Mode: "list"},
				{Mode: "list", TimeFilter: "7d"},
				{Mode: "list", TimeFilter: "30d"},
				{Mode: "detail", PageID: "page-recent"},
				{Mode: "detail", PageID: "page-recent", ShowMarkdown: true},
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
				checkNoRawPlaceholder(t, locale, version, v)
				if st.Mode == "" || st.Mode == "list" {
					if v.Sections[0].Title != fmt.Sprintf(tx.results, len(rowKeys(v.Sections[0]))) {
						t.Fatalf("%s v%d list title = %q", locale, version, v.Sections[0].Title)
					}
					if len(v.Sections) != 2 || v.Sections[1].Title != tx.timeFilter {
						t.Fatalf("%s v%d time filter section = %+v", locale, version, v.Sections)
					}
					if st.TimeFilter != "" {
						active := findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && strings.Contains(c.Text, pageMarker[locale])
						})
						if active == nil {
							t.Fatalf("%s v%d active time filter missing page marker: %+v", locale, version, v.Sections[1].Items)
						}
					}
				} else if st.ShowMarkdown {
					sec := findComponent(v, func(c wire.Component) bool {
						return (c.Type == wire.ComponentCode || c.Type == wire.ComponentText) && strings.Contains(c.Text, "# ")
					})
					if sec == nil {
						t.Fatalf("%s v%d markdown export missing", locale, version)
					}
					if version >= minCodeUIVersion && sec.Type != wire.ComponentCode {
						t.Fatalf("%s v%d markdown used %q on modern UI", locale, version, sec.Type)
					}
					if version < minCodeUIVersion && (sec.Type != wire.ComponentText || sec.Style != wire.TextStyleCode) {
						t.Fatalf("%s v%d markdown fallback = %+v", locale, version, sec)
					}
				}
				if version < minSegmentedUIVersion && findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
					t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
				}
				if version < minCodeUIVersion && findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
					t.Fatalf("%s v%d used code component below UI version %d", locale, version, minCodeUIVersion)
				}
			}
			emptyV, err := emptyApp.page(t.Context(), r, pageState{Mode: "list", TimeFilter: "7d"})
			if err != nil {
				t.Fatalf("%s v%d empty filtered list: %v", locale, version, err)
			}
			if err := wire.CheckView(emptyV); err != nil {
				t.Fatalf("%s v%d empty filtered list CheckView: %v", locale, version, err)
			}
			empty := findComponent(emptyV, func(c wire.Component) bool {
				return c.Type == wire.ComponentEmpty && c.Title == tx.noTimeFilterPages
			})
			if empty == nil || !strings.Contains(empty.Title, pageMarker[locale]) {
				t.Fatalf("%s v%d filtered empty state missing page marker: %+v", locale, version, emptyV.Sections[0].Items)
			}
		}
	}
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, v *wire.View) {
	t.Helper()
	check := func(s string) {
		if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
			t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
		}
	}
	check(v.Title)
	for _, s := range v.Sections {
		check(s.Title)
		check(s.Footer)
		for _, item := range s.Items {
			check(item.Title)
			check(item.Text)
			check(item.Subtitle)
			check(item.Detail)
			for _, ch := range item.Choices {
				check(ch.Title)
			}
		}
	}
}

func TestTextsForResolvesLocaleVariants(t *testing.T) {
	for _, locale := range []string{"zh", "zh-CN", "zh-Hans-CN", "zh-TW", "zh-Hant", "zh_CN"} {
		if got := textsFor(locale); got != locales["zh-Hans"] {
			t.Fatalf("textsFor(%q) did not resolve to zh-Hans", locale)
		}
	}
	for _, locale := range []string{"ja", "ja-JP", "ja_JP"} {
		if got := textsFor(locale); got != locales["ja"] {
			t.Fatalf("textsFor(%q) did not resolve to ja", locale)
		}
	}
	for _, locale := range []string{"", "en", "en-US", "fr", "de-DE"} {
		if got := textsFor(locale); got != locales["en"] {
			t.Fatalf("textsFor(%q) did not resolve to en", locale)
		}
	}
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	a := f.app()
	a.now = fixedTestNow()
	v, err := a.page(t.Context(), uiRequest("zh-Hans-CN", 6), pageState{Mode: "list", TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	active := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "当前页")
	})
	if active == nil {
		t.Fatalf("zh-Hans-CN active filter did not use Chinese copy: %+v", v.Sections[1].Items)
	}
}

func TestListMoreAndUntitledUseLocalizedTexts(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{
		"": {Results: []notionPage{
			testPage("page-untitled", "", "2026-12-28T00:00:00Z", "https://www.notion.so/u"),
		}, HasMore: true, NextCursor: ptrString("c1")},
	})
	a := f.app()
	a.now = fixedTestNow()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), uiRequest(locale, 6), pageState{Mode: "list"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		if v.Sections[0].More == nil || v.Sections[0].More.Title != tx.more {
			t.Fatalf("%s More title = %+v, want %q", locale, v.Sections[0].More, tx.more)
		}
		row := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
		if row == nil || row.Title != tx.untitled {
			t.Fatalf("%s row title = %+v, want %q", locale, row, tx.untitled)
		}
		detail := detailViewWith(uiRequest(locale, 6), pageState{Mode: "detail", PageID: "page-untitled"},
			testPage("page-untitled", "", "", ""), nil, []blockNode{}, "")
		if err := wire.CheckView(detail); err != nil {
			t.Fatalf("%s detail CheckView: %v", locale, err)
		}
		if detail.Title != tx.untitled {
			t.Fatalf("%s detail title = %q, want %q", locale, detail.Title, tx.untitled)
		}
		create, err := a.page(t.Context(), uiRequest(locale, 6), pageState{Mode: "create", DraftID: "d1"})
		if err != nil {
			t.Fatalf("%s create: %v", locale, err)
		}
		if err := wire.CheckView(create); err != nil {
			t.Fatalf("%s create CheckView: %v", locale, err)
		}
		field := findComponent(create, func(c wire.Component) bool { return c.Name == "parent_id" })
		if field == nil || len(field.Choices) == 0 || field.Choices[0].Title != tx.untitled {
			t.Fatalf("%s create parent choice = %+v, want %q", locale, field, tx.untitled)
		}
	}
	if textsFor("ja").more != "さらに読み込む" || textsFor("ja").untitled != "無題" {
		t.Fatalf("ja localization values = %q / %q", textsFor("ja").more, textsFor("ja").untitled)
	}
	if textsFor("zh-Hans").more != "加载更多" || textsFor("zh-Hans").untitled != "未命名" {
		t.Fatalf("zh-Hans localization values = %q / %q", textsFor("zh-Hans").more, textsFor("zh-Hans").untitled)
	}
}
