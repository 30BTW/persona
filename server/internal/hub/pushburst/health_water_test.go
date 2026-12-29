package pushburst_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func waterNotification() assistantwire.Notification {
	return assistantwire.Notification{ID: "synthetic-water-reminder", Kind: assistantwire.NotifyHealthWater,
		Title: "Time for some water", Body: "Today 250 / 2000 ml", Level: assistantwire.LevelP1,
		Health: &assistantwire.NotifyHealth{Reminder: "synthetic-water-reminder"}}
}

func TestHealthWaterPayloadFixedCategoryAndButtonContext(t *testing.T) {
	n := waterNotification()
	payload := pushburst.HealthWaterPayload(n)
	aps := payload["aps"].(map[string]any)
	if aps["category"] != pushburst.HealthWaterCategory || aps["sound"] != "default" ||
		aps["interruption-level"] != "active" || aps["thread-id"] != pushburst.HealthWaterCollapse {
		t.Fatalf("aps = %v", aps)
	}
	if payload["id"] != pushburst.HealthWaterCollapse ||
		payload["health"].(map[string]any)["reminder"] != n.ID {
		t.Fatalf("payload = %v", payload)
	}
	for _, key := range []string{"todo", "extension_notification", "session_id", "machine_id"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("water reminder exposed %s", key)
		}
	}
}

func TestValidateHealthWaterReminder(t *testing.T) {
	if err := pushburst.ValidateHealthWater(waterNotification()); err != nil {
		t.Fatalf("valid reminder rejected: %v", err)
	}
	for _, change := range []func(*assistantwire.Notification){
		func(n *assistantwire.Notification) { n.Health = nil },
		func(n *assistantwire.Notification) { n.Health.Reminder = "" },
		func(n *assistantwire.Notification) { n.Health.Reminder = strings.Repeat("r", 129) },
		func(n *assistantwire.Notification) { n.Level = assistantwire.LevelP0 },
		func(n *assistantwire.Notification) { n.RelatedKey = "synthetic-key" },
		func(n *assistantwire.Notification) { n.SessionID = "synthetic-session" },
	} {
		n := waterNotification()
		change(&n)
		if err := pushburst.ValidateHealthWater(n); err == nil {
			t.Fatalf("invalid reminder accepted: %+v", n)
		}
	}
}
