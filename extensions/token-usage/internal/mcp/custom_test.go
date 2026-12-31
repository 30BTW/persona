package mcp

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestCustomUsageAcrossDates(t *testing.T) {
	st := store.Open("")
	start := time.Date(2026, time.October, 31, 0, 0, 0, 0, loc)
	stop := start.AddDate(0, 0, 3)
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: start.Add(-time.Minute).Unix(), Model: "outside", Input: 9000},
		{Minute: start.Unix(), Model: "alpha", Input: 400, Requests: 1},
		{Minute: stop.Add(-time.Minute).Unix(), Model: "beta", CacheRead: 350, Requests: 8},
		{Minute: stop.Unix(), Model: "outside", Input: 9000},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("laptop", []store.Bucket{
		{Minute: start.AddDate(0, 0, 1).Unix(), Model: "beta", Output: 100, Requests: 3},
	}, loc); err != nil {
		t.Fatal(err)
	}

	// The largest single day belongs to alpha, but beta leads over the whole span.
	const span = `"range":"custom","start_date":"2026-10-31","end_date":"2026-11-02"`
	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{`+span+`,"group_by":"model"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{`+span+`,"dim":"model","n":1}}`)
	for _, r := range []map[string]any{summary, top} {
		if r["range"] != "custom" || r["start_date"] != "2026-10-31" || r["end_date"] != "2026-11-02" ||
			r["time_zone"] != loc.String() || r["recorded_days"] != 3.0 || r["before"] != nil {
			t.Fatalf("wrong reporting period: %v", r)
		}
	}
	first := summary["by_model"].([]any)[0].(map[string]any)
	if summary["token_count"] != 850.0 || first["name"] != "beta" || first["token_count"] != 450.0 ||
		!reflect.DeepEqual(top["top"], []any{first}) {
		t.Fatalf("wrong totals or ranking: %v, %v", summary, top)
	}

	const desk = span + `,"filter":{"machine":"desk"}`
	filtered := usageReply(t, st, `{"name":"usage_summary","arguments":{`+desk+`,"group_by":"model"}}`)
	days := usageReply(t, st, `{"name":"usage_top","arguments":{`+desk+`,"dim":"day","metric":"req"}}`)
	rows := days["top"].([]any)
	if filtered["token_count"] != 750.0 || filtered["by_model"].([]any)[0].(map[string]any)["name"] != "alpha" ||
		filtered["recorded_days"] != 2.0 || days["recorded_days"] != 2.0 || len(rows) != 2 ||
		rows[0].(map[string]any)["name"] != "2026-11-02" || rows[0].(map[string]any)["req"] != 8.0 {
		t.Fatalf("wrong filtered report: %v, %v", filtered, days)
	}
}

func TestCustomUsageCalendarBounds(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Today is still November 13 locally. No store means invalid inputs must fail before a read.
	now := time.Date(2026, 11, 14, 1, 0, 0, 0, time.UTC)
	reads := 0
	s := server{loc: zone, now: func() time.Time { reads++; return now }}
	for _, args := range []string{
		`"range":"custom","end_date":"2026-11-11"`, `"range":"custom","start_date":"2026-11-11"`,
		`"range":"custom","start_date":"2026-02-29","end_date":"2026-03-01"`,
		`"range":"custom","start_date":"2026-03-02","end_date":"2026-03-01"`,
		`"range":"custom","start_date":"2026-10-13","end_date":"2026-11-13"`,
		`"range":"custom","start_date":"2026-11-13","end_date":"2026-11-14"`,
		`"range":"custom","start_date":"2026-11-12","end_date":"2026-11-13","date":"2026-11-12"`,
		`"range":"7d","start_date":"2026-11-01"`, `"range":"date","date":"2026-11-01","end_date":"2026-11-01"`,
	} {
		if _, err := s.run("usage_summary", json.RawMessage(`{`+args+`}`)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}

	s.st = store.Open("")
	for _, tc := range []struct {
		start, end string
		count      int
	}{
		{"2026-03-07", "2026-03-09", 3},  // Spring forward
		{"2026-10-14", "2026-11-13", 31}, // Fall back
		{"2026-11-13", "2026-11-13", 1},
	} {
		reads = 0
		r, err := s.readUsage(usageSelection{Range: "custom", StartDate: &tc.start, EndDate: &tc.end})
		if err != nil || reads != 1 || len(r.Trend) != tc.count || r.Trend[0].Date != tc.start ||
			r.Trend[tc.count-1].Date != tc.end || r.RecordedDays != 0 {
			t.Errorf("%s through %s: got %v, %v, clock reads %d", tc.start, tc.end, r, err, reads)
		}
	}
}

func TestCustomUsageDiscovery(t *testing.T) {
	for _, tool := range Tools() {
		if tool.Name != "usage_summary" && tool.Name != "usage_top" {
			continue
		}
		props := tool.Schema["properties"].(map[string]any)
		if !slices.Contains(props["range"].(map[string]any)["enum"].([]string), "custom") ||
			props["start_date"] == nil || props["end_date"] == nil {
			t.Errorf("%s missing date span", tool.Name)
		}
	}
}
