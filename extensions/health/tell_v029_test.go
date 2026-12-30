package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
)

// v029Deliver decodes a delivery as the Manager of v0.29 does. It takes no field it does not know, and after the claim
// it could not deliver what it did take either.
func v029Deliver(raw json.RawMessage) (any, error) {
	var in struct {
		TellID         string `json:"tell_id"`
		Text           string `json:"text"`
		IdempotencyKey string `json:"idempotency_key"`
		Source         string `json:"source,omitempty"`
		Timezone       string `json:"timezone,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	return nil, &ext.Error{Code: "internal", Message: "health legacy writes are closed by authority"}
}

// The extension reaches owners on v0.29 before the Manager that can deliver does. There it does what the version before
// it did: five tries, then the words stay on the Tell page as failed, and the next ones get their turn. That Manager's
// refusals look like lost answers here, so the page calls them unconfirmed.
func TestTellOnV029ManagerEndsAsBefore(t *testing.T) {
	var hub *ext.Hub
	program := ext.Program{ID: "health", Version: "1.0.0", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		hub = h
		return nil, nil
	}}
	manifest := []byte(`{"manifest_version":1,"id":"health","name":"Health","version":"1.0.0","engines":{"extension_protocol":1}}`)
	host := exttest.Start(t, manifest, exttest.Serve(t, program))
	asked := 0
	host.Answer(hostTellDeliverMethod, func(raw json.RawMessage) (any, error) { asked++; return v029Deliver(raw) })
	host.Answer(hostTellReceiptMethod, func(json.RawMessage) (any, error) { return hostTellReceiptResult{}, nil })

	store, clock := devices.NewMemoryStore(), healthtest.NewClock(fixedNow)
	d, err := devices.New(devices.Options{Store: store, Clock: clock, InstallationID: "install-1", Delivery: &hostTellDelivery{hub: hub}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 2 {
		got, err := d.TellInbox().ReceiveCompatManager(t.Context(), devices.TellRequest{ClientID: fmt.Sprintf("client-v029-%d", i), Text: "words"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, got.Tell.ID)
	}
	for step := range 20 {
		clock.Set(fixedNow.Add(time.Duration(step) * 30 * time.Second))
		_, _ = d.TellInbox().DeliverPending(t.Context(), 1)
	}
	for _, id := range ids {
		tell, ok, err := store.GetTell(t.Context(), id)
		if err != nil || !ok || tell.State != devices.TellFailed || tell.Attempts != 5 || tell.LastFailure != "delivery_unknown" || tell.Text != "words" {
			t.Fatalf("%+v ok=%v err=%v", tell, ok, err)
		}
	}
	if asked != 10 {
		t.Fatalf("asked %d times, want five for each", asked)
	}
}
