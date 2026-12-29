package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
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
		"listTruncated": {"%d": 1},
		"activeFeed":    {"%s": 1, "%d": 1},
		"opmlTruncated": {"%d": 2},
		"opmlSkipped":   {"%d": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+[A-Za-z0-9%\x{FF10}-\x{FF19}\x{FF21}-\x{FF3A}\x{FF41}-\x{FF5A}]|[A-Za-z0-9%\x{FF10}-\x{FF19}\x{FF21}-\x{FF3A}\x{FF41}-\x{FF5A}][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"先頭の %d件", "%d 件の記事", "FreshRSS リーディング", "設定 › 拡張機能で FreshRSS の API", "API トークン", "記事\u3000%d件", "ＡＢＣ 記事", "記事 １２３"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	if spacedJa.MatchString("OPMLエクスポートを表示") || spacedJa.MatchString("先頭の%d件のみ表示しています。") {
		t.Fatal("Japanese spacing regex flags a clean string")
	}
	base := textFieldMap(locales["en"])
	if len(base) == 0 {
		t.Fatal("empty English locale")
	}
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
}

func TestTextsForLocaleFallback(t *testing.T) {
	for raw, want := range map[string]string{
		"en":          "FreshRSS reading",
		"en-US":       "FreshRSS reading",
		"zh-Hans":     "FreshRSS 阅读",
		"zh-Hans-CN":  "FreshRSS reading",
		"ja":          "FreshRSSリーディング",
		"ja-JP":       "FreshRSSリーディング",
		"fr":          "FreshRSS reading",
		"":            "FreshRSS reading",
		"zh-Hant":     "FreshRSS reading",
		"und-jp-latn": "FreshRSS reading",
	} {
		if got := textsFor(raw).reading; got != want {
			t.Fatalf("textsFor(%q).reading = %q, want %q", raw, got, want)
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	f.articles = sampleFeedArticles()
	a := f.app()
	noConfig := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			missing, err := noConfig.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}})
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
			states := []pageState{
				{View: "unread"},
				{View: "unread", Feed: "feed/2"},
				{View: "unread", Feed: "feed/2", ShowOPML: true},
				{View: "unread", ShowOPML: true},
				{Mode: "detail", View: "unread", ArticleID: "tag:google.com,2005:reader/item/0000000000000001"},
				{Mode: "subscriptions"},
			}
			for _, st := range states {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				checkNoRawPlaceholder := func(s string) {
					t.Helper()
					for _, marker := range []string{"%!", "%d", "%s"} {
						if strings.Contains(s, marker) {
							t.Fatalf("%s v%d %+v has unformatted placeholder %q: %q", locale, version, st, marker, s)
						}
					}
				}
				checkNoRawPlaceholder(v.Title)
				for _, sec := range v.Sections {
					checkNoRawPlaceholder(sec.Title)
					checkNoRawPlaceholder(sec.Footer)
					for _, item := range sec.Items {
						checkNoRawPlaceholder(item.Title)
						checkNoRawPlaceholder(item.Text)
						checkNoRawPlaceholder(item.Subtitle)
						checkNoRawPlaceholder(item.Detail)
						for _, ch := range item.Choices {
							checkNoRawPlaceholder(ch.Title)
						}
					}
				}
				if st.Feed == "feed/2" && st.Mode == "" {
					active := findComponentIn(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && strings.Contains(c.Text, "3")
					})
					if active == nil || active.Text != fmt.Sprintf(tx.activeFeed, "Beta Feed", 3) {
						t.Fatalf("%s v%d active feed text = %+v", locale, version, active)
					}
				}
			}
		}
	}
}
