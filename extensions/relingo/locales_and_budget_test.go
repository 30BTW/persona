package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func textFields(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		field := v.Type().Field(i)
		out[field.Name] = v.Field(i).String()
	}
	return out
}

func TestNewTextsCompleteAndConsistent(t *testing.T) {
	formats := map[string]struct {
		placeholder string
		count       int
	}{
		"matchingCount": {"%d", 2},
		"vocabShown":    {"%d", 1},
		"times":         {"%d", 1},
		"savedCount":    {"%d", 1},
		"failed":        {"%s", 1},
	}
	base := textFields(locales["zh-Hans"])
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		fields := textFields(tx)
		if len(fields) != len(base) {
			t.Fatalf("%s field count = %d, want %d", locale, len(fields), len(base))
		}
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if spec, ok := formats[name]; ok {
				if got := strings.Count(value, spec.placeholder); got != spec.count {
					t.Fatalf("%s.%s has %d %s, want %d: %q", locale, name, got, spec.placeholder, spec.count, value)
				}
			} else if strings.Contains(value, "%") {
				t.Fatalf("%s.%s has an unexpected placeholder: %q", locale, name, value)
			}
		}
		for _, name := range []string{"filterAll", "filterLearning", "filterMastered", "modeTranslation", "modeVocabulary"} {
			if n := utf8.RuneCountInString(fields[name]); n > 12 {
				t.Fatalf("%s.%s is %d runes, want <= 12", locale, name, n)
			}
		}
		if locale == "en" {
			for name, value := range fields {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("en.%s contains Han rune %q: %q", name, r, value)
					}
				}
			}
		}
		if locale == "ja" {
			spaced := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9]|[A-Za-z0-9][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
			for name, value := range fields {
				if match := spaced.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
			}
		}
	}

	manifestRaw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Description, Version string }
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Description, "8000") || !strings.Contains(m.Description, "CSV") {
		t.Fatalf("manifest description not synced: %q", m.Description)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"8000", "CSV", "mastered"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README not synced: missing %q", want)
		}
	}
}

func TestLocalesRenderVocabularyAndCustomFeatures(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		t.Run(locale, func(t *testing.T) {
			a := testApp(t, &staticTranslator{text: "translated"})
			a.store.save("lantern", "a light")
			a.store.save("compass", "a direction tool")
			a.store.setMastered("lantern", true)
			a.store.setMode(modeVocabulary)
			if !a.store.setCustomText("The resilient merchant carried a lantern to the harbor.") {
				t.Fatal("setCustomText failed")
			}
			tx := textsFor(locale)
			v, err := a.render(context.Background(), uiReq("", locale, 6, nil, pageState{Word: "compass", Filter: filterAll, ShowCSV: true}))
			if err != nil {
				t.Fatal(err)
			}
			checkView(t, v)
			text := viewText(v)
			for _, want := range []string{
				tx.customTitle, tx.customSubmit, tx.customActive, tx.customRestore,
				tx.filterAll, tx.filterLearning, tx.filterMastered,
				tx.statusLearning, tx.statusMastered, tx.markMastered, tx.removeWord,
				tx.hideCSV, tx.csvHint,
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s view missing %q:\n%s", locale, want, text)
				}
			}
			customField := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentField && c.Name == "custom_text" })
			if customField == nil || customField.Label != tx.customLabel || customField.Placeholder != tx.customPlaceholder {
				t.Fatalf("%s custom field: %+v", locale, customField)
			}
			searchField := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentField && c.Name == "vocab_q" })
			if searchField == nil || searchField.Label != tx.searchLabel || searchField.Placeholder != tx.searchPlaceholder {
				t.Fatalf("%s search field: %+v", locale, searchField)
			}
			searchButton := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == tx.searchButton })
			if searchButton == nil {
				t.Fatalf("%s search button missing", locale)
			}
			code := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			if code == nil || code.Language != "csv" {
				t.Fatalf("%s csv code: %+v", locale, code)
			}
			if locale == "en" {
				for _, r := range string(mustJSON(t, v)) {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("en view contains Han rune %q", r)
					}
				}
			}

			res := doAction(t, a, "set-custom", locale, 6, map[string]string{"custom_text": "   "}, pageState{})
			if !strings.Contains(viewText(res.View), tx.noticeCustomEmpty) {
				t.Fatalf("%s empty notice:\n%s", locale, viewText(res.View))
			}
			res = doAction(t, a, "set-custom", locale, 6, map[string]string{"custom_text": strings.Repeat("a", maxCustomTextRunes+1)}, pageState{})
			if !strings.Contains(viewText(res.View), tx.noticeCustomTooLong) {
				t.Fatalf("%s too-long notice:\n%s", locale, viewText(res.View))
			}
		})
	}
}

func candidateLemmas(t *testing.T, n int) []string {
	t.Helper()
	var keys []string
	for k := range lexicon.lemmas {
		if _, _, ok := lexicon.lookup(k, false); !ok {
			continue
		}
		if stopwords[k] || devwords[k] || !surfaceOK(k) || len(k) < 4 || len(k) > 8 {
			continue
		}
		plainLetters := true
		for _, r := range k {
			if r < 'a' || r > 'z' {
				plainLetters = false
				break
			}
		}
		if !plainLetters {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) < n {
		t.Fatalf("lexicon has %d candidate lemmas, want %d", len(keys), n)
	}
	return keys[:n]
}

func TestWorstLoadViewBudget(t *testing.T) {
	words := make(map[string]savedWord, maxSavedWords)
	for i := range maxSavedWords {
		lemma := fmt.Sprintf("a%c%c%c", 'a'+i/26/26%26, 'a'+i/26%26, 'a'+i%26)
		words[lemma] = savedWord{
			Lemma: lemma, Gloss: "g", At: "2026-01-01T00:00:00Z", Mastered: i%2 == 0,
		}
	}
	if len(words) != maxSavedWords {
		t.Fatalf("fixture words = %d", len(words))
	}
	lemmas := candidateLemmas(t, maxViewHits)
	var lines []string
	for i := 0; i < len(lemmas); i += 10 {
		lines = append(lines, strings.Join(lemmas[i:i+10], " "))
	}
	for len(lines) < maxCustomParas {
		lines = append(lines, strings.Repeat("x", 200))
	}
	customText := strings.Join(lines, "\n")
	if n := utf8.RuneCountInString(customText); n > maxCustomTextRunes {
		t.Fatalf("custom fixture has %d runes, want <= %d", n, maxCustomTextRunes)
	}
	if paras, cut := customParagraphs(customText); cut || len(paras) != maxCustomParas {
		t.Fatalf("custom fixture paragraphs = %d cut=%v, want %d", len(paras), cut, maxCustomParas)
	}

	dir := t.TempDir()
	raw, err := json.Marshal(readingState{Mode: modeVocabulary, Words: words, CustomText: customText})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	a := newApp(t.Logf)
	a.tr = &staticTranslator{text: "translated"}
	a.store = openStore(dir, t.Logf)
	if snap := a.store.snapshot(); len(snap.Words) != maxSavedWords || utf8.RuneCountInString(snap.CustomText) != utf8.RuneCountInString(customText) {
		t.Fatalf("fixture did not load fully: words %d custom %d", len(snap.Words), utf8.RuneCountInString(snap.CustomText))
	}
	firstLemma := "aaaa"
	if _, ok := words[firstLemma]; !ok {
		t.Fatalf("first lemma %q missing", firstLemma)
	}

	worst := 0
	worstByMode := map[string]int{}
	for _, mode := range []string{modeTranslation, modeVocabulary} {
		a.store.setMode(mode)
		if a.store.snapshot().Mode != mode {
			t.Fatalf("setMode(%s) failed", mode)
		}
		for _, locale := range []string{"zh-Hans", "en", "ja"} {
			for _, version := range []int{1, 6} {
				v, err := a.render(context.Background(), uiReq("", locale, version, nil, pageState{
					Word: firstLemma, Filter: filterLearning, Query: "a", ShowCSV: true,
				}))
				if err != nil {
					t.Fatalf("%s %s v%d: %v", mode, locale, version, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s %s v%d: CheckView: %v", mode, locale, version, err)
				}
				checkView(t, v)
				n := countComponents(v)
				if n > worst {
					worst = n
				}
				if n > worstByMode[mode] {
					worstByMode[mode] = n
				}
				if n > 300 {
					t.Fatalf("%s %s v%d: %d components, want <= 300", mode, locale, version, n)
				}
				if version >= minCodeUIVersion {
					code := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
					if code == nil || code.Language != "csv" || !strings.HasPrefix(code.Text, "lemma,gloss,status,saved_at\r\n") {
						t.Fatalf("%s %s v%d: csv code missing or malformed", mode, locale, version)
					}
					if len(code.Text) > maxCSVBytes {
						t.Fatalf("%s %s v%d: csv is %d bytes, want <= %d", mode, locale, version, len(code.Text), maxCSVBytes)
					}
				} else {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
						t.Fatalf("%s %s v%d: old UI got a code component", mode, locale, version)
					}
					csvText := findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
					})
					if csvText == nil || !strings.HasPrefix(csvText.Text, "lemma,gloss,status,saved_at\r\n") {
						t.Fatalf("%s %s v%d: csv text fallback missing or malformed", mode, locale, version)
					}
					if len(csvText.Text) > maxCSVBytes {
						t.Fatalf("%s %s v%d: csv text is %d bytes, want <= %d", mode, locale, version, len(csvText.Text), maxCSVBytes)
					}
				}
				if findComponent(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "remove:"+firstLemma
				}) == nil {
					t.Fatalf("%s %s v%d: word detail not expanded", mode, locale, version)
				}
				if rows := savedRowTitles(v); len(rows) != maxViewSaved {
					t.Fatalf("%s %s v%d: saved rows = %d, want %d", mode, locale, version, len(rows), maxViewSaved)
				}
				if mode == modeVocabulary {
					hits := 0
					for _, s := range v.Sections {
						for _, c := range s.Items {
							if c.Type == wire.ComponentRow && c.Action != nil && strings.HasPrefix(c.Action.ID, "word:") {
								hits++
							}
						}
					}
					if hits != maxViewHits {
						t.Fatalf("%s %s v%d: hit rows = %d, want %d", mode, locale, version, hits, maxViewHits)
					}
				}
			}
		}
	}
	if worst > 300 {
		t.Fatalf("worst component count = %d, want <= 300", worst)
	}
	if worstByMode[modeTranslation] < 200 || worstByMode[modeVocabulary] < 260 {
		t.Fatalf("worst component counts = %v, expected the full 40-paragraph worst load to render", worstByMode)
	}
	if worstByMode[modeTranslation] > 300 || worstByMode[modeVocabulary] > 300 {
		t.Fatalf("worst component counts = %v, want each <= 300", worstByMode)
	}
	t.Logf("worst component counts: translation %d, vocabulary %d", worstByMode[modeTranslation], worstByMode[modeVocabulary])
}
