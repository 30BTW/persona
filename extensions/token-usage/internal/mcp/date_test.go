package mcp

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestUsageDateFollowUp(t *testing.T) {
	st := store.Open("")
	// The first minute of November 11 locally is still November 10 in UTC.
	start := time.Date(2026, time.November, 11, 0, 0, 0, 0, loc)
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: start.Add(-time.Minute).Unix(), Model: "beta", Input: 700, Requests: 1},
		{Minute: start.Unix(), Model: "alpha", Input: 500, CacheRead: 200, Requests: 3},
		{Minute: start.Add(24*time.Hour - time.Minute).Unix(), Model: "beta", Output: 100, Requests: 8},
		{Minute: start.AddDate(0, 0, 1).Unix(), Model: "beta", Input: 800, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("laptop", []store.Bucket{
		{Minute: start.Unix(), Model: "alpha", Output: 200, Requests: 2},
	}, loc); err != nil {
		t.Fatal(err)
	}
	peak := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"7d","dim":"day","n":1}}`)
	date := peak["top"].([]any)[0].(map[string]any)["name"].(string)
	if date != "2026-11-11" {
		t.Fatal(peak)
	}
	args := `"range":"date","date":"` + date + `"`
	summary := usageReply(t, st, `{"name":"usage_summary","arguments":{`+args+`,"group_by":"model"}}`)
	top := usageReply(t, st, `{"name":"usage_top","arguments":{`+args+`,"dim":"model","n":1}}`)
	for _, r := range []map[string]any{summary, top} {
		if r["range"] != "date" || r["start_date"] != date || r["end_date"] != date ||
			r["time_zone"] != loc.String() || r["recorded_days"] != 1.0 || r["before"] != nil {
			t.Fatalf("wrong date or coverage: %v", r)
		}
	}
	first := summary["by_model"].([]any)[0].(map[string]any)
	if summary["token_count"] != 1000.0 || first["name"] != "alpha" || first["token_count"] != 900.0 ||
		!reflect.DeepEqual(top["top"], []any{first}) {
		t.Fatalf("wrong daily leader: %v, %v", summary, top)
	}
	req := usageReply(t, st, `{"name":"usage_top","arguments":{`+args+`,"dim":"model","metric":"req","n":1,"filter":{"machine":"desk"}}}`)
	if row := req["top"].([]any)[0].(map[string]any); row["name"] != "beta" || row["req"] != 8.0 {
		t.Fatalf("wrong request ranking: %v", req)
	}
	empty := usageReply(t, st, `{"name":"usage_summary","arguments":{`+args+`,"filter":{"machine":"absent"}}}`)
	if empty["recorded_days"] != 0.0 || empty["token_count"] != 0.0 {
		t.Fatalf("unexpected records: %v", empty)
	}
}

func TestUsageDateRequiresOneValidDate(t *testing.T) {
	st, bf := fixture(t)
	for _, args := range []string{
		`"range":"date"`, `"range":"date","date":null`, `"range":"date","date":""`,
		`"range":"date","date":"2026-02-29"`, `"range":"date","date":"2026-11-14"`,
		`"range":"date","date":"2026-1-01"`, `"range":"date","date":"2026-11-11T00:00:00Z"`,
		`"range":"7d","date":"2026-11-11"`, `"range":"today","date":""`, `"date":"2026-11-11"`,
	} {
		for _, prefix := range []string{`"name":"usage_summary","arguments":{`, `"name":"usage_top","arguments":{"dim":"model",`} {
			r := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{`+prefix+args+"}}}\n")
			if r["result"].(map[string]any)["isError"] != true {
				t.Errorf("accepted %s: %v", args, r)
			}
		}
	}
}

func TestUsageDateLocalCalendar(t *testing.T) {
	zone, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	// February 29 locally, February 28 in UTC.
	now := time.Date(2024, time.February, 29, 0, 1, 0, 0, zone)
	reads := 0
	s := server{st: store.Open(""), loc: zone, now: func() time.Time { reads++; return now }}
	for _, date := range []string{"2024-02-29", "2024-03-01", "2011-12-30"} {
		reads = 0
		reply, err := s.run("usage_summary", json.RawMessage(`{"range":"date","date":"`+date+`"}`))
		// Samoa skipped December 30, 2011.
		if date != "2024-02-29" {
			if err == nil {
				t.Errorf("accepted %s", date)
			}
			continue
		}
		got, ok := reply.(map[string]any)
		if err != nil || !ok || reads != 1 || got["start_date"] != date || got["end_date"] != date {
			t.Errorf("date %s: got %v, %v, clock reads %d", date, reply, err, reads)
		}
	}
}

func TestUsageDateDiscovery(t *testing.T) {
	var found []string
	for _, tool := range Tools() {
		props := tool.Schema["properties"].(map[string]any)
		if props["date"] != nil {
			found = append(found, tool.Name)
			if !slices.Contains(props["range"].(map[string]any)["enum"].([]string), "date") {
				t.Errorf("%s missing date range", tool.Name)
			}
		}
	}
	if !slices.Equal(found, []string{"usage_summary", "usage_top"}) {
		t.Fatalf("tools with date: %v", found)
	}
}
