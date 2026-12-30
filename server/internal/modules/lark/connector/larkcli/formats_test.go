package larkcli

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func TestHistoricalClockFormats(t *testing.T) {
	zone := cli.Zone()
	for _, tc := range []struct {
		value  string
		want   time.Time
		minute bool
	}{
		{"2030-01-01 12:34", time.Date(2030, 1, 1, 12, 34, 0, 0, zone), true},
		{"2030-01-01 12:34:56", time.Date(2030, 1, 1, 12, 34, 56, 0, zone), false},
		{"2030-01-01T12:34:56.123-05:00", time.Date(2030, 1, 1, 12, 34, 56, 123000000, time.FixedZone("", -5*3600)), false},
		{"1893456000123", time.UnixMilli(1893456000123).UTC(), false},
	} {
		if got := conversationTime(tc.value); got.Format(time.RFC3339Nano) != tc.want.Format(time.RFC3339Nano) {
			t.Fatalf("thread time for %q = %s", tc.value, got)
		}
		got, minute := inboxread.MessageTime(adapter.Message{CreateTime: " " + tc.value + " "})
		if got != tc.want.UTC() || minute != tc.minute {
			t.Fatalf("inbox time for %q = %s, minute = %t", tc.value, got, minute)
		}
	}
}

// Only a well-formed chat id with a suffix the connector writes is a chat to reply to.
func TestInboxMessageTargetNeedsAWellFormedChat(t *testing.T) {
	long := "oc_" + strings.Repeat("a", 198)
	for thread, want := range map[string]string{
		"larkcli:chat:oc_example":                    "oc_example",
		"larkcli:chat:oc_example:thread:omt_1":       "oc_example",
		"larkcli:chat:oc_example:handoff:om_1":       "oc_example",
		"larkcli:chat:oc_example:release:abc":        "oc_example",
		"larkcli:chat:oc_example:threadish:omt_1":    "",
		"larkcli:chat:oc_example:unknown":            "",
		"larkcli:chat:oc_bad-id":                     "",
		"larkcli:chat:oc_":                           "",
		"larkcli:chat:ou_example":                    "",
		"larkcli:chat:oc_example other:thread:omt_1": "",
		"larkcli:chat:" + long:                       "",
		"larkcli:chat:":                              "",
		"doc:https://docs.example.com/1:2":           "",
		"chat:oc_example":                            "",
	} {
		if got, ok := (&Connector{}).InboxMessageTarget(thread); got != want || ok != (want != "") {
			t.Errorf("InboxMessageTarget(%q) = %q %v, want %q", thread, got, ok, want)
		}
	}
}
