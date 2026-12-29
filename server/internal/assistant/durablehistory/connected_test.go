package durablehistory

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// listCountingHost counts how often the component asks for the hub's device list.
type listCountingHost struct {
	*deltaHost
	lists atomic.Int32
}

func (h *listCountingHost) DeviceList(ctx context.Context) []assistantwire.Device {
	h.lists.Add(1)
	return h.deltaHost.DeviceList(ctx)
}

// A stored page of a machine this process is connected to is answered without asking the hub whether the machine is
// offline. One it is not connected to is still looked up, and an offline one's page still says so.
func TestStoredPageOfAConnectedMachineAsksNoDeviceList(t *testing.T) {
	up := assistantwire.Device{ID: "pc", Online: true, Reachable: true}
	for _, tc := range []struct {
		name      string
		connected func(string) bool
		listed    assistantwire.Device
		lists     int32
		fallback  bool
	}{
		{"connected", func(m string) bool { return m == "pc" }, up, 0, false},
		{"connected here, the hub's list behind", func(m string) bool { return m == "pc" }, assistantwire.Device{ID: "pc"}, 0, false},
		{"connected elsewhere", func(string) bool { return false }, up, 1, false},
		{"offline", func(string) bool { return false }, assistantwire.Device{ID: "pc"}, 1, true},
		{"nothing said", nil, up, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, base, node, st := newDeltaFixture(t)
			seedDeltaHistory(t, st, deltaItems(6), 100)
			base.setSession(proto.Session{SessionID: "s1", Assistant: true, Rev: 100})
			base.SetDevices(tc.listed)
			h := &listCountingHost{deltaHost: base}
			c := New(h, WithConnected(tc.connected))

			page := deltaAnswerT(t, c, map[string]any{"session_id": "s1", "turns": 2, "lazy_images": true})

			if page.endSeq() != 6 || page.Fallback != tc.fallback {
				t.Fatalf("page ends at %d, fallback %t; want 6, %t", page.endSeq(), page.Fallback, tc.fallback)
			}
			if got := h.lists.Load(); got != tc.lists {
				t.Fatalf("asked for the device list %d times, want %d", got, tc.lists)
			}
			if n := len(node.snapshot()); n != 0 {
				t.Fatalf("read the runtime %d times", n)
			}
		})
	}
}

// During a reconnect grace the newest page still comes from the copy at once, whatever the connection check says.
func TestReconnectGraceStillWinsOverConnected(t *testing.T) {
	_, base, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(6), 100)
	base.setSession(proto.Session{SessionID: "s1", Assistant: true, Rev: 101})
	c := New(base, WithReconnectGrace(func(string) bool { return true }), WithConnected(func(string) bool { return true }))

	page := deltaAnswerT(t, c, map[string]any{"session_id": "s1", "turns": 2, "lazy_images": true})

	if !page.Fallback || !page.Partial || page.endSeq() != 6 || len(node.snapshot()) != 0 {
		t.Fatalf("page ends at %d, fallback %t, partial %t, %d runtime reads", page.endSeq(), page.Fallback, page.Partial, len(node.snapshot()))
	}
}
