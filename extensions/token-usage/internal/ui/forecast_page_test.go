package ui

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func forecastStore(t *testing.T) *store.Store {
	t.Helper()
	s := store.Open("")
	at := func(hour int) int64 {
		return time.Date(2026, 11, 13, hour, 0, 0, 0, loc).Unix()
	}
	if _, err := s.Merge("m-a", []store.Bucket{
		{Minute: at(9), Model: "alpha", Input: 400, Requests: 1},
		{Minute: at(10), Model: "beta", Input: 300, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	return s
}

func paceLines(v *wire.View) []wire.Component {
	var out []wire.Component
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			if it.Type == wire.ComponentText && it.Style == "secondary" &&
				(strings.Contains(it.Text, "预计本期") || strings.Contains(it.Text, "this period") ||
					strings.Contains(it.Text, "期間内") || strings.Contains(it.Text, "暂不预测") ||
					strings.Contains(it.Text, "no forecast") || strings.Contains(it.Text, "予測できません")) {
				out = append(out, it)
			}
		}
	}
	return out
}

func TestBudgetPageRendersPaceForecastInSupportedLocales(t *testing.T) {
	bf := budget.Open("")
	for _, b := range []budget.Budget{
		{Span: budget.Daily, Limit: 2000},
		{Span: budget.Weekly, Model: "alpha", Limit: 500},
		{Span: budget.Daily, Model: "beta", Limit: 300},
		{Span: budget.Weekly, Model: "beta", Limit: 5000},
	} {
		if err := bf.Set(b); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, loc)
	a := New(forecastStore(t), bf, hub.New("", "", nil), func() time.Time { return now }, func() *time.Location { return loc })

	wantZh := []string{
		"按当前速度预计本期约 1.4K（在预算内）",
		"按当前速度预计本期约 623，约 11月14日 15:00 用完",
		"按当前速度预计本期约 467（在预算内）",
	}
	wantEn := []string{
		"At this pace, projected 1.4K this period (within budget)",
		"At this pace, projected 623 this period; runs out around Nov 14 15:00",
		"At this pace, projected 467 this period (within budget)",
	}
	wantJa := []string{
		"現在のペースでは期間内に約 1.4K（予算内）",
		"現在のペースでは期間内に約 623、11月14日 15:00 ごろに予算を使い切ります",
		"現在のペースでは期間内に約 467（予算内）",
	}
	for _, locale := range []string{"zh-Hans", "zh-CN", "en", "en-US", "ja", "ja-JP"} {
		t.Run(locale, func(t *testing.T) {
			v := renderLocale(t, a, locale, `{"tab":"budget"}`)
			text := flatten(v)
			wants := wantZh
			switch {
			case isEnglish(locale):
				wants = wantEn
			case isJapanese(locale):
				wants = wantJa
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("locale %s missing %q in:\n%s", locale, want, text)
				}
			}
			if isEnglish(locale) && containsHan(text) {
				t.Errorf("locale %s has Chinese characters:\n%s", locale, text)
			}
			if isJapanese(locale) && (strings.Contains(text, "按当前速度") || strings.Contains(text, "预计本期") ||
				strings.Contains(text, "周期刚开始")) {
				t.Errorf("locale %s fell back to Chinese forecast copy:\n%s", locale, text)
			}
			// The exceeded beta daily budget (300 / 300) has no pace line; the other three do.
			lines := paceLines(v)
			if len(lines) != 3 {
				t.Fatalf("locale %s pace lines = %d, want 3:\n%s", locale, len(lines), text)
			}
			for _, line := range lines {
				if utf8.RuneCountInString(line.Text) > 120 {
					t.Errorf("locale %s pace line too long (%d runes) for a narrow phone: %q", locale, utf8.RuneCountInString(line.Text), line.Text)
				}
			}
			// The exceeded beta daily budget (300 / 300) keeps only its progress row and delete button.
			items := v.Sections[0].Items
			exceededAt := -1
			for i, it := range items {
				if it.Type == wire.ComponentProgress && strings.Contains(it.Label, "beta") && strings.Contains(it.Detail, "300 / 300") {
					exceededAt = i
					break
				}
			}
			if exceededAt < 0 {
				t.Fatalf("locale %s missing the exceeded beta progress row", locale)
			}
			if exceededAt+1 >= len(items) || items[exceededAt+1].Type != wire.ComponentButton {
				t.Errorf("locale %s exceeded row is followed by %+v, want the delete button only", locale, items[min(exceededAt+1, len(items)-1)])
			}
		})
	}
}

func TestBudgetPageShowsInsufficientDataHintBeforeObservationWindow(t *testing.T) {
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Daily, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 13, 0, 10, 0, 0, loc)
	a := New(forecastStore(t), bf, hub.New("", "", nil), func() time.Time { return now }, func() *time.Location { return loc })

	for _, tc := range []struct {
		locale string
		want   string
	}{
		{"zh-Hans", "周期刚开始，暂不预测"},
		{"en", "Period just started; no forecast yet"},
		{"ja", "期間が始まったばかりのため、まだ予測できません"},
		{"ja-JP", "期間が始まったばかりのため、まだ予測できません"},
	} {
		v := renderLocale(t, a, tc.locale, `{"tab":"budget"}`)
		text := flatten(v)
		if !strings.Contains(text, tc.want) {
			t.Errorf("locale %s missing cold-start hint %q in:\n%s", tc.locale, tc.want, text)
		}
		if strings.Contains(text, "按当前速度") || strings.Contains(text, "At this pace") || strings.Contains(text, "現在のペース") {
			t.Errorf("locale %s showed a projection before the observation window:\n%s", tc.locale, text)
		}
		lines := paceLines(v)
		if len(lines) != 1 {
			t.Errorf("locale %s pace lines = %d, want 1", tc.locale, len(lines))
		}
	}
}

func TestBudgetPageExceededBudgetDoesNotRepeatForecast(t *testing.T) {
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Daily, Limit: 500}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, loc)
	a := New(forecastStore(t), bf, hub.New("", "", nil), func() time.Time { return now }, func() *time.Location { return loc })

	for _, locale := range []string{"zh-Hans", "en", "ja", "ja-JP"} {
		v := renderLocale(t, a, locale, `{"tab":"budget"}`)
		text := flatten(v)
		if len(paceLines(v)) != 0 {
			t.Errorf("locale %s exceeded budget showed a forecast line:\n%s", locale, text)
		}
		if strings.Contains(text, "按当前速度") || strings.Contains(text, "At this pace") ||
			strings.Contains(text, "現在のペース") || strings.Contains(text, "周期刚开始") ||
			strings.Contains(text, "Period just started") || strings.Contains(text, "期間が始まったばかり") {
			t.Errorf("locale %s exceeded budget repeated pace text:\n%s", locale, text)
		}
		if !strings.Contains(text, "700 / 500") {
			t.Errorf("locale %s exceeded budget lost its existing progress detail:\n%s", locale, text)
		}
	}
}

func TestBudgetPageDailyAtRiskShowsClockTime(t *testing.T) {
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Daily, Model: "alpha", Limit: 500}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, loc)
	a := New(forecastStore(t), bf, hub.New("", "", nil), func() time.Time { return now }, func() *time.Location { return loc })
	for _, tc := range []struct {
		locale string
		want   string
	}{
		{"zh-Hans", "按当前速度预计本期约 800，约 15:00 用完"},
		{"en", "At this pace, projected 800 this period; runs out around 15:00"},
		{"ja", "現在のペースでは期間内に約 800、15:00 ごろに予算を使い切ります"},
		{"ja-JP", "現在のペースでは期間内に約 800、15:00 ごろに予算を使い切ります"},
	} {
		v := renderLocale(t, a, tc.locale, `{"tab":"budget"}`)
		text := flatten(v)
		if !strings.Contains(text, tc.want) {
			t.Errorf("locale %s missing daily at-risk line %q in:\n%s", tc.locale, tc.want, text)
		}
		if strings.Contains(text, "11月13日") || strings.Contains(text, "Nov 13") {
			t.Errorf("locale %s daily line should show only the clock time:\n%s", tc.locale, text)
		}
	}
}

func TestJapaneseLocaleSelection(t *testing.T) {
	for _, locale := range []string{"ja", "ja-JP", "ja_JP", "JA-jp", " ja "} {
		if !isJapanese(locale) {
			t.Errorf("isJapanese(%q) = false, want true", locale)
		}
		if textsFor(locale) != jaTexts {
			t.Errorf("textsFor(%q) != jaTexts", locale)
		}
	}
	for _, locale := range []string{"", "zh-Hans", "zh-CN", "en", "en-US", "jv", "japanese", "ja2"} {
		if isJapanese(locale) {
			t.Errorf("isJapanese(%q) = true, want false", locale)
		}
		if textsFor(locale) == jaTexts {
			t.Errorf("textsFor(%q) unexpectedly selected jaTexts", locale)
		}
	}
	if jaTexts.paceAtRiskFmt == zhTexts.paceAtRiskFmt || jaTexts.paceAtRiskFmt == enTexts.paceAtRiskFmt ||
		jaTexts.paceOnTrackFmt == zhTexts.paceOnTrackFmt || jaTexts.paceOnTrackFmt == enTexts.paceOnTrackFmt ||
		jaTexts.paceInsufficient == zhTexts.paceInsufficient || jaTexts.paceInsufficient == enTexts.paceInsufficient {
		t.Fatal("jaTexts forecast copy is not translated")
	}
	if jaTexts.paceTimeFmt == "" || jaTexts.paceWeekTimeFmt == "" {
		t.Fatal("jaTexts forecast time layouts are empty")
	}
}

func TestBudgetPageForecastSurvivesManyBudgetsWithinViewLimit(t *testing.T) {
	bf := budget.Open("")
	for i := 0; i < 120; i++ {
		if err := bf.Set(budget.Budget{Span: budget.Daily, Model: "model-" + string(rune('a'+i%26)) + "-" + strconv.Itoa(i), Limit: 1000 + int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, loc)
	a := New(forecastStore(t), bf, hub.New("", "", nil), func() time.Time { return now }, func() *time.Location { return loc })
	v := renderLocale(t, a, "en", `{"tab":"budget"}`)
	text := flatten(v)
	if !strings.Contains(text, "Showing the first 98 of 120 budgets.") {
		t.Errorf("truncation notice missing:\n%s", text)
	}
	if lines := paceLines(v); len(lines) != 98 {
		t.Errorf("forecast lines with 120 budgets = %d, want 98 (one per shown budget)", len(lines))
	}
}
