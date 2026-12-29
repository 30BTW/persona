package httpauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/federation/voice"
)

// Which requests the gate holds: every write under a messaging source or the old Lark API, never a read, the list of
// sources or another prefix's write; "//", "." and ".." do not take one past.
func TestMessagingOutwardWriteRoutes(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/v1/messaging/lark/conversations/c/messages", true},
		{"POST", "/api/v1/messaging/lark/conversations/c/outbound", true},
		{"POST", "/api/v1/messaging/lark/conversations/c/attachments", true},
		{"POST", "/api/v1/messaging/lark/messages/m/reactions", true},
		{"POST", "/api/v1/messaging/lark/documents/comments", true},
		{"DELETE", "/api/v1/messaging/lark/messages/m", true},
		{"POST", "/api/v1/lark/messages/m/replies", true},
		{"POST", "/api/v1/lark/messages/m/forward", true},
		{"POST", "/api/v1/lark/messages/m/recall", true},
		{"PUT", "/api/v1/lark/calendar/events/e", true},
		{"POST", "/api/v1/lark", true},
		{"POST", "/api/v1//lark/messages/m/replies", true},
		{"POST", "/api/v1/x/../messaging/lark/conversations/c/messages", true},
		{"GET", "/api/v1/messaging/lark/conversations/c/messages", false},
		{"GET", "/api/v1/messaging/lark/conversations/c/senders", false},
		{"GET", "/api/v1/lark/status", false},
		{"HEAD", "/api/v1/lark/media/k", false},
		{"OPTIONS", "/api/v1/messaging/lark/conversations/c/messages", false},
		{"POST", "/api/v1/messaging", false},
		{"POST", "/api/v1/larkish", false},
		{"POST", "/api/v1/sessions/m/s/messages", false},
		{"POST", "/api/v1/interactions/i/resolve", false},
	} {
		if got := messagingOutwardWrite(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

// A write needs the user's own device, and its hand: a spoken one is refused from the user's own phone too.
func TestRefuseMessagingWrite(t *testing.T) {
	for _, c := range []struct {
		name, method, path string
		own, spoken        bool
		code               string
	}{
		{"the phone sends", "POST", "/api/v1/messaging/lark/conversations/c/messages", true, false, ""},
		{"the phone sends by voice", "POST", "/api/v1/messaging/lark/conversations/c/messages", true, true, voice.CodeGestureRequired},
		{"an agent sends", "POST", "/api/v1/messaging/lark/conversations/c/messages", false, false, CodeMessagingWriteNeedsDevice},
		{"an agent sends by voice", "POST", "/api/v1/lark/messages/m/replies", false, true, voice.CodeGestureRequired},
		{"voice reads", "GET", "/api/v1/messaging/lark/conversations/c/messages", false, true, ""},
		{"voice writes elsewhere", "POST", "/api/v1/sessions/m/s/messages", true, true, ""},
	} {
		w := httptest.NewRecorder()
		refused := RefuseMessagingWrite(w, httptest.NewRequest(c.method, c.path, nil), c.own, c.spoken)
		var out struct{ Code, Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if refused != (c.code != "") || out.Code != c.code || refused && (w.Code != http.StatusForbidden || out.Error == "") {
			t.Errorf("%s: refused %v, %d %+v, want %q", c.name, refused, w.Code, out, c.code)
		}
	}
}
