package sessionexec

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCleanRuntimeParamsStripsEpoch(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"session_id":  "old-id",
		"text":        "hi",
		"route":       proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: "paseo/s1"},
		"route_epoch": "mgrA:5",
	})
	cleaned := CleanRuntimeParams(raw, "s1")
	var m map[string]any
	if err := json.Unmarshal(cleaned, &m); err != nil {
		t.Fatal(err)
	}
	if _, has := m["route"]; has {
		t.Fatalf("route leaked: %+v", m)
	}
	if _, has := m["route_epoch"]; has {
		t.Fatalf("route_epoch leaked: %+v", m)
	}
	if m["session_id"] != "s1" || m["text"] != "hi" {
		t.Fatalf("unexpected cleaned params: %+v", m)
	}
}
