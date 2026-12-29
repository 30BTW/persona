package hub

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestConversationTopicsFeatureFollowsOnlyTheDefaultManager(t *testing.T) {
	h, srv, _ := newBusHub(t)
	own := connectStateManager(t, h, srv, assistantwire.AssistantID)
	other := connectStateManager(t, h, srv, "m-0d0d0d")
	hello := func(m *stateManager, capable bool) {
		t.Helper()
		capabilities := []string{assistantwire.CapabilityConfigOwn}
		if capable {
			capabilities = append(capabilities, assistantwire.CapabilityConversationTopics)
		}
		if err := m.call(t, busHello, map[string]any{"id": m.id, "capabilities": capabilities}, nil); err != nil {
			t.Fatal(err)
		}
	}
	listed := func() bool { return slices.Contains(h.features(), featureConversationTopics) }
	hello(other, true)
	if listed() {
		t.Fatal("a non-default manager enabled conversation topics")
	}
	hello(own, true)
	if !listed() {
		t.Fatal("the capable default manager did not enable conversation topics")
	}
	hello(own, false)
	own.notify(t, extwire.EventReport, extwire.Report{Features: []string{featureConversationTopics, "example_extension_feature"}})
	eventually(t, 5*time.Second, "the extension report", func() bool { return slices.Contains(h.features(), "example_extension_feature") })
	if listed() {
		t.Fatal("an extension report forged the manager capability")
	}
	hello(own, true)
	if err := own.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "the default manager offline", func() bool { return h.busConnOf(own.id) == nil })
	if listed() {
		t.Fatal("conversation topics stayed available after its manager disconnected")
	}
}

func TestConversationTopicsDeletedEventIsScrubbed(t *testing.T) {
	h := &Hub{}
	h.replay.DeleteConversation(assistantwire.AssistantID, "test-machine", "chat-1")
	raw := []byte(`{"type":"conversation_topics","conversation":"chat-1","version":4}`)
	if _, accepted := h.replay.Append("conversation_topics", raw, false, false, time.Now(), randomHex); accepted {
		t.Fatal("the retained event log would replay a deleted conversation's review invalidation")
	}
	if _, accepted := h.replay.Append("conversation_topics", []byte(`{"type":"conversation_topics","conversation":"chat-2","version":4}`), false, false, time.Now(), randomHex); !accepted {
		t.Fatal("another conversation's review invalidation was scrubbed")
	}
}
