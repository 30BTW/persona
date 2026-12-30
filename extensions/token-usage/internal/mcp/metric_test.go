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

func TestUsageTopOmittedTies(t *testing.T) {
	st := store.Open("")
	// Beta and gamma tie with alpha by requests, but only beta ties by tokens.
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: nowAt().Unix(), Model: "alpha", Input: 40, CacheRead: 60, Requests: 7},
		{Minute: nowAt().Unix(), Model: "beta", Output: 100, Requests: 7},
		{Minute: nowAt().Unix(), Model: "gamma", Input: 30, Requests: 7},
		{Minute: nowAt().Unix(), Model: "delta", Input: 20, Requests: 2},
		{Minute: nowAt().Unix(), Model: "first", Input: 10, Requests: 12, Launcher: "cli"},
	}, loc); err != nil {
		t.Fatal(err)
	}
	const start = `{"name":"usage_top","arguments":{"range":"today","dim":"model",`
	for _, tc := range []struct {
		args  string
		names []string
		ties  any
	}{
		{`"n":1`, []string{"alpha"}, 1.0},
		{`"metric":"req","n":1,"filter":{"launcher":""}`, []string{"alpha"}, 2.0},
		{`"metric":"req","n":2`, []string{"first", "alpha"}, 2.0},
		{`"metric":"req","n":3`, []string{"first", "alpha", "beta"}, 1.0},
		{`"metric":"req","n":4`, []string{"first", "alpha", "beta", "gamma"}, nil},
		{`"metric":"req","n":1`, []string{"first"}, nil},
		{`"metric":"out","n":1`, []string{"beta"}, nil},
		{`"metric":"req","n":1,"filter":{"machine":"absent"}`, nil, nil},
	} {
		got := usageReply(t, st, start+tc.args+`}}`)
		var names []string
		for _, row := range got["top"].([]any) {
			names = append(names, row.(map[string]any)["name"].(string))
		}
		ties, present := got["omitted_ties"]
		if !slices.Equal(names, tc.names) || ties != tc.ties || present != (tc.ties != nil) {
			t.Errorf("%s: got %v, want %v with omitted_ties %v", tc.args, got, tc.names, tc.ties)
		}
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
