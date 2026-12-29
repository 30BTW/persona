package main

import (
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

func TestLocalesDefineEveryTextWithConsistentPlaceholders(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"activeStatusFilter": {"%s": 1, "%d": 1},
		"listTruncated":      {"%d": 1},
		"markdownTruncated":  {"%d": 2},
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
		}
	}
}

func TestJapaneseTextHasNoSpacesBetweenJapaneseAndEnglishOrNumbers(t *testing.T) {
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+[A-Za-z0-9%{}]|[A-Za-z0-9%{}][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"Outline ナレッジ", "設定 › 拡張機能で Outline の", "Markdown 本文", "%d 件", "2000 文字"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, clean := range []string{"Outlineナレッジ", "Markdown本文", "%d件", "2000文字", "設定 › 拡張機能でOutlineのインスタンスURLとAPIキーを設定してください。", "絞り込み：%s・読み込み済みのドキュメントで%d件一致"} {
		if spacedJa.MatchString(clean) {
			t.Fatalf("Japanese spacing regex flags clean string %q", clean)
		}
	}
	for name, value := range textFieldMap(locales["ja"]) {
		if spacedJa.MatchString(value) {
			t.Fatalf("ja.%s has a space between Japanese and English or numbers: %q", name, value)
		}
	}
}

func TestDetailAndFilterLabelsComeFromLocaleTexts(t *testing.T) {
	item := sampleDocument()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
		v := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: item.ID, ShowMarkdown: true}, item, testToken)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s detail CheckView: %v", locale, err)
		}
		found := map[string]bool{}
		for _, sec := range v.Sections {
			if sec.Title == tx.knowledge {
				found["knowledge"] = true
			}
			if sec.Title == tx.document {
				found["document"] = true
			}
			if sec.Title == tx.markdownTitle {
				found["markdownTitle"] = true
			}
			for _, comp := range sec.Items {
				if comp.Type == wire.ComponentButton {
					switch comp.Title {
					case tx.hideMarkdown:
						found["hideMarkdown"] = true
					case tx.back:
						found["back"] = true
					}
				}
			}
		}
		for _, key := range []string{"knowledge", "document", "markdownTitle", "hideMarkdown", "back"} {
			if !found[key] {
				t.Fatalf("%s detail view missing localized %s label: %+v", locale, key, found)
			}
		}
		closed := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: item.ID}, item, testToken)
		firstSec := closed.Sections[0]
		if findButton(&firstSec, tx.showMarkdown) == nil {
			t.Fatalf("%s detail view missing localized showMarkdown label", locale)
		}
		for _, ui := range []int{1, 6} {
			sec := statusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}, tx, "published", 2)
			if !strings.Contains(sec.Items[0].Text, tx.publishedDocuments) {
				t.Fatalf("%s ui %d active filter label = %q", locale, ui, sec.Items[0].Text)
			}
			if findButton(&sec, tx.clearStatusFilter) == nil {
				t.Fatalf("%s ui %d clear filter label missing", locale, ui)
			}
			if ui >= minSegmentedUIVersion {
				seg := segmentedComponent(&sec)
				if seg == nil || len(seg.Choices) != 3 || seg.Choices[0].Title != tx.allDocuments || seg.Choices[1].Title != tx.publishedDocuments || seg.Choices[2].Title != tx.draftDocuments || seg.Value != "published" {
					t.Fatalf("%s segmented filter labels = %+v", locale, seg)
				}
			} else {
				for _, want := range []string{tx.allDocuments, tx.publishedDocuments, tx.draftDocuments} {
					if findButton(&sec, want) == nil {
						t.Fatalf("%s button filter label %q missing", locale, want)
					}
				}
			}
		}
	}
	empty := document{}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", DocumentID: "doc-1"}, empty)
		if v.Title != tx.untitledDocument {
			t.Fatalf("%s empty title = %q, want %q", locale, v.Title, tx.untitledDocument)
		}
	}
}
