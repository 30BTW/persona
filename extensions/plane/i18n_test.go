package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func planeTextFields(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		out[v.Type().Field(i).Name] = v.Field(i).String()
	}
	return out
}

func TestPlaneLocalesCompleteAndJapaneseSpacing(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"items":                  {"%d": 1},
		"activeFocusFilter":      {"%s": 1, "%d": 1},
		"workItemsTruncated":     {"%d": 1},
		"markdownTruncated":      {"%d": 2},
		"markdownHeader":         {"%d": 1, "%s": 1},
		"markdownHeaderUntitled": {"%d": 1},
		"markdownSequence":       {"%d": 1},
		"markdownState":          {"%s": 1},
		"markdownPriority":       {"%s": 1},
		"markdownDue":            {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件の作業項目", "Plane 作業項目", "API キー", "2000 文字"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "Plane作業項目", "2000文字", "Markdown作業項目概要"} {
		if spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex flags a clean string %q", sample)
		}
	}
	spacedJaPunct := regexp.MustCompile(`[：、。][ \t]+[A-Za-z0-9%]`)
	if !spacedJaPunct.MatchString("期限： %s") || !spacedJaPunct.MatchString("状態： high") {
		t.Fatal("Japanese punctuation spacing regex does not catch spaced samples")
	}
	if spacedJaPunct.MatchString("期限：%s") || spacedJaPunct.MatchString("状態：high") {
		t.Fatal("Japanese punctuation spacing regex flags clean samples")
	}
	base := planeTextFields(locales["en"])
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		fields := planeTextFields(tx)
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
				if match := spacedJaPunct.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space after Japanese punctuation (%q): %q", name, match, value)
				}
			}
		}
		for _, name := range []string{"focusAll", "focusHigh", "focusOverdue"} {
			if got := utf8.RuneCountInString(fields[name]); got > maxSegmentedTitleRunes {
				t.Fatalf("%s.%s is %d characters, segmented limit is %d", locale, name, got, maxSegmentedTitleRunes)
			}
		}
	}
	loadedWording := map[string]string{"en": "loaded work items", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み作業項目"}
	for locale, want := range loadedWording {
		fields := planeTextFields(locales[locale])
		for _, name := range []string{"activeFocusFilter", "noFocusMatches"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded work items (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func TestPlaneTextsForLocaleFallback(t *testing.T) {
	cases := map[string]*texts{
		"zh-CN":   locales["zh-Hans"],
		"zh_Hans": locales["zh-Hans"],
		"zh-Hant": locales["zh-Hans"],
		"ja-JP":   locales["ja"],
		"ja_JP":   locales["ja"],
		"en-US":   locales["en"],
		"fr":      locales["en"],
		"":        locales["en"],
		"zh-Hans": locales["zh-Hans"],
		"ja":      locales["ja"],
	}
	for input, want := range cases {
		if got := textsFor(input); got != want {
			t.Fatalf("textsFor(%q) = %p, want %p", input, got, want)
		}
	}
}

func TestPlaneLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	item := planeMDFixtureItem()
	item.DescriptionStripped = strings.Repeat("long description line\n", 150)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
	a := f.app(planeFocusNow())
	noConfig := newApp()
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	spacedJaPunct := regexp.MustCompile(`[：、。][ \t]+[A-Za-z0-9%]`)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			missing, err := noConfig.render(t.Context(), r)
			if err != nil {
				t.Fatalf("%s v%d missing config: %v", locale, version, err)
			}
			if err := wire.CheckView(missing); err != nil {
				t.Fatalf("%s v%d missing config CheckView: %v", locale, version, err)
			}
			if missing.Sections[0].Items[0].Title != tx.missingConfig {
				t.Fatalf("%s v%d missing config title = %q", locale, version, missing.Sections[0].Items[0].Title)
			}
			views := map[string]*wire.View{}
			list, err := a.page(t.Context(), r, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			views["list"] = list
			filtered, err := a.page(t.Context(), r, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: "overdue"})
			if err != nil {
				t.Fatalf("%s v%d filtered list: %v", locale, version, err)
			}
			views["filtered"] = filtered
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			views["detail"] = detail
			mdDetail, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID, ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d md detail: %v", locale, version, err)
			}
			views["md"] = mdDetail
			create, err := a.page(t.Context(), r, pageState{Mode: "create", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", DraftID: "draft-i18n", Name: "Draft", Description: "Body", Priority: "high", TargetDate: "2026-12-31"})
			if err != nil {
				t.Fatalf("%s v%d create: %v", locale, version, err)
			}
			views["create"] = create
			review, err := a.page(t.Context(), r, pageState{Mode: "review-create", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", DraftID: "draft-i18n", Name: "Draft", Description: "Body", Priority: "high", TargetDate: "2026-12-31"})
			if err != nil {
				t.Fatalf("%s v%d review-create: %v", locale, version, err)
			}
			views["review-create"] = review
			edit, err := a.page(t.Context(), r, pageState{Mode: "edit", ProjectID: "project-1", WorkItemID: item.ID, DraftID: "draft-i18n"})
			if err != nil {
				t.Fatalf("%s v%d edit: %v", locale, version, err)
			}
			views["edit"] = edit
			reviewEdit, err := a.page(t.Context(), r, pageState{Mode: "review-edit", ProjectID: "project-1", WorkItemID: item.ID, DraftID: "draft-i18n", Priority: "high", StateID: "state-backlog"})
			if err != nil {
				t.Fatalf("%s v%d review-edit: %v", locale, version, err)
			}
			views["review-edit"] = reviewEdit
			for name, v := range views {
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %s CheckView: %v", locale, version, name, err)
				}
				text := planeFocusAllText(v)
				for _, bad := range []string{"%!", "%d", "%s"} {
					if strings.Contains(text, bad) {
						t.Fatalf("%s v%d %s raw placeholder %q:\n%s", locale, version, name, bad, text)
					}
				}
				if locale == "ja" {
					if match := spacedJa.FindString(text); match != "" {
						t.Fatalf("%s v%d %s Japanese/English spacing %q:\n%s", locale, version, name, match, text)
					}
					if match := spacedJaPunct.FindString(text); match != "" {
						t.Fatalf("%s v%d %s Japanese punctuation spacing %q:\n%s", locale, version, name, match, text)
					}
				}
			}
		}
	}
}
