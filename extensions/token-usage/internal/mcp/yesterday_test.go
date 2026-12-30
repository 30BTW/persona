package mcp

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestYesterdayLeaders(t *testing.T) {
	st, _ := fixture(t)
	for machine, buckets := range map[string][]store.Bucket{
		"m-a": {
			{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: "a", Input: 10, CacheRead: 390},
			{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: "b", Output: 400},
			{Minute: nowAt().AddDate(0, 0, -2).Unix(), Model: "a", Input: 400},
		},
		"m-b": {{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: "c", CacheWrite: 20}},
	} {
		if _, err := st.Merge(machine, buckets, loc); err != nil {
			t.Fatal(err)
		}
	}
	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"yesterday","group_by":"model"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"yesterday","dim":"model","n":1}}`)
	for _, r := range []map[string]any{summary, top} {
		if r["start_date"] != "2026-11-12" || r["end_date"] != r["start_date"] ||
			r["time_zone"] != loc.String() || r["recorded_days"] != 1.0 || r["before"] != nil {
			t.Fatalf("wrong date or coverage: %v", r)
		}
	}
	rows := summary["by_model"].([]any)
	leaders := top["top"].([]any)
	if summary["token_count"] != 820.0 || len(rows) != 3 || len(leaders) != 1 || !reflect.DeepEqual(rows[0], leaders[0]) {
		t.Fatalf("wrong ranking: %v %v", summary, top)
	}
	for i, name := range []string{"a", "b"} {
		row := rows[i].(map[string]any)
		if row["name"] != name || row["token_count"] != 400.0 {
			t.Errorf("missing tied leader %s: %v", name, row)
		}
	}
	filtered := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"yesterday","filter":{"machine":"m-b"}}}`)
	if filtered["token_count"] != 20.0 || len(filtered["by_day"].([]any)) != 1 {
		t.Errorf("wrong filtered usage: %v", filtered)
	}
	empty := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"yesterday","dim":"machine","filter":{"model":"absent"}}}`)
	if empty["recorded_days"] != 0.0 || !reflect.DeepEqual(empty["top"], []any{}) {
		t.Errorf("unexpected matches: %v", empty)
	}
}

func TestYesterdayCalendarBoundaries(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ utc, want string }{
		{"2026-01-01T04:59:59Z", "2025-12-30"},
		{"2026-01-01T05:00:00Z", "2025-12-31"},
		{"2026-03-09T04:05:00Z", "2026-03-08"}, // 23-hour Sunday
		{"2026-11-02T04:55:00Z", "2026-10-31"}, // still Sunday after 24 hours
	} {
		now, err := time.Parse(time.RFC3339, tc.utc)
		if err != nil {
			t.Fatal(err)
		}
		reads := 0
		s := server{st: store.Open(""), loc: zone, now: func() time.Time { reads++; return now }}
		r, err := s.readUsage(usageSelection{Range: "yesterday"})
		if err != nil || reads != 1 || len(r.Trend) != 1 || r.Trend[0].Date != tc.want {
			t.Errorf("%s: got %v, %v, clock reads %d", tc.utc, r.Trend, err, reads)
		}
	}
}
