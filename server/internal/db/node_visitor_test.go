package db

import (
	"encoding/json"
	"strings"
	"testing"
)

// A visitor's session stays one in the store: a node from before the mark was kept leaves it out of its writes, and a
// later write may say otherwise. The process it last ran in is the newest write's.
func TestNodeVisitorIsPersistedAndLatched(t *testing.T) {
	d, ctx := open(t), t.Context()
	put := func(id, state string) {
		t.Helper()
		var s NodeSession
		if err := json.Unmarshal([]byte(state), &s); err != nil {
			t.Fatal(err)
		}
		if err := d.PutNodeSession(ctx, "machine", id, s); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, visitor bool, process string) {
		t.Helper()
		rows, err := d.NodeSessions(ctx, "machine")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(rows["s"])
		var got struct {
			Visitor bool   `json:"visitor"`
			Process string `json:"visitor_process"`
		}
		if err := json.Unmarshal(raw, &got); err != nil || got.Visitor != visitor || got.Process != process {
			t.Errorf("%s: %s, want visitor %v in %q", when, raw, visitor, process)
		}
	}
	put("s", `{"launcher":"pi-web","cwd":"/work"}`)
	check("the owner's", false, "")
	put("s", `{"launcher":"pi-web","cwd":"/work","visitor":true,"visitor_process":"42 false linux:7"}`)
	check("the visitor's", true, "42 false linux:7")
	put("s", `{"launcher":"pi-web","cwd":"/work"}`)
	check("after an older node's write", true, "")
	put("s", `{"launcher":"pi-web","cwd":"/work","visitor":false}`)
	check("after a write that says otherwise", true, "")
	var older, newer NodeSession
	if err := json.Unmarshal([]byte(`{"visitor":true,"visitor_process":"42 false linux:7"}`), &older); err != nil {
		t.Fatal(err)
	}
	MergeNodeSession(&newer, older)
	if raw, _ := json.Marshal(newer); !strings.Contains(string(raw), `"visitor":true`) || strings.Contains(string(raw), "linux:7") {
		t.Errorf("merged: %s", raw)
	}
}
