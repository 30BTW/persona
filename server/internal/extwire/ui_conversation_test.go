package extwire

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUIConversationStartUnavailableReason(t *testing.T) {
	for reason, value := range map[StartUnavailableReason]string{
		StartLauncherUnsupported: "launcher_unsupported",
		StartMachineOffline:      "machine_offline",
		StartNodeReconnecting:    "node_reconnecting",
		StartNoDevice:            "no_device",
		StartLauncherUnavailable: "launcher_unavailable",
	} {
		if !reason.Valid() {
			t.Errorf("invalid defined reason %q", reason)
		}
		body, err := json.Marshal(UIConversationBinding{
			Status: "unbound", StartAvailable: proto.BoolOf(false), StartUnavailableReason: reason,
		})
		want := `{"status":"unbound","revision":0,"start_available":false,"start_unavailable_reason":"` + value + `"}`
		if err != nil || string(body) != want {
			t.Errorf("reason %q: got %s (%v), want %s", reason, body, err, want)
		}
	}
	for _, reason := range []StartUnavailableReason{"", "future_reason"} {
		if reason.Valid() {
			t.Errorf("accepted unknown reason %q", reason)
		}
	}
}

func TestUIConversationBindingSpaceID(t *testing.T) {
	for _, test := range []struct {
		space UIConversationSpaceID
		json  string
	}{
		{"", `{"status":"unbound","revision":0}`},
		{"reading-room", `{"status":"unbound","revision":0,"space_id":"reading-room"}`},
	} {
		body, err := json.Marshal(UIConversationBinding{Status: "unbound", SpaceID: test.space})
		if err != nil || string(body) != test.json {
			t.Errorf("space %q: got %s (%v), want %s", test.space, body, err, test.json)
		}
	}
}
