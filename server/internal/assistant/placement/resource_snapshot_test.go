package placement

import (
	"encoding/json"
	"strings"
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

func TestRecordPlatformBrowserDesktop(t *testing.T) {
	for _, tc := range []struct {
		name       string
		d          assistantwire.Device
		card       *proto.Machine
		wantVal    string
		wantReason string
	}{
		{
			name:       "mac away from hub device",
			d:          assistantwire.Device{Reachable: true, BrowserDesktop: "away"},
			card:       &proto.Machine{OS: "darwin"},
			wantVal:    "away",
			wantReason: "no one is logged in to this Mac's desktop (login window)",
		},
		{
			name:       "mac away from machine browser fallback",
			d:          assistantwire.Device{Reachable: true},
			card:       &proto.Machine{OS: "darwin", Browser: &proto.Browser{Enabled: true, Desktop: "away"}},
			wantVal:    "away",
			wantReason: "no one is logged in to this Mac's desktop (login window)",
		},
		{
			name:       "old mac node falls back to computer desktop away",
			d:          assistantwire.Device{Reachable: true},
			card:       &proto.Machine{OS: "darwin", Browser: &proto.Browser{Enabled: true}, Computer: &proto.Computer{Desktop: "away"}},
			wantVal:    "away",
			wantReason: "no one is logged in to this Mac's desktop (login window)",
		},
		{
			name:    "mac active",
			d:       assistantwire.Device{Reachable: true, BrowserDesktop: "active"},
			card:    &proto.Machine{OS: "darwin"},
			wantVal: "active",
		},
		{
			name:    "mac locked",
			d:       assistantwire.Device{Reachable: true, BrowserDesktop: "locked"},
			card:    &proto.Machine{OS: "darwin"},
			wantVal: "locked",
		},
		{
			name: "old node unreported omitted",
			d:    assistantwire.Device{Reachable: true},
			card: &proto.Machine{OS: "darwin", Browser: &proto.Browser{Enabled: true}},
		},
		{
			name: "linux cdp unaffected and omitted",
			d:    assistantwire.Device{Reachable: true},
			card: &proto.Machine{OS: "linux", Browser: &proto.Browser{Enabled: true, Backend: "cdp", Desktop: "away"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := NewMachineFacts("mac", "Studio Mac", UnknownFact("unknown"))
			var sum assistantwire.MachineResourceSummary
			RecordPlatform(&row, &sum, tc.d, tc.card, nil)
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantVal == "" {
				if row.BrowserDesktop() != nil || strings.Contains(string(raw), `"browser_desktop"`) {
					t.Fatalf("unexpected browser_desktop: %+v (%s)", row.BrowserDesktop(), raw)
				}
				return
			}
			got := row.BrowserDesktop()
			if got == nil || got.Value() != tc.wantVal {
				t.Fatalf("BrowserDesktop() = %+v, want value %q", got, tc.wantVal)
			}
			if tc.wantReason != "" {
				if !strings.Contains(got.Reason(), tc.wantReason) || strings.Contains(strings.ToLower(got.Reason()), "automatic login") {
					t.Fatalf("BrowserDesktop().Reason() = %q, want %q without automatic login advice", got.Reason(), tc.wantReason)
				}
			} else if got.Reason() != "" {
				t.Fatalf("BrowserDesktop().Reason() = %q, want empty", got.Reason())
			}
		})
	}
}
