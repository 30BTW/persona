//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

// The assistant's calls to a node go straight to its own device layer; what the hub answers (its lists, following a
// conversation, a send under the apps' once-only guard) and machines it does not have still go to the hub.
func TestDeviceCallsGoToTheDevicesFirst(t *testing.T) {
	d := &fakeDevices{}
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "jb_x", Devices: d})
	ctx := context.Background()
	for _, method := range []string{DeviceSessionSend, DeviceSessionStart, DeviceSessionItems, DeviceAssistantSend} {
		if out, err := b.DeviceCall(ctx, DeviceCall{Device: "box", Method: method}); err != nil || string(out) != `{"ok":true}` {
			t.Fatalf("%s: %s %v", method, out, err)
		}
	}
	for _, c := range []DeviceCall{{Device: "box", Method: DeviceSessionsList}, {Device: "box", Method: assistantwire.DeviceSessionFollow},
		{Device: "box", Method: assistantwire.DeviceSessionSendOnce}, {Device: DeviceAll, Method: DeviceDevicesList},
		{Device: "elsewhere", Method: DeviceSessionSend}} {
		if _, err := b.DeviceCall(ctx, c); !errors.Is(err, bus.ErrOffline) { // to the hub, which is not there
			t.Fatalf("%s %s went to %v", c.Device, c.Method, err)
		}
	}
	if len(d.calls) != 4 {
		t.Fatalf("the devices got %v", d.calls)
	}
}
