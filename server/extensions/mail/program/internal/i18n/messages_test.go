package i18n

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var placeholderPattern = regexp.MustCompile(`\{[a-zA-Z0-9_]+\}`)

func TestCatalogTrilingualParityAndOversizedErrorKeys(t *testing.T) {
	langs := []Lang{En, Ja, ZhHans}
	for _, lang := range langs {
		if len(messages[lang]) == 0 {
			t.Fatalf("missing catalog for %q", lang)
		}
	}

	baseKeys := make([]string, 0, len(messages[En]))
	for k := range messages[En] {
		baseKeys = append(baseKeys, k)
	}
	slices.Sort(baseKeys)

	for _, lang := range []Lang{Ja, ZhHans} {
		if len(messages[lang]) != len(messages[En]) {
			t.Fatalf("%s key count = %d, want %d (same as en)", lang, len(messages[lang]), len(messages[En]))
		}
		for _, k := range baseKeys {
			val := strings.TrimSpace(messages[lang][k])
			if val == "" {
				t.Errorf("%s missing or empty translation for %q", lang, k)
				continue
			}
			enPh := placeholderPattern.FindAllString(messages[En][k], -1)
			langPh := placeholderPattern.FindAllString(val, -1)
			slices.Sort(enPh)
			slices.Sort(langPh)
			if !slices.Equal(enPh, langPh) {
				t.Errorf("%s key %q placeholders = %v, want %v", lang, k, langPh, enPh)
			}
		}
	}

	requiredOversized := []struct {
		key  string
		args Args
	}{
		{"mail-errors.message_too_large", Args{"limit": "50 MiB"}},
		{"mail-errors.message_too_large_sized", Args{"size": "60 MiB", "limit": "50 MiB"}},
		{"mail-errors.attachment_too_large", nil},
		{"mail-errors.response_too_large", nil},
		{"mail-errors.list_too_large", nil},
		{"mail-errors.list_incomplete", nil},
	}
	for _, tc := range requiredOversized {
		enText := T(En, tc.key, tc.args)
		zhText := T(ZhHans, tc.key, tc.args)
		jaText := T(Ja, tc.key, tc.args)
		if enText == "" || zhText == "" || jaText == "" {
			t.Fatalf("key %q rendered empty text: en=%q zh=%q ja=%q", tc.key, enText, zhText, jaText)
		}
		if zhText == enText || jaText == enText {
			t.Fatalf("key %q fell back to English: en=%q zh=%q ja=%q", tc.key, enText, zhText, jaText)
		}
	}
}

func TestCatalogRapidTrilingualKeys(t *testing.T) {
	keys := make([]string, 0, len(messages[En]))
	for k := range messages[En] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SampledFrom(keys).Draw(rt, "key")
		args := Args{}
		for _, ph := range placeholderPattern.FindAllString(messages[En][key], -1) {
			name := strings.TrimSuffix(strings.TrimPrefix(ph, "{"), "}")
			if _, ok := args[name]; !ok {
				args[name] = rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "arg_"+name)
			}
		}
		for _, lang := range []Lang{En, Ja, ZhHans} {
			got := T(lang, key, args)
			if strings.TrimSpace(got) == "" {
				rt.Fatalf("%s %q rendered empty", lang, key)
			}
			for name := range args {
				if strings.Contains(got, "{"+name+"}") {
					rt.Fatalf("%s %q left placeholder {%s} in %q", lang, key, name, got)
				}
			}
		}
	})
}
