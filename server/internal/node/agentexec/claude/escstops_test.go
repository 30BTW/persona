package claude

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Esc goes to a Claude Code while its turn runs, may run or waits on a dialog, never to one that is provably at rest.
func TestEscStops(t *testing.T) {
	for _, c := range []struct {
		name, status string
		dialog, open bool
		err          error
		want         bool
	}{
		{name: "working", status: proto.StatusWorking, want: true},
		{name: "blocked", status: proto.StatusBlocked, want: true},
		{name: "unknown", status: proto.StatusUnknown, want: true},
		{name: "offline, whatever the transcript says", status: proto.StatusOffline, dialog: true, open: true},
		{name: "idle", status: proto.StatusIdle},
		{name: "done", status: proto.StatusDone},
		{name: "idle over a dialog", status: proto.StatusIdle, dialog: true, want: true},
		{name: "idle with an open turn", status: proto.StatusIdle, open: true, want: true},
		{name: "done with an open turn", status: proto.StatusDone, open: true, want: true},
		{name: "idle without a transcript file", status: proto.StatusIdle, err: os.ErrNotExist},
		{name: "idle with a transcript it cannot read", status: proto.StatusIdle, err: os.ErrPermission, want: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := EscStops(c.status, func() bool { return c.dialog }, func() (bool, error) { return c.open, c.err })
			if got != c.want {
				t.Errorf("EscStops = %v, want %v", got, c.want)
			}
		})
	}
}

func TestEscStopsOutside(t *testing.T) {
	for _, c := range []struct {
		status       string
		dialog, want bool
	}{{"idle", false, false}, {"shell", false, false}, {"idle", true, true}, {"busy", false, true}, {"waiting", false, true}, {"starting", false, true}} {
		if got := EscStopsOutside(c.status, func() bool { return c.dialog }); got != c.want {
			t.Errorf("%s, dialog %v: %v, want %v", c.status, c.dialog, got, c.want)
		}
	}
}
