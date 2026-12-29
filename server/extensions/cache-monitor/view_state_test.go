package cachemonitor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func viewFixtureSnapshot() *wire.MachineUsageSnapshot {
	gap := int64(60_000)
	return &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 60_000, GapMs: &gap, Input: coldInput, CacheRead: 0},
		{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 120_000, Input: 100, CacheRead: 900},
	}}
}

func TestViewStateActionMatrix(t *testing.T) {
	words := labels(messages["en"])
	snapshot := viewFixtureSnapshot()
	oldOnly := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 7_200_000, Input: 100, CacheRead: 900},
	}}
	cases := []struct {
		name         string
		params       wire.UIParams
		data         *wire.MachineUsageSnapshot
		problem      string
		wantState    string
		wantTitle    string
		wantTabs     string
		wantBack     bool
		wantText     string
		wantLinkPush string
	}{
		{
			name:         "first page render",
			params:       wire.UIParams{Contribution: PageID, Locale: "en"},
			data:         snapshot,
			wantState:    "24h",
			wantTitle:    words["name"],
			wantTabs:     "24h",
			wantLinkPush: "24h:detail",
		},
		{
			name:         "one hour state",
			params:       wire.UIParams{Contribution: PageID, Locale: "en", State: "1h"},
			data:         snapshot,
			wantState:    "1h",
			wantTitle:    words["name"],
			wantTabs:     "1h",
			wantLinkPush: "1h:detail",
		},
		{
			name:         "seven day state",
			params:       wire.UIParams{Contribution: PageID, Locale: "en", State: "7d"},
			data:         snapshot,
			wantState:    "7d",
			wantTitle:    words["name"],
			wantTabs:     "7d",
			wantLinkPush: "7d:detail",
		},
		{
			name:      "unknown state falls back to 24h",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "bogus"},
			data:      snapshot,
			wantState: "24h",
			wantTitle: words["name"],
			wantTabs:  "24h",
		},
		{
			name:      "detail state",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"},
			data:      snapshot,
			wantState: "24h:detail",
			wantTitle: words["details"],
			wantTabs:  "24h",
			wantBack:  true,
		},
		{
			name:      "back action clears detail and keeps window",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail", Action: "back"},
			data:      snapshot,
			wantState: "7d",
			wantTitle: words["name"],
			wantTabs:  "7d",
		},
		{
			name:      "window action keeps detail",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail", Action: "window", Values: map[string]string{"window": "1h"}},
			data:      snapshot,
			wantState: "1h:detail",
			wantTitle: words["details"],
			wantTabs:  "1h",
			wantBack:  true,
		},
		{
			name:         "window action from page",
			params:       wire.UIParams{Contribution: PageID, Locale: "en", State: "24h", Action: "window", Values: map[string]string{"window": "7d"}},
			data:         snapshot,
			wantState:    "7d",
			wantTitle:    words["name"],
			wantTabs:     "7d",
			wantLinkPush: "7d:detail",
		},
		{
			name:      "window action with nil values",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "24h", Action: "window"},
			data:      snapshot,
			wantState: "24h",
			wantTitle: words["name"],
			wantTabs:  "24h",
		},
		{
			name:      "window action with unknown window",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "24h", Action: "window", Values: map[string]string{"window": "bogus"}},
			data:      snapshot,
			wantState: "24h",
			wantTitle: words["name"],
			wantTabs:  "24h",
		},
		{
			name:      "detail action enters detail",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "24h", Action: "detail"},
			data:      snapshot,
			wantState: "24h:detail",
			wantTitle: words["details"],
			wantTabs:  "24h",
			wantBack:  true,
		},
		{
			name:      "overview card ignores detail state",
			params:    wire.UIParams{Contribution: OverviewID, Locale: "en", State: "7d:detail"},
			data:      snapshot,
			wantState: "24h",
			wantTitle: words["overview"],
		},
		{
			name:      "overview card ignores window action",
			params:    wire.UIParams{Contribution: OverviewID, Locale: "en", Action: "window", Values: map[string]string{"window": "7d"}},
			data:      snapshot,
			wantState: "24h",
			wantTitle: words["overview"],
		},
		{
			name:      "overview card unavailable keeps title",
			params:    wire.UIParams{Contribution: OverviewID, Locale: "en"},
			data:      nil,
			problem:   "unavailable",
			wantState: "24h",
			wantTitle: words["overview"],
			wantText:  words["unavailable"],
		},
		{
			name:      "detail unavailable keeps back",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail"},
			data:      nil,
			problem:   "review_access",
			wantState: "7d:detail",
			wantTitle: words["details"],
			wantTabs:  "7d",
			wantBack:  true,
			wantText:  words["review_access"],
		},
		{
			name:      "unknown problem falls back to unavailable",
			params:    wire.UIParams{Contribution: PageID, Locale: "en"},
			data:      nil,
			problem:   "not_a_key",
			wantState: "24h",
			wantTitle: words["name"],
			wantTabs:  "24h",
			wantText:  words["unavailable"],
		},
		{
			name:      "empty window detail keeps back",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "7d:detail", Action: "window", Values: map[string]string{"window": "1h"}},
			data:      oldOnly,
			wantState: "1h:detail",
			wantTitle: words["details"],
			wantTabs:  "1h",
			wantBack:  true,
			wantText:  words["empty"],
		},
		{
			name:      "empty window page",
			params:    wire.UIParams{Contribution: PageID, Locale: "en", State: "1h"},
			data:      oldOnly,
			wantState: "1h",
			wantTitle: words["name"],
			wantTabs:  "1h",
			wantText:  words["empty"],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := view(tc.params, tc.data, tc.problem)
			raw := mustCheckView(t, v)
			if v.State != tc.wantState || v.Title != tc.wantTitle {
				t.Fatalf("state/title = (%q, %q), want (%q, %q)", v.State, v.Title, tc.wantState, tc.wantTitle)
			}
			if tc.wantTabs == "" {
				if v.Tabs != nil {
					t.Fatalf("tabs = %+v, want nil", v.Tabs)
				}
			} else {
				if v.Tabs == nil || v.Tabs.Value != tc.wantTabs || v.Tabs.Name != "window" || !v.Tabs.Action.Submit || len(v.Tabs.Items) != len(windows) {
					t.Fatalf("tabs = %+v, want value %q", v.Tabs, tc.wantTabs)
				}
			}
			if gotBack := hasAction(v, "back"); gotBack != tc.wantBack {
				t.Fatalf("back action = %v, want %v", gotBack, tc.wantBack)
			}
			if tc.wantText != "" && v.Sections[0].Items[0].Text != tc.wantText {
				t.Fatalf("first text = %q, want %q", v.Sections[0].Items[0].Text, tc.wantText)
			}
			if tc.wantLinkPush != "" {
				if v.Sections[0].Link == nil || v.Sections[0].Link.Action.Push == nil || v.Sections[0].Link.Action.Push.State != tc.wantLinkPush {
					t.Fatalf("link = %+v, want push %q", v.Sections[0].Link, tc.wantLinkPush)
				}
			}
			if tc.params.Contribution == OverviewID && v.Sections[0].Link != nil {
				t.Fatalf("overview card unexpectedly has a link: %+v", v.Sections[0].Link)
			}
			if len(raw) == 0 {
				t.Fatal("empty JSON")
			}
		})
	}
}

func TestViewTruncatedFooter(t *testing.T) {
	words := labels(messages["en"])
	truncated := viewFixtureSnapshot()
	truncated.Truncated = true
	for _, params := range []wire.UIParams{
		{Contribution: PageID, Locale: "en"},
		{Contribution: PageID, Locale: "en", State: "24h:detail"},
		{Contribution: OverviewID, Locale: "en"},
	} {
		v := view(params, truncated, "")
		mustCheckView(t, v)
		if v.Sections[0].Footer != words["truncated"] {
			t.Fatalf("%+v: footer = %q, want truncated", params, v.Sections[0].Footer)
		}
	}
	emptyTruncated := &wire.MachineUsageSnapshot{Truncated: true}
	for _, params := range []wire.UIParams{
		{Contribution: PageID, Locale: "en"},
		{Contribution: PageID, Locale: "en", State: "24h:detail"},
		{Contribution: OverviewID, Locale: "en"},
	} {
		v := view(params, emptyTruncated, "")
		mustCheckView(t, v)
		if v.Sections[0].Footer != words["truncated"] {
			t.Fatalf("empty %+v: footer = %q, want truncated", params, v.Sections[0].Footer)
		}
	}
}

func TestViewIgnoresTimezone(t *testing.T) {
	snapshot := viewFixtureSnapshot()
	zones := []string{"", "UTC", "America/New_York", "Europe/London", "Asia/Shanghai", ":Asia/Tokyo", "Not/AZone", "Etc/GMT+12"}
	baseParams := []wire.UIParams{
		{Contribution: PageID, Locale: "en"},
		{Contribution: PageID, Locale: "zh-Hans", State: "7d:detail"},
		{Contribution: OverviewID, Locale: "ja"},
	}
	rendered := 0
	for _, base := range baseParams {
		var want []byte
		for _, zone := range zones {
			params := base
			params.TZ = zone
			v := view(params, snapshot, "")
			raw := mustCheckView(t, v)
			if want == nil {
				want = raw
			} else if !bytes.Equal(raw, want) {
				t.Fatalf("timezone %q changed the view for %+v", zone, base)
			}
			if strings.Contains(string(raw), zone) && zone != "" {
				t.Fatalf("timezone %q leaked into the view", zone)
			}
			rendered++
		}
	}
	if rendered == 0 {
		t.Fatal("no views rendered")
	}
}

func TestViewLocaleResolution(t *testing.T) {
	cases := []struct {
		locale string
		lang   string
	}{
		{"en", "en"},
		{"en-US", "en"},
		{"EN_us", "en"},
		{"en-US,zh;q=0.9", "en"},
		{"en;q=0.9", "en"},
		{"zh", "zh-Hans"},
		{"zh-CN", "zh-Hans"},
		{"zh_CN", "zh-Hans"},
		{"zh-Hans", "zh-Hans"},
		{"ZH-HANT", "zh-Hans"},
		{"zh;q=0.9,en;q=0.8", "zh-Hans"},
		{"", "zh-Hans"},
		{"*", "zh-Hans"},
		{"ja", "ja"},
		{"ja-JP", "ja"},
		{"ja_JP.UTF-8", "ja"},
		{"fr", "en"},
		{"de-DE", "en"},
	}
	snapshot := viewFixtureSnapshot()
	observed := map[string]int{}
	for _, tc := range cases {
		if got := language(tc.locale); got != tc.lang {
			t.Errorf("language(%q) = %q, want %q", tc.locale, got, tc.lang)
		}
		words := labels(messages[tc.lang])
		page := view(wire.UIParams{Contribution: PageID, Locale: tc.locale}, snapshot, "")
		mustCheckView(t, page)
		if page.Title != words["name"] || page.Tabs == nil {
			t.Fatalf("locale %q page = %+v", tc.locale, page)
		}
		empty := view(wire.UIParams{Contribution: PageID, Locale: tc.locale}, &wire.MachineUsageSnapshot{}, "")
		mustCheckView(t, empty)
		if empty.Sections[0].Items[0].Text != words["empty"] {
			t.Fatalf("locale %q empty text = %q", tc.locale, empty.Sections[0].Items[0].Text)
		}
		observed[tc.lang]++
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if observed[lang] == 0 {
			t.Fatalf("locale %q never rendered", lang)
		}
	}
}

func TestViewPercentAndRatioFormatting(t *testing.T) {
	cases := []struct {
		m    metrics
		want string
	}{
		{metrics{}, "\u2014"},
		{metrics{input: u128FromInt64(-1)}, "\u2014"},
		{metrics{write: u128FromInt64(math.MinInt64)}, "\u2014"},
		{metrics{input: u128FromInt64(10)}, "0.0%"},
		{metrics{read: u128FromInt64(10)}, "100.0%"},
		{metrics{input: u128FromInt64(2), read: u128FromInt64(1)}, "33.3%"},
		{metrics{input: u128FromInt64(1), read: u128FromInt64(2)}, "66.7%"},
		{metrics{input: u128FromInt64(math.MaxInt64)}, "0.0%"},
		{metrics{read: u128FromInt64(math.MaxInt64)}, "100.0%"},
		{metrics{input: u128FromInt64(math.MaxInt64), write: u128FromInt64(math.MaxInt64), read: u128FromInt64(math.MaxInt64)}, "33.3%"},
		{metrics{input: u128{hi: 1}, read: u128{hi: 9}}, "90.0%"},
		{metrics{input: u128{hi: math.MaxUint64, lo: math.MaxUint64}, write: u128{hi: math.MaxUint64, lo: math.MaxUint64}, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}}, "33.3%"},
	}
	for _, tc := range cases {
		if got := percent(tc.m); got != tc.want {
			t.Errorf("percent(%+v) = %q, want %q", tc.m, got, tc.want)
		}
		ratio, ok := tc.m.hit()
		if ok && (math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 || ratio > 1) {
			t.Errorf("hit(%+v) = %v out of bounds", tc.m, ratio)
		}
		prog := progress(labels(messages["en"]), "engine", tc.m)
		if ok {
			if prog.Type != wire.ComponentProgress || prog.Ratio == nil || *prog.Ratio != ratio {
				t.Errorf("progress(%+v) = %+v, want ratio %v", tc.m, prog, ratio)
			}
		} else if prog.Type != wire.ComponentMetric || prog.Value != "\u2014" {
			t.Errorf("progress(%+v) = %+v, want metric dash", tc.m, prog)
		}
	}
}

func TestViewProtocolBoundaryShapes(t *testing.T) {
	t.Run("chart caps at 120 points for 130 engines", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 130)
		for i := 0; i < 130; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: wire.MachineUsageEngine(fmt.Sprintf("eng-%03d", i)),
				Model:  "gpt-5", AgeMs: 1000, Input: 100, CacheRead: 900,
			})
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		var chart *wire.Component
		progressCount := 0
		for i := range v.Sections[1].Items {
			item := &v.Sections[1].Items[i]
			if item.Type == wire.ComponentChart {
				chart = item
			}
			if item.Type == wire.ComponentProgress {
				progressCount++
			}
		}
		if chart == nil || len(chart.Series) != 3 {
			t.Fatalf("chart = %+v, want 3 series", chart)
		}
		for i, series := range chart.Series {
			if len(series.Points) != wire.PointsMost {
				t.Fatalf("series %d has %d points, want %d", i, len(series.Points), wire.PointsMost)
			}
		}
		if progressCount != wire.PointsMost {
			t.Fatalf("engine progress items = %d, want %d", progressCount, wire.PointsMost)
		}
		if v.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("clipped page footer = %q", v.Sections[0].Footer)
		}
	})

	t.Run("eight engines split into two matrix tables", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 8)
		for i := 0; i < 8; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: wire.MachineUsageEngine(fmt.Sprintf("eng-%02d", i)),
				Model:  "gpt-5", AgeMs: 1000, Input: 100, CacheRead: 900,
			})
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		items := v.Sections[0].Items
		if len(items) != 3 {
			t.Fatalf("intervals items = %d, want 3", len(items))
		}
		if len(items[1].Columns) != 8 || len(items[2].Columns) != 2 {
			t.Fatalf("matrix columns = %d and %d, want 8 and 2", len(items[1].Columns), len(items[2].Columns))
		}
		for i, item := range items[1:] {
			if len(item.Rows) != 6 {
				t.Fatalf("matrix %d rows = %d, want 6", i, len(item.Rows))
			}
		}
	})

	t.Run("cold rows chunk at 100 rows", func(t *testing.T) {
		gap := int64(60_000)
		entries := make([]wire.MachineUsageEntry, 0, 150)
		for i := 0; i < 150; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: "codex", Model: wire.MachineUsageModel(fmt.Sprintf("cold-%03d", i)),
				AgeMs: 1000, GapMs: &gap, Input: coldInput,
			})
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		tables := v.Sections[1].Items
		if len(tables) != 2 || len(tables[0].Rows) != 100 || len(tables[1].Rows) != 50 {
			t.Fatalf("cold tables = %d, rows = %d/%d", len(tables), len(tables[0].Rows), len(tables[1].Rows))
		}
	})

	t.Run("page clips to ItemsMost exactly", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 260)
		for e := 0; e < 130; e++ {
			for m := 0; m < 2; m++ {
				entries = append(entries, wire.MachineUsageEntry{
					Engine: wire.MachineUsageEngine(fmt.Sprintf("eng-%03d", e)),
					Model:  wire.MachineUsageModel(fmt.Sprintf("mod-%d", m)),
					AgeMs:  1000, Input: 100, CacheRead: 900,
				})
			}
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		total := 0
		for _, sec := range v.Sections {
			total += len(sec.Items)
		}
		if total != wire.ItemsMost {
			t.Fatalf("clipped page items = %d, want %d", total, wire.ItemsMost)
		}
		if v.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("clipped page footer = %q", v.Sections[0].Footer)
		}
	})
}

func viewInvariants(t *testing.T, v *wire.View, raw []byte, locale string, snapshot *wire.MachineUsageSnapshot, problem string) {
	t.Helper()
	words := labels(messages[language(locale)])
	if !utf8.Valid(raw) {
		t.Fatalf("view JSON is not valid UTF-8")
	}
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatalf("CheckViewJSON: %v\n%s", err, raw)
	}
	if v == nil || len(v.Sections) == 0 {
		t.Fatal("view has no sections")
	}
	switch v.State {
	case "1h", "24h", "7d", "1h:detail", "24h:detail", "7d:detail":
	default:
		t.Fatalf("unexpected state %q", v.State)
	}
	detail := strings.HasSuffix(v.State, ":detail")
	base := strings.TrimSuffix(v.State, ":detail")
	if v.Tabs == nil {
		if v.Title != words["overview"] || v.State != "24h" {
			t.Fatalf("card title/state = %q/%q", v.Title, v.State)
		}
	} else {
		if v.Tabs.Value != base || v.Tabs.Name != "window" || !v.Tabs.Action.Submit || len(v.Tabs.Items) != len(windows) {
			t.Fatalf("tabs = %+v, want value %q", v.Tabs, base)
		}
		if !detail && v.Title != words["name"] {
			t.Fatalf("page title = %q, want %q", v.Title, words["name"])
		}
	}
	if detail {
		if v.Title != words["details"] || !hasAction(v, "back") {
			t.Fatalf("detail view title/back = %q/%v", v.Title, hasAction(v, "back"))
		}
	}
	if snapshot == nil {
		want := words[problem]
		if want == "" {
			want = words["unavailable"]
		}
		if v.Sections[0].Items[0].Text != want {
			t.Fatalf("problem text = %q, want %q", v.Sections[0].Items[0].Text, want)
		}
	} else if snapshot.Truncated && v.Sections[0].Footer != words["truncated"] {
		t.Fatalf("truncated snapshot footer = %q, want truncated", v.Sections[0].Footer)
	}
	if v.Sections[0].Footer != "" && v.Sections[0].Footer != words["truncated"] {
		t.Fatalf("unexpected first section footer %q", v.Sections[0].Footer)
	}
	for i := 1; i < len(v.Sections); i++ {
		if footer := v.Sections[i].Footer; footer != "" && footer != words["cold_definition"] {
			t.Fatalf("unexpected section %d footer %q", i, footer)
		}
	}
	total := 0
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			total++
			switch item.Type {
			case wire.ComponentTable:
				if len(item.Columns) < 1 || len(item.Columns) > 8 || len(item.Rows) > 100 {
					t.Fatalf("table shape columns=%d rows=%d", len(item.Columns), len(item.Rows))
				}
				for _, col := range item.Columns {
					if col.Title == "" || utf8.RuneCountInString(col.Title) > 200 {
						t.Fatalf("table column title %q", col.Title)
					}
				}
				for _, row := range item.Rows {
					if len(row) != len(item.Columns) {
						t.Fatalf("table row has %d cells for %d columns", len(row), len(item.Columns))
					}
					for _, cell := range row {
						if utf8.RuneCountInString(cell) > wire.StringMost {
							t.Fatalf("table cell too long: %d runes", utf8.RuneCountInString(cell))
						}
					}
				}
			case wire.ComponentChart:
				if len(item.Series) < 1 || len(item.Series) > 4 {
					t.Fatalf("chart has %d series", len(item.Series))
				}
				first := item.Series[0].Points
				if len(first) < 1 || len(first) > wire.PointsMost {
					t.Fatalf("chart has %d points", len(first))
				}
				for _, series := range item.Series {
					if len(series.Points) != len(first) {
						t.Fatalf("chart series length mismatch")
					}
					for i, pt := range series.Points {
						if pt.Label != first[i].Label || utf8.RuneCountInString(pt.Label) > 40 || utf8.RuneCountInString(pt.Display) > 40 {
							t.Fatalf("chart point label/display invalid: %+v", pt)
						}
						if math.IsNaN(pt.Value) || math.IsInf(pt.Value, 0) {
							t.Fatalf("chart point value is not finite: %v", pt.Value)
						}
					}
				}
			case wire.ComponentProgress:
				if item.Label == "" || item.Ratio == nil || math.IsNaN(*item.Ratio) || *item.Ratio < 0 || *item.Ratio > 1 {
					t.Fatalf("progress component invalid: %+v", item)
				}
			case wire.ComponentMetric:
				if item.Label == "" || item.Value == "" {
					t.Fatalf("metric component invalid: %+v", item)
				}
			case wire.ComponentText:
				if item.Text == "" {
					t.Fatal("empty text component")
				}
			case wire.ComponentButton:
				if item.Title == "" || item.Action == nil {
					t.Fatalf("button component invalid: %+v", item)
				}
			case wire.ComponentRow:
				if item.Title == "" || item.Badge == nil || item.Badge.Text == "" {
					t.Fatalf("row component invalid: %+v", item)
				}
			}
		}
	}
	if total > wire.ItemsMost {
		t.Fatalf("view has %d items, over %d", total, wire.ItemsMost)
	}
	if snapshot != nil && !detail {
		idx := slices.IndexFunc(windows[:], func(w window) bool { return w.id == base })
		if idx < 0 {
			t.Fatalf("unknown window %q", base)
		}
		s := aggregate(snapshot.Entries, windows[idx].size)
		if s.total.steps == 0 {
			if v.Sections[0].Items[0].Text != words["empty"] {
				t.Fatalf("empty snapshot text = %q", v.Sections[0].Items[0].Text)
			}
		} else if v.Sections[0].Items[0].Type != wire.ComponentMetric || v.Sections[0].Items[0].Value != percent(s.total) {
			t.Fatalf("summary metric = %+v, want %q", v.Sections[0].Items[0], percent(s.total))
		}
	}
}

func TestViewSeededProperty(t *testing.T) {
	const seeds = 16
	locales := []string{"en", "zh-Hans", "ja", "zh-CN", "ja-JP", "en-US", "fr", "", "*", "zh_CN", "en-US,zh;q=0.9"}
	zones := []string{"", "UTC", "America/New_York", "Europe/London", ":Asia/Tokyo", "Not/AZone"}
	problems := []string{"review_access", "choose_machine", "unavailable", ""}
	var emptyViews, unavailableViews, reviewAccessViews, chooseMachineViews, cardViews, detailViews, pageViews int
	var backButtons, truncatedFooters, clippedFooters, coldTables, matrixViews, chartViews, summaryMetrics int
	observedLocales := map[string]int{}
	observedWindows := map[string]int{}
	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed)*0x94d049bb133111eb, uint64(seed)^0xbf58476d1ce4e5b9))
		for trial := 0; trial < 8; trial++ {
			var (
				snapshot *wire.MachineUsageSnapshot
				problem  string
				params   wire.UIParams
			)
			params.Locale = locales[(seed+trial)%len(locales)]
			params.TZ = zones[(seed*trial)%len(zones)]
			switch trial {
			case 0:
				problem = problems[0]
				params.Contribution = PageID
				params.State = "7d:detail"
			case 1:
				problem = problems[1]
				params.Contribution = PageID
			case 2:
				problem = problems[2]
				params.Contribution = PageID
			case 3:
				snapshot = &wire.MachineUsageSnapshot{}
				params.Contribution = PageID
				if seed%2 == 0 {
					params.State = "24h:detail"
				} else {
					params.State = "7d"
				}
			case 4:
				snapshot = viewFixtureSnapshot()
				snapshot.Truncated = true
				params.Contribution = OverviewID
				params.State = "7d:detail"
				params.Action = "window"
				params.Values = map[string]string{"window": "7d"}
			case 5:
				entries := make([]wire.MachineUsageEntry, 0, 260)
				for e := 0; e < 130; e++ {
					for m := 0; m < 2; m++ {
						entries = append(entries, wire.MachineUsageEntry{
							Engine: wire.MachineUsageEngine(fmt.Sprintf("eng-%03d", e)),
							Model:  wire.MachineUsageModel(fmt.Sprintf("mod-%d", m)),
							AgeMs:  int64(1000 + e*10 + m),
							Input:  int64(100 + e), CacheRead: int64(900 + m),
						})
					}
				}
				snapshot = &wire.MachineUsageSnapshot{Entries: entries}
				params.Contribution = PageID
				params.State = windows[seed%len(windows)].id
			case 6:
				gap := int64(60_000)
				entries := make([]wire.MachineUsageEntry, 0, 220)
				for i := 0; i < 220; i++ {
					entries = append(entries, wire.MachineUsageEntry{
						Engine: "codex", Model: wire.MachineUsageModel(fmt.Sprintf("cold-%03d", i)),
						AgeMs: int64(1000 + i), GapMs: &gap, Input: coldInput,
					})
				}
				snapshot = &wire.MachineUsageSnapshot{Entries: entries}
				params.Contribution = PageID
				params.State = "7d:detail"
				params.Action = "window"
				params.Values = map[string]string{"window": "24h"}
			case 7:
				entries := make([]wire.MachineUsageEntry, 0, 60)
				for i := 0; i < 60; i++ {
					entries = append(entries, wire.MachineUsageEntry{
						Engine: wire.MachineUsageEngine(fmt.Sprintf("e-%02d", i)),
						Model:  "gpt-5", AgeMs: int64(1000 + i), Input: int64(100 + i), CacheRead: int64(900 + i),
					})
				}
				// Add a few random malformed and extreme records for variation.
				for i := 0; i < rng.IntN(8); i++ {
					entries = append(entries, wire.MachineUsageEntry{
						Engine: "codex", Model: "other",
						AgeMs:     []int64{-1, 0, math.MaxInt64, 1000}[rng.IntN(4)],
						Input:     []int64{-1, math.MinInt64, 0, coldInput, math.MaxInt64}[rng.IntN(5)],
						CacheRead: []int64{-1, 0, 1}[rng.IntN(3)],
					})
				}
				snapshot = &wire.MachineUsageSnapshot{Entries: entries, Truncated: seed%3 == 0}
				params.Contribution = PageID
				params.State = "24h:detail"
				params.Action = "detail"
			}
			v := view(params, snapshot, problem)
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("seed %d trial %d marshal: %v", seed, trial, err)
			}
			viewInvariants(t, v, raw, params.Locale, snapshot, problem)
			rawAgain, err := json.Marshal(view(params, snapshot, problem))
			if err != nil || !bytes.Equal(raw, rawAgain) {
				t.Fatalf("seed %d trial %d non-deterministic rendering: %v", seed, trial, err)
			}

			words := labels(messages[language(params.Locale)])
			firstText := v.Sections[0].Items[0].Text
			switch firstText {
			case words["empty"]:
				emptyViews++
			case words["unavailable"]:
				unavailableViews++
			case words["review_access"]:
				reviewAccessViews++
			case words["choose_machine"]:
				chooseMachineViews++
			}
			if v.Tabs == nil {
				cardViews++
			} else if strings.HasSuffix(v.State, ":detail") {
				detailViews++
			} else {
				pageViews++
			}
			if hasAction(v, "back") {
				backButtons++
			}
			if v.Sections[0].Footer == words["truncated"] {
				truncatedFooters++
				if snapshot != nil && !snapshot.Truncated {
					clippedFooters++
				}
			}
			for _, sec := range v.Sections {
				for _, item := range sec.Items {
					if item.Type == wire.ComponentChart {
						chartViews++
					}
					if item.Type == wire.ComponentMetric {
						summaryMetrics++
					}
				}
			}
			if len(v.Sections) > 1 {
				for _, item := range v.Sections[1].Items {
					if item.Type == wire.ComponentTable {
						coldTables++
					}
				}
			}
			if len(v.Sections) > 0 {
				tables := 0
				for _, item := range v.Sections[0].Items {
					if item.Type == wire.ComponentTable {
						tables++
					}
				}
				if tables >= 3 {
					matrixViews++
				}
			}
			observedLocales[language(params.Locale)]++
			observedWindows[strings.TrimSuffix(v.State, ":detail")]++
		}
	}
	if emptyViews == 0 || unavailableViews == 0 || reviewAccessViews == 0 || chooseMachineViews == 0 ||
		cardViews == 0 || detailViews == 0 || pageViews == 0 || backButtons == 0 ||
		truncatedFooters == 0 || clippedFooters == 0 || coldTables == 0 || matrixViews == 0 ||
		chartViews == 0 || summaryMetrics == 0 {
		t.Fatalf("vacuous view property: empty=%d unavailable=%d review=%d choose=%d card=%d detail=%d page=%d back=%d truncFooter=%d clippedFooter=%d coldTables=%d matrix=%d chart=%d summary=%d",
			emptyViews, unavailableViews, reviewAccessViews, chooseMachineViews, cardViews, detailViews, pageViews,
			backButtons, truncatedFooters, clippedFooters, coldTables, matrixViews, chartViews, summaryMetrics)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if observedLocales[lang] == 0 {
			t.Fatalf("locale %q never observed", lang)
		}
	}
	for _, w := range windows {
		if observedWindows[w.id] == 0 {
			t.Fatalf("window %q never observed", w.id)
		}
	}
}

func TestViewConcurrentRender(t *testing.T) {
	gap := int64(60_000)
	entries := make([]wire.MachineUsageEntry, 0, 120)
	for i := 0; i < 120; i++ {
		entries = append(entries, wire.MachineUsageEntry{
			Engine: wire.MachineUsageEngine(fmt.Sprintf("eng-%02d", i%9)),
			Model:  wire.MachineUsageModel(fmt.Sprintf("mod-%02d", i%7)),
			AgeMs:  int64(i) * 1000, GapMs: &gap,
			Input: int64(100 + i), CacheWrite: int64(i), CacheRead: int64(900 + i),
		})
	}
	snapshot := &wire.MachineUsageSnapshot{Entries: entries, Truncated: true}
	params := []wire.UIParams{
		{Contribution: PageID, Locale: "en"},
		{Contribution: PageID, Locale: "zh-Hans", State: "7d"},
		{Contribution: PageID, Locale: "ja", State: "24h:detail"},
		{Contribution: PageID, Locale: "en", State: "7d:detail", Action: "back"},
		{Contribution: PageID, Locale: "zh-Hans", Action: "window", Values: map[string]string{"window": "1h"}},
		{Contribution: OverviewID, Locale: "ja"},
		{Contribution: OverviewID, Locale: "en", State: "7d:detail"},
	}
	expected := make([][]byte, len(params))
	for i, p := range params {
		raw := mustCheckView(t, view(p, snapshot, ""))
		expected[i] = raw
	}
	const workers = 8
	const iterations = 60
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				idx := (id + i) % len(params)
				v := view(params[idx], snapshot, "")
				raw, err := json.Marshal(v)
				if err != nil {
					errCh <- "marshal failed under concurrency"
					return
				}
				if err := wire.CheckViewJSON(raw); err != nil {
					errCh <- "view invalid under concurrency"
					return
				}
				if !bytes.Equal(raw, expected[idx]) {
					errCh <- "non-deterministic view under concurrency"
					return
				}
			}
		}(w)
	}
	waitForWorkers(t, &wg)
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

func TestColdWakeTableRanksByImpactAndPreservesTopOffendersWhenClipped(t *testing.T) {
	gap := int64(60_000)

	t.Run("unclipped table sorts by cold wakes desc then uncached input desc then engine and model", func(t *testing.T) {
		entries := []wire.MachineUsageEntry{
			// Alphabetically first engine, 1 cold wake (50K) + many warm steps.
			{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 1000, GapMs: &gap, Input: coldInput},
			// Tie on 3 cold wakes, smaller uncached input (150K).
			{Engine: "agy", Model: "gemini-3-flash-preview", AgeMs: 1100, GapMs: &gap, Input: 50_000},
			{Engine: "agy", Model: "gemini-3-flash-preview", AgeMs: 1200, GapMs: &gap, Input: 50_000},
			{Engine: "agy", Model: "gemini-3-flash-preview", AgeMs: 1300, GapMs: &gap, Input: 50_000},
			// Tie on 3 cold wakes, larger uncached input (300K) -> must rank above agy/gemini-3-flash-preview.
			{Engine: "codex", Model: "gpt-5", AgeMs: 1400, GapMs: &gap, Input: 100_000},
			{Engine: "codex", Model: "gpt-5", AgeMs: 1500, GapMs: &gap, Input: 100_000},
			{Engine: "codex", Model: "gpt-5", AgeMs: 1600, GapMs: &gap, Input: 100_000},
			// Worst offender (5 cold wakes) on alphabetically last engine -> must be row 0.
			{Engine: "traex", Model: "gpt-5.3-codex", AgeMs: 1700, GapMs: &gap, Input: 60_000},
			{Engine: "traex", Model: "gpt-5.3-codex", AgeMs: 1800, GapMs: &gap, Input: 60_000},
			{Engine: "traex", Model: "gpt-5.3-codex", AgeMs: 1900, GapMs: &gap, Input: 60_000},
			{Engine: "traex", Model: "gpt-5.3-codex", AgeMs: 2000, GapMs: &gap, Input: 60_000},
			{Engine: "traex", Model: "gpt-5.3-codex", AgeMs: 2100, GapMs: &gap, Input: 60_000},
			// Exact tie with agy/gemini-2.5-pro (1 cold wake, 50K) -> alphabetical tiebreak places agy before claude.
			{Engine: "claude", Model: "claude-opus-4-7", AgeMs: 2200, GapMs: &gap, Input: coldInput},
		}
		// Add 50 warm steps to agy/gemini-2.5-pro so total steps would invert ranking under sortedGroups.
		for i := 0; i < 50; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: "agy", Model: "gemini-2.5-pro", AgeMs: int64(3000 + i), GapMs: &gap, Input: 100, CacheRead: 900,
			})
		}

		detail := view(wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, detail)
		rows := detail.Sections[1].Items[0].Rows
		want := [][]string{
			{"traex", "gpt-5.3-codex", "5", "300K"},
			{"codex", "gpt-5", "3", "300K"},
			{"agy", "gemini-3-flash-preview", "3", "150K"},
			{"agy", "gemini-2.5-pro", "1", "50K"},
			{"claude", "claude-opus-4-7", "1", "50K"},
		}
		if len(rows) != len(want) {
			t.Fatalf("cold rows count = %d, want %d: %v", len(rows), len(want), rows)
		}
		for i := range want {
			if !slices.Equal(rows[i], want[i]) {
				t.Fatalf("cold row %d = %v, want %v", i, rows[i], want[i])
			}
		}
	})

	t.Run("clipped detail view preserves worst late-alphabet cold-wake offenders", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 30_010)
		for i := 0; i < 30_000; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: "aaa-engine",
				Model:  wire.MachineUsageModel(fmt.Sprintf("m-%05d", i)),
				AgeMs:  1000,
				GapMs:  &gap,
				Input:  coldInput,
			})
		}
		for i := 0; i < 4; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: "zzz-engine", Model: "worst-a", AgeMs: 1000, GapMs: &gap, Input: coldInput,
			})
		}
		for i := 0; i < 2; i++ {
			entries = append(entries, wire.MachineUsageEntry{
				Engine: "zzz-engine", Model: "worst-b", AgeMs: 1000, GapMs: &gap, Input: 250_000,
			})
		}

		detail := view(wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, detail)
		if detail.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("clipped detail footer = %q, want truncated", detail.Sections[0].Footer)
		}
		topRows := detail.Sections[1].Items[0].Rows
		if !slices.Equal(topRows[0], []string{"zzz-engine", "worst-a", "4", "200K"}) {
			t.Fatalf("top cold row 0 = %v, want zzz-engine/worst-a", topRows[0])
		}
		if !slices.Equal(topRows[1], []string{"zzz-engine", "worst-b", "2", "500K"}) {
			t.Fatalf("top cold row 1 = %v, want zzz-engine/worst-b", topRows[1])
		}
	})
}
