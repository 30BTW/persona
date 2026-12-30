package extwire

import (
	"encoding/json"
	"testing"
)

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
