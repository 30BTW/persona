package runtimeextras

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestartReceiptOnlyFromLocalCompanion(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		runtime, agent string
		remote         bool
		want           string
	}{
		{"agy", "agy", false, digest},
		{"agy", "agy", true, ""},
		{AgyDesktopRuntimeID, "agy", false, ""},
		{"other", "other", false, ""},
	} {
		row := proto.Session{SessionID: "session", Agent: tc.agent, Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{RestartInputHash: digest}}
		ApplyRuntimeRowCapabilities(&row, tc.runtime, tc.agent, "", "", "/", "", "",
			false, false, false, false,
			true, false, true, false, false, false, false, false, false,
			false, false, tc.remote, false, false, nil, nil, nil,
			make(map[proto.SessionCapabilities]*proto.SessionCapabilities), nil, nil)
		if row.Capabilities.RestartInputHash != tc.want {
			t.Fatalf("runtime=%s remote=%t: receipt=%q", tc.runtime, tc.remote, row.Capabilities.RestartInputHash)
		}
	}
}
