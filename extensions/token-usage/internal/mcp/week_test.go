package mcp

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestWeeklyUsageAndBudget(t *testing.T) {
	st := store.Open("")
	// Friday, November 13. Sunday's leader falls outside the current budget week.
	at := func(day int) int64 { return time.Date(2026, time.November, day, 0, 0, 0, 0, loc).Unix() }
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: at(1), Model: "earlier", Input: 9000, Requests: 1},
		{Minute: at(2), Model: "alpha", Input: 80, Requests: 1},
		{Minute: at(8), Model: "beta", Input: 900, Requests: 1},
		{Minute: at(9), Model: "alpha", Input: 40, CacheRead: 60, Requests: 1},
		{Minute: at(13), Model: "beta", Output: 70, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Weekly, Limit: 500}); err != nil {
		t.Fatal(err)
	}
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status"}}`+"\n")
	report := res["result"].(map[string]any)["structuredContent"].(map[string]any)
	status := report["budgets"].([]any)[0].(map[string]any)

	current := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"week_to_date","group_by":"model"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"week_to_date","dim":"model","n":1}}`)
	for _, r := range []map[string]any{current, top} {
		if r["start_date"] != "2026-11-09" || r["end_date"] != "2026-11-13" || r["time_zone"] != loc.String() ||
			r["recorded_days"] != 2.0 || r["before"] != nil {
			t.Fatalf("wrong week or coverage: %v", r)
		}
	}
	if current["token_count"] != 170.0 || current["token_count"] != status["used"] {
		t.Fatalf("week and budget disagree: %v, %v", current, status)
	}
	first := current["by_model"].([]any)[0].(map[string]any)
	if first["name"] != "alpha" || first["token_count"] != 100.0 || !reflect.DeepEqual(top["top"], []any{first}) {
		t.Fatalf("wrong weekly leader: %v, %v", first, top)
	}
	rolling := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"7d","dim":"model","n":1}}`)
	if rolling["top"].([]any)[0].(map[string]any)["name"] != "beta" {
		t.Fatalf("changed rolling leader: %v", rolling)
	}
	last := usageReply(t, st, `{"name":"usage_summary","arguments":{"range":"last_week","group_by":"model"}}`)
	if last["start_date"] != "2026-11-02" || last["end_date"] != "2026-11-08" || last["token_count"] != 980.0 ||
		last["recorded_days"] != 2.0 || last["before"] != nil {
		t.Fatalf("wrong previous week: %v", last)
	}
	filtered := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"last_week","dim":"day","filter":{"model":"alpha"}}}`)
	if filtered["recorded_days"] != 1.0 || filtered["top"].([]any)[0].(map[string]any)["name"] != "2026-11-02" {
		t.Fatalf("wrong filtered week: %v", filtered)
	}
}

func TestWeeklyUsageBoundaries(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, utc, start, end string
		days                  int
	}{
		{"week_to_date", "2026-11-02T04:59:59Z", "2026-10-26", "2026-11-01", 7},
		{"week_to_date", "2026-11-02T05:00:00Z", "2026-11-02", "2026-11-02", 1},
		{"last_week", "2026-03-09T04:05:00Z", "2026-03-02", "2026-03-08", 7},
		{"last_week", "2026-01-05T05:00:00Z", "2025-12-29", "2026-01-04", 7},
	} {
		checkCalendarWindow(t, zone, tc.name, tc.utc, tc.start, tc.end, tc.days)
	}
}
