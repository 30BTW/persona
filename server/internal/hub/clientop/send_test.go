package clientop

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSendWait(t *testing.T) {
	if switchSendWait < 8*time.Minute {
		t.Errorf("the hub waits %v, less than the node's checks (1 min), handoff and switch to the other engine (5½ min) with a margin", switchSendWait)
	}
	for _, tc := range []struct {
		p    map[string]any
		s    proto.Session
		want time.Duration
	}{
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusIdle}, 90 * time.Second},
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusOffline}, 5 * time.Minute},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "claude", Status: proto.StatusIdle, PaneID: "p1"}, proto.LauncherRefreshSendWait},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}, 90 * time.Second},
		// a switch picked a moment ago, not on the cached row yet: the request says so
		{map[string]any{"text": "hi", "apply_switch": true}, proto.Session{Status: proto.StatusIdle}, switchSendWait},
	} {
		if got := SendWait(tc.p, tc.s); got != tc.want {
			t.Errorf("SendWait(%v, %s) = %v, want %v", tc.p, tc.s.Status, got, tc.want)
		}
	}
}
