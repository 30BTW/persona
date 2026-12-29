package pushburst

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReplyKey(t *testing.T) {
	if ReplyKey("s2", "Which branch?", "") == ReplyKey("s2", "Deploy now?", "") {
		t.Error("two questions of one session share a key")
	}
	if ReplyKey("s2", "Deploy now?", "") != ReplyKey("s2", " Deploy now? ", " ") {
		t.Error("a retry has another key")
	}
	if got := ReplyKey("s", "x", " k "); got != "k" {
		t.Errorf("a given key: %q", got)
	}
}

func TestManagerCollapseID(t *testing.T) {
	if got := ManagerCollapseID("m", ""); got != "" {
		t.Errorf("no id: %q", got)
	}
	if ManagerCollapseID("", "id") != ManagerCollapseID(assistantwire.AssistantID, "id") {
		t.Error("no manager is not the assistant")
	}
	if ManagerCollapseID("ab", "c") == ManagerCollapseID("a", "bc") {
		t.Error("two managers share an id")
	}
}

func TestNotifyMessageKeepsItsEnvelope(t *testing.T) {
	for _, aps := range []any{nil, 1, "", map[string]any{"alert": 1}} {
		if raw, err := json.Marshal(NotifyMessage("notice", map[string]any{"aps": aps})); err != nil || !strings.Contains(string(raw), `"notice"`) {
			t.Errorf("aps %v: %s, %v", aps, raw, err)
		}
	}
	for kind, want := range map[string]any{"interaction": "card", "assistant": nil} {
		if got := NotifyMessage(kind, nil)["proactive_surface"]; got != want {
			t.Errorf("%s: proactive_surface %v, want %v", kind, got, want)
		}
	}
}

func TestTrafficEvent(t *testing.T) {
	for _, c := range []struct{ kind, payload, want string }{
		{"alert", `{}`, "alert"},
		{"liveactivity", `{"aps":{"event":"start"}}`, "liveactivity_start"},
		{"liveactivity", `{"aps":{"event":"else"}}`, "liveactivity_unknown"},
		{"liveactivity", `{}`, "liveactivity_unknown"},
		{"background", `{"resolved_interaction_ids":["a"],"persona_wake":"x"}`, "background_withdraw"},
		{"background", `{"persona_wake":"widget-pins"}`, "background_widget"},
		{"background", `{"extension_widget":"w"}`, "background_widget"},
		{"background", `{"persona_wake":"tools"}`, "background_wake"},
		{"background", `{}`, "background_other"},
	} {
		var payload map[string]any
		if err := json.Unmarshal([]byte(c.payload), &payload); err != nil {
			t.Fatal(err)
		}
		if got := TrafficEvent(payload, c.kind); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.kind, c.payload, got, c.want)
		}
	}
}
