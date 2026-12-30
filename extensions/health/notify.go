package main

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

// hubReminderNotifier sends the already-claimed occurrence through the owner's
// normal notification pipeline. Intake persists the occurrence before this call
// and retries the same occurrence id after an uncertain result.
type hubReminderNotifier struct {
	client *ext.HubHTTPClient
	locale string
	offers func(point, id string) bool
}

var _ intake.ReminderNotifier = (*hubReminderNotifier)(nil)

func (n *hubReminderNotifier) SendWaterReminder(ctx context.Context, notification intake.ReminderNotification) (intake.DeliveryResult, error) {
	if n == nil || n.client == nil {
		return intake.DeliveryResult{}, errors.New("health: notification transport unavailable")
	}
	drink, amount, snooze := intake.ReminderActionLabels(n.locale)
	actions := []wire.NotifyAction{
		{ID: quickReminderDrink, Title: drink, Quick: &wire.NotifyQuickAction{
			Shortcut: quickReminderDrink, OccurrenceRef: notification.OccurrenceRef,
		}},
		{ID: quickReminderLog, Title: amount, Foreground: true, Quick: &wire.NotifyQuickAction{
			Shortcut: quickReminderLog, OccurrenceRef: notification.OccurrenceRef,
		}},
		{ID: quickReminderSnooze, Title: snooze, Quick: &wire.NotifyQuickAction{
			Shortcut: quickReminderSnooze, OccurrenceRef: notification.OccurrenceRef,
		}},
	}
	actions = slices.DeleteFunc(actions, func(a wire.NotifyAction) bool { return !n.offers("shortcuts", a.ID) })
	result, err := n.client.SendNotify(ctx, ext.NotifyRequest{
		OccurrenceKey: wire.NotifyOccurrenceKey("health-water-" + notification.OccurrenceID),
		Title:         notification.Title,
		Body:          notification.Body,
		Actions:       actions,
	})
	if err != nil {
		return intake.DeliveryResult{}, err
	}
	switch {
	case result.Held:
		return intake.DeliveryResult{Held: true, Reason: result.Reason}, nil
	case result.Sent || result.Duplicate:
		// The public receipt does not reveal device counts. Queued records an
		// accepted occurrence without claiming physical delivery.
		return intake.DeliveryResult{Queued: true, OK: true, Reason: result.Reason}, nil
	default:
		return intake.DeliveryResult{Reason: result.Reason}, nil
	}
}
