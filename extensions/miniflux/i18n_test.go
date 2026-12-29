package main

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// jaLatinSpace matches a Japanese character separated by spaces from an ASCII
// letter, digit or format verb, in either order. docs/protocol/i18n.md forbids
// such spaces in Japanese copy.
var jaLatinSpace = regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t　]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t　]+[\p{Hiragana}\p{Katakana}\p{Han}]`)

func TestJapaneseStringsAvoidLatinAndNumberSpacing(t *testing.T) {
	for _, sample := range []string{"Miniflux リーディング", "%d 件の記事", "記事 3", "3 件", "設定　API"} {
		if !jaLatinSpace.MatchString(sample) {
			t.Fatalf("spacing regex does not catch %q", sample)
		}
	}
	for _, sample := range []string{"Minifluxリーディング", "%d件の記事", "設定 › 拡張機能", "OPML 2.0エクスポート"} {
		if jaLatinSpace.MatchString(sample) {
			t.Fatalf("spacing regex falsely rejects %q", sample)
		}
	}
	txt := textsFor("ja")
	v := reflect.ValueOf(*txt)
	typ := v.Type()
	scanned := 0
	for i := 0; i < v.NumField(); i++ {
		value := v.Field(i).String()
		if value == "" {
			t.Fatalf("empty ja string in field %s", typ.Field(i).Name)
		}
		scanned++
		if jaLatinSpace.MatchString(value) {
			t.Fatalf("ja field %s violates spacing rule: %q", typ.Field(i).Name, value)
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no ja strings")
	}
}

func TestLocalesCompleteAndPlaceholdersMatch(t *testing.T) {
	verbs := regexp.MustCompile(`%[a-z]`)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		txt := locales[locale]
		if txt == nil {
			t.Fatalf("missing locale %s", locale)
		}
		v := reflect.ValueOf(*txt)
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if strings.TrimSpace(v.Field(i).String()) == "" {
				t.Fatalf("%s field %s is empty", locale, typ.Field(i).Name)
			}
		}
		if textsFor(locale) != txt {
			t.Fatalf("textsFor(%s) did not return its locale", locale)
		}
	}
	en := reflect.ValueOf(*locales["en"])
	typ := en.Type()
	for i := 0; i < en.NumField(); i++ {
		name := typ.Field(i).Name
		want := verbs.FindAllString(en.Field(i).String(), -1)
		sort.Strings(want)
		for _, locale := range []string{"zh-Hans", "ja"} {
			got := verbs.FindAllString(reflect.ValueOf(*locales[locale]).Field(i).String(), -1)
			sort.Strings(got)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s field %s placeholders = %v, en has %v", locale, name, got, want)
			}
		}
	}
	if textsFor("zh-Hans") != locales["zh-Hans"] || textsFor("ja-JP") != locales["ja"] || textsFor("fr") != locales["en"] {
		t.Fatal("locale fallback resolution changed")
	}
}
