package mcp

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestUsageTopMetric(t *testing.T) {
	st, _ := fixture(t)
	if _, err := st.Merge("m-b", []store.Bucket{
		{Minute: nowAt().Unix(), Model: "cached", CacheRead: 1500, Requests: 2},
		{Minute: nowAt().Unix(), Model: "writes", CacheWrite: 30},
		{Minute: nowAt().Unix(), Model: "replies", Output: 90},
		{Minute: nowAt().Unix(), Model: "frequent", Requests: 12},
	}, loc); err != nil {
		t.Fatal(err)
	}
	for metric, name := range map[string]string{
		"tokens": "cached", "in": "alpha", "out": "replies",
		"cache_read": "cached", "cache_write": "writes", "req": "frequent",
	} {
		got := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"today","dim":"model","metric":"`+metric+`","n":1}}`)
		top := got["top"].([]any)
		if got["metric"] != metric || len(top) != 1 || top[0].(map[string]any)["name"] != name {
			t.Errorf("%s leader: got %v, want %s", metric, got, name)
		}
	}
	plain := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"today","dim":"model","n":1}}`)
	if _, ok := plain["metric"]; ok || plain["top"].([]any)[0].(map[string]any)["name"] != "cached" {
		t.Fatalf("changed default: %v", plain)
	}
}

func TestUsageTopMetricFiltersAndTies(t *testing.T) {
	st, _ := fixture(t)
	if _, err := st.Merge("m-b", []store.Bucket{
		{Minute: nowAt().Unix(), Model: "beta", Input: 900, Requests: 1},
		{Minute: nowAt().Unix(), Model: "other", Input: 1, Requests: 10},
	}, loc); err != nil {
		t.Fatal(err)
	}
	got := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"month_to_date","dim":"machine","metric":"req","filter":{"model":"beta"}}}`)
	top := got["top"].([]any)
	if len(top) != 2 || top[0].(map[string]any)["name"] != "m-a" || top[1].(map[string]any)["name"] != "m-b" ||
		top[0].(map[string]any)["token_count"] != 300.0 || top[1].(map[string]any)["req"] != 1.0 {
		t.Errorf("wrong filtered counts or order: %v", got)
	}
	empty := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"today","dim":"launcher","metric":"out","filter":{"machine":"absent"}}}`)
	if !reflect.DeepEqual(empty["top"], []any{}) {
		t.Errorf("unexpected matches: %v", empty)
	}
}

func TestUsageTopMetricContract(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	var found bool
	for _, raw := range res["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if tool["name"] == "usage_top" {
			field, ok := props["metric"].(map[string]any)
			found = ok && slices.Equal(field["enum"].([]any), []any{"tokens", "in", "out", "cache_write", "cache_read", "req"})
		}
	}
	if !found {
		t.Error("usage_top does not advertise its ranking measures")
	}
	for _, bad := range []string{`null`, `""`, `"cost"`, `"REQ"`, `true`, `42`} {
		r := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_top","arguments":{"range":"today","dim":"model","metric":`+bad+"}}}\n")
		if r["result"].(map[string]any)["isError"] != true {
			t.Errorf("accepted %s", bad)
		}
	}
}
