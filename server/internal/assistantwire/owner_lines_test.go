package assistantwire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOwnerLinesWire(t *testing.T) {
	checkMethodWire[assistantwire.OwnerLinesRequest, assistantwire.OwnerLinesResponse](t, assistantwire.OwnerLinesMethod,
		"agents.owner_lines",
		`{"lines":[{"session_id":"11111111-2222-3333-4444-555555555555","item":"u1#0","at":"2026-12-04T08:00:00Z",`+
			`"runtime":"claude","workspace":"lanes","tab":"lane-a","cwd":"/code/example","title":"Fix the build",`+
			`"text":"please fix the build","typed_turn":true,"marks":["send_route","queued"],"client_msg_id":"c-1"}]}`,
		`{"taken":1}`)
	checkJSONRoundTrip[assistantwire.OwnerLine](t, `{"session_id":"s1","item":"line3#0","at":"2026-12-04T08:00:00Z","text":"hi"}`)
}

func TestOwnerLineMarksKnown(t *testing.T) {
	for _, m := range []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkPeer, assistantwire.OwnerLineMarkEnvelope,
		assistantwire.OwnerLineMarkInjected, assistantwire.OwnerLineMarkNotification, assistantwire.OwnerLineMarkWake,
		assistantwire.OwnerLineMarkSupervision, assistantwire.OwnerLineMarkBot, assistantwire.OwnerLineMarkSendRoute,
		assistantwire.OwnerLineMarkQueued} {
		if !m.Known() {
			t.Errorf("%q is not known", m)
		}
	}
	if assistantwire.OwnerLineMark("from_a_newer_node").Known() {
		t.Error("a mark this build does not know reads as known")
	}
}
