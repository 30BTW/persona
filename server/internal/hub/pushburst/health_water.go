package pushburst

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// HealthWaterCategory is the fixed APNs category for a water reminder.
	HealthWaterCategory = "HEALTH_WATER"
	// HealthWaterCollapse is the fixed thread/collapse id grouping a manager's water reminders.
	HealthWaterCollapse = "health-water"
)

// HealthWaterPayload builds the fixed-category water reminder payload: the manager supplies title/body and the
// reminder id, while the hub owns the category, collapse grouping and button context.
func HealthWaterPayload(n assistantwire.Notification) map[string]any {
	return map[string]any{
		"aps": map[string]any{
			"alert": map[string]any{"title": n.Title, "body": n.Body},
			"sound": "default", "category": HealthWaterCategory, "thread-id": HealthWaterCollapse,
			"interruption-level": "active",
		},
		"id": HealthWaterCollapse, "health": map[string]any{"reminder": n.Health.Reminder},
	}
}

// ValidateHealthWater checks the reminder fields the hub delivers. Manager ownership and the module-switch gate
// stay in the hub root because they read live bus state.
func ValidateHealthWater(n assistantwire.Notification) error {
	if n.Health == nil || n.Health.Reminder == "" || len(n.Health.Reminder) > 128 ||
		strings.TrimSpace(n.Health.Reminder) != n.Health.Reminder ||
		strings.ContainsAny(n.Health.Reminder, "\x00\r\n") ||
		n.DeviceID != "" || n.SessionID != "" || n.RelatedKey != "" || n.Level != assistantwire.LevelP1 {
		return errors.New("a water reminder needs its reminder id, P1 and no conversation or related key")
	}
	return nil
}
