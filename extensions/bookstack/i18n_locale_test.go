package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var japaneseAsciiSpace = regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+[0-9A-Za-z%{}]|[0-9A-Za-z%{}][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)

func TestAllLocalesDefineEveryText(t *testing.T) {
	typeOf := reflect.TypeOf(texts{})
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %q", locale)
		}
		v := reflect.ValueOf(*tx)
		for i := range typeOf.NumField() {
			field := typeOf.Field(i).Name
			if strings.TrimSpace(v.Field(i).String()) == "" {
				t.Fatalf("%s missing text field %s", locale, field)
			}
		}
	}
}

func TestJapaneseTextHasNoSpacesBetweenJapaneseAndEnglishOrNumbers(t *testing.T) {
	tx := locales["ja"]
	if tx == nil {
		t.Fatal("missing ja locale")
	}
	v := reflect.ValueOf(*tx)
	typeOf := reflect.TypeOf(*tx)
	for i := range typeOf.NumField() {
		field := typeOf.Field(i).Name
		value := v.Field(i).String()
		if loc := japaneseAsciiSpace.FindString(value); loc != "" {
			t.Fatalf("ja field %s has a space between Japanese and English or numbers: %q", field, value)
		}
	}
}

func TestStatusFilterAndMarkdownNoticesNameCurrentPage(t *testing.T) {
	phrases := map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}
	for locale, phrase := range phrases {
		tx := textsFor(locale)
		if !strings.Contains(tx.activePageFilter, phrase) {
			t.Fatalf("%s activePageFilter %q missing %q", locale, tx.activePageFilter, phrase)
		}
		if !strings.Contains(tx.noFilteredPages, phrase) {
			t.Fatalf("%s noFilteredPages %q missing %q", locale, tx.noFilteredPages, phrase)
		}
		if strings.Count(tx.activePageFilter, "%s") != 1 || strings.Count(tx.activePageFilter, "%d") != 1 {
			t.Fatalf("%s activePageFilter placeholders = %q", locale, tx.activePageFilter)
		}
		if strings.Count(tx.markdownTruncated, "%d") != 2 {
			t.Fatalf("%s markdownTruncated placeholders = %q", locale, tx.markdownTruncated)
		}
		if strings.Count(tx.pages, "%d") != 1 {
			t.Fatalf("%s pages placeholders = %q", locale, tx.pages)
		}
	}
}
