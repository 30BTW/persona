package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := map[string]string{}
	t := v.Type()
	for i := range t.NumField() {
		out[t.Field(i).Name] = v.Field(i).String()
	}
	return out
}

var formatVerbRe = regexp.MustCompile(`%[a-zA-Z%]`)

func formatVerbs(s string) string {
	return strings.Join(formatVerbRe.FindAllString(s, -1), ",")
}

func TestLocalesCompleteTrilingualAndJapaneseSpacing(t *testing.T) {
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"日本語 English", "English 日本語", "課題 3件", "3 件の課題"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("spacedJa regex does not match %q", sample)
		}
	}
	for _, sample := range []string{"日本語English", "課題3件", "3件の課題", "設定 › 拡張機能"} {
		if spacedJa.MatchString(sample) {
			t.Fatalf("spacedJa regex falsely matches %q", sample)
		}
	}
	base := textFieldMap(locales["en"])
	if len(base) == 0 {
		t.Fatal("empty en locale")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		m := textFieldMap(tx)
		if len(m) != len(base) {
			t.Fatalf("%s has %d fields, want %d", locale, len(m), len(base))
		}
		for name, baseValue := range base {
			value, ok := m[name]
			if !ok {
				t.Fatalf("%s missing field %s", locale, name)
			}
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if strings.Contains(value, "%!") {
				t.Fatalf("%s.%s contains a raw placeholder: %q", locale, name, value)
			}
			if got, want := formatVerbs(value), formatVerbs(baseValue); got != want {
				t.Fatalf("%s.%s verbs = %q, want %q (%q)", locale, name, got, want, value)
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
	cases := map[string]string{
		"en":         "en",
		"en-US":      "en",
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh_CN":      "zh-Hans",
		"zh-CN":      "zh-Hans",
		"ja":         "ja",
		"ja-JP":      "ja",
		"fr-FR":      "en",
	}
	for locale, want := range cases {
		if got := textsFor(locale); got != locales[want] {
			t.Fatalf("textsFor(%q) did not resolve to %s", locale, want)
		}
	}
}

func TestLocalizedViewsAcrossLocalesAndVersions(t *testing.T) {
	f := newFakeRedmine(t)
	a := f.app()
	loadedWording := map[string]string{"en": "loaded issues", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み課題"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 3, 6} {
			for _, st := range []pageState{
				{},
				{Mode: "detail", IssueID: 42},
				{Mode: "detail", IssueID: 42, ShowMarkdown: true},
				{Mode: "projects"},
				{Mode: "create", ProjectID: 7, ProjectName: "Reading", DraftID: "draft-1", Subject: "Keep context", Description: "Preserve the source."},
				{Mode: "review-create", ProjectID: 7, ProjectName: "Reading", DraftID: "draft-1", Subject: "Keep context", Description: "Preserve the source."},
			} {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewItemCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				for _, section := range v.Sections {
					checkNoRawPlaceholder(t, locale, version, section.Title)
					checkNoRawPlaceholder(t, locale, version, section.Footer)
					for _, item := range section.Items {
						checkNoRawPlaceholder(t, locale, version, item.Title)
						checkNoRawPlaceholder(t, locale, version, item.Text)
						checkNoRawPlaceholder(t, locale, version, item.Detail)
						checkNoRawPlaceholder(t, locale, version, item.Subtitle)
						for _, choice := range item.Choices {
							checkNoRawPlaceholder(t, locale, version, choice.Title)
						}
					}
				}
				if st.Mode == "" {
					sec := sectionByTitle(v, tx.dueFilter)
					if sec == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					status := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
					if status == nil || !strings.Contains(status.Text, loadedWording[locale]) {
						t.Fatalf("%s v%d status = %+v", locale, version, status)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := sectionByTitle(v, tx.markdownTitle)
					if sec == nil || len(sec.Items) == 0 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
				}
			}
		}
	}
	undated := issue{ID: 9, Subject: "Undated", Project: namedResource{ID: 7, Name: "Reading"}}
	emptyServer := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 1, undated)
		}
		return duePage(offset, 1)
	})
	emptyApp := emptyServer.app(dueTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty filter state = %+v, want %q", locale, empty, tx.noDueMatches)
		}
	}
}
