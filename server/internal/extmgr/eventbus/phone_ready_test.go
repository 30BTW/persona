package eventbus

import (
	"slices"
	"testing"
)

func TestPhoneToolsReadyDurableDelivery(t *testing.T) {
	const topic = "phone.tools.ready"
	if !IsHostTopic(topic) || !slices.Equal(HostTopicScopes(topic), []string{"device.relay:phone_tools_ready"}) {
		t.Fatal("the durable topic must use the same explicit grant as live delivery")
	}
	store := NewMemoryStore()
	rec := &recorder{}
	bus := New(store)
	defer bus.Close()
	sub := durableSubscriber("example/phones", "example", []string{topic}, rec)
	if err := bus.Subscribe(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	bus.Publish(topic, map[string]any{"event_id": "example-event"})
	waitFor(t, "the phone event", func() bool { return delivered(t, store, "example/phones") == 1 })
	events := rec.snapshot()
	if len(events) != 1 || events[0].event != "event.phone.tools.ready" || events[0].params["event_id"] != "example-event" {
		t.Fatalf("unexpected durable delivery: %v", events)
	}
}
