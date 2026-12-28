package placement

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResourceConnectionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		d     assistantwire.Device
		card  *proto.Machine
		stale bool
		want  assistantwire.MachineResourceState
	}{
		{"inventory timeout", assistantwire.Device{StatusTimedOut: true}, nil, false, "unresponsive"},
		{"legacy timeout", assistantwire.Device{}, &proto.Machine{Error: "read: i/o timeout"}, false, "unresponsive"},
		{"service down", assistantwire.Device{StatusTimedOut: true}, &proto.Machine{ErrorCode: "node_service_down", Error: "node-attach: timeout"}, false, "offline"},
		{"legacy link", assistantwire.Device{}, &proto.Machine{ErrorCode: "link_offline", Error: "deadline exceeded"}, false, "unresponsive"},
		{"legacy pending", assistantwire.Device{}, &proto.Machine{ErrorCode: "never_connected", Error: "timeout"}, false, "unresponsive"},
		{"silent", assistantwire.Device{Reachable: true}, nil, true, "unresponsive"},
		{"missing snapshot", assistantwire.Device{}, nil, false, "pending"},
		{"reconnecting", assistantwire.Device{Online: true}, &proto.Machine{}, false, "pending"},
		{"disconnected", assistantwire.Device{}, &proto.Machine{Error: "connection closed"}, false, "offline"},
		{"recovered", assistantwire.Device{Reachable: true}, &proto.Machine{Error: "no pong"}, false, "online"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := NewMachineFacts("box", "Box", UnknownFact("unknown"))
			var sum assistantwire.MachineResourceSummary
			RecordConnection(&row, &sum, tc.d, tc.card, tc.stale, time.Hour)
			if sum.State != tc.want || row.State() != string(tc.want) || sum.Online != (tc.want == "online") {
				t.Fatalf("summary=%+v tool state=%s", sum, row.State())
			}
		})
	}
}
