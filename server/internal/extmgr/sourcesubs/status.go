package sourcesubs

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/subscriptions"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Integrations are the subscriptions as the integrations page lists them. Ask only while Running.
func (h Sources) Integrations(ctx context.Context) ([]assistantwire.IntegrationSubscriptionRead, error) {
	list, _, err := h.subs.Service().List(ctx, subscriptions.Filter{})
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.IntegrationSubscriptionRead, 0, len(list))
	for _, sub := range list {
		push := subscriptions.IsPush(sub) || sub.RecipeOrigin == subscriptions.OriginPush
		name := textfmt.FirstNonEmpty(sub.Label, sub.SourceName)
		if push && name == "" {
			name = i18n.T(h.host.ContextLang(ctx), "subscriptions-pages.list.push_section")
		}
		availability, alert := subscriptionIntegrationState(sub.State)
		var message string
		if alert != "" && sub.Error != nil {
			message = strings.TrimSpace(sub.Error.Message)
		}
		out = append(out, assistantwire.IntegrationSubscriptionRead{ID: assistantwire.IntegrationResourceID(sub.ID), Name: name,
			Connector: assistantwire.IntegrationResourceID(sub.Connector), Extension: assistantwire.IntegrationResourceID(sub.Extension),
			Availability: availability, Push: push, AlertState: alert, AlertMessage: message})
	}
	return out, nil
}

func unavailable(reason assistantwire.IntegrationReason) assistantwire.IntegrationAvailability {
	return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: reason}
}

func subscriptionIntegrationState(state string) (assistantwire.IntegrationAvailability, assistantwire.IntegrationSubscriptionAlertState) {
	switch state {
	case subscriptions.StateOK:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}, ""
	case subscriptions.StateOff:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}, ""
	case subscriptions.StateNeedsRecipe:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}, assistantwire.IntegrationSubscriptionAlertStateNeedsRecipe
	case subscriptions.StateNotConnected:
		return unavailable(assistantwire.IntegrationReasonNotConnected), assistantwire.IntegrationSubscriptionAlertStateNotConnected
	case subscriptions.StateRateLimited:
		return unavailable(assistantwire.IntegrationReasonRateLimited), assistantwire.IntegrationSubscriptionAlertStateRateLimited
	case subscriptions.StateFailing:
		return unavailable(assistantwire.IntegrationReasonRuntimeError), assistantwire.IntegrationSubscriptionAlertStateFailing
	default:
		return unavailable(assistantwire.IntegrationReasonRuntimeError), ""
	}
}

func (h Sources) subscriptionIncident(sub subscriptions.Subscription, at time.Time) (connectorwire.SyncIncident, bool) {
	_, migrated := subscriptions.MigratedFrom(sub)
	inbox := (sub.ToInbox || migrated) && (!migrated || h.host.Registry().Feeds(sub.Connector, connector.FeedInbox))
	archive := sub.ToKB && h.host.Archiving()
	if subscriptions.IsPush(sub) || h.host.Registry().Get(sub.Connector) == nil || !h.host.Registry().Enabled(sub.Connector) || !h.host.Allowed(sub.ID, sub.Connector) || !inbox && !archive {
		return connectorwire.SyncIncident{}, false
	}
	health := sub.SyncHealthAt(at)
	if health == nil {
		return connectorwire.SyncIncident{}, false
	}
	return connectorwire.SyncIncident{Source: sub.ID, Category: connectorwire.SyncCategorySubscription, Health: *health, BlocksInbox: inbox && migrated, InboxSince: health.FailureSince}, true
}

// Incidents are the subscriptions whose sync failed for a while, at the time now says.
func (h Sources) Incidents(ctx context.Context, now func() time.Time) ([]connectorwire.SyncIncident, error) {
	subs := h.subs.Service()
	if subs == nil {
		return nil, nil
	}
	list, _, err := subs.List(ctx, subscriptions.Filter{})
	var out []connectorwire.SyncIncident
	for _, sub := range list {
		if incident, ok := h.subscriptionIncident(sub, now()); ok {
			out = append(out, incident)
		}
	}
	return out, err
}

// QueueNotices reserves the notices each failing subscription is due at at, on its own row. The edit rechecks the
// current state under the write lock.
func (h Sources) QueueNotices(ctx context.Context, at time.Time, build func(connectorwire.SyncNotice) assistantwire.Notification) error {
	if subs := h.subs.Service(); subs != nil {
		list, _, err := subs.List(ctx, subscriptions.Filter{})
		if err != nil {
			return err
		}
		for _, sub := range list {
			incident, ok := h.subscriptionIncident(sub, at)
			if !ok || len(connectorwire.SyncNotices([]connectorwire.SyncIncident{incident}, at, true)) == 0 {
				continue
			}
			project := func(current subscriptions.Subscription) (connectorwire.SyncIncident, bool) {
				return h.subscriptionIncident(current, at)
			}
			if err := subs.QueueSyncNotices(ctx, sub.ID, at, project, build); err != nil {
				return err
			}
		}
	}
	return nil
}
