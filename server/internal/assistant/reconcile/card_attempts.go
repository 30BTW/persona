package reconcile

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy/cardledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/pushrefuse"
)

// ReplayBatch keeps the attempted slice and its receipt together. The hub can
// acknowledge a prefix while writes are paused, leaving the rest untouched.
type ReplayBatch = replayBatch

type replayBatch struct {
	Items       []db.OutboxItem
	Sent        []assistantwire.OutboxItem
	Stale       []string
	Local       []assistantwire.OutboxNotificationResult
	Result      assistantwire.OutboxResult
	DeliveryErr error
	Legacy      bool
}

// RecordReplay uses the original queued card even when a legacy hub required a
// content-free reminder. Settling an already persisted receipt makes no new attempt.
func RecordReplay(ctx context.Context, store cardledger.AttemptWriter, items []db.OutboxItem, sent []assistantwire.OutboxItem, stale []string, local []assistantwire.OutboxNotificationResult, result assistantwire.OutboxResult, deliveryErr error, legacy bool) error {
	if store == nil {
		return nil
	}
	outcomes := make(map[string]assistantwire.NotifyResult)
	for _, id := range stale {
		outcomes[id] = assistantwire.NotifyResult{Reason: "stale"}
	}
	// Only a transport failure leaves the entire in-flight batch uncertain.
	// A legacy connection stops at the first failed call.
	if deliveryErr != nil {
		if legacy && len(result.Done) < len(sent) {
			sent = sent[:len(result.Done)+1]
		}
		for _, it := range sent {
			if it.Notification != nil {
				outcomes[it.ID] = assistantwire.NotifyResult{Unknown: true}
			}
		}
	}
	completed := make(map[string]bool, len(result.Done))
	for _, id := range result.Done {
		completed[id] = true
		if legacy {
			outcomes[id] = assistantwire.NotifyResult{Reason: "refused"}
		} else {
			outcomes[id] = assistantwire.NotifyResult{Unknown: true}
		}
	}
	for _, list := range [][]assistantwire.OutboxNotificationResult{local, result.Notifications} {
		for _, r := range list {
			outcomes[string(r.ID)] = r.Result
		}
	}
	var firstErr error
	for _, it := range items {
		res, ok := outcomes[it.ID]
		if !ok || it.Kind != "push" || it.Result != "" {
			continue
		}
		var n assistantwire.Notification
		if json.Unmarshal(it.Body, &n) != nil {
			continue
		}
		var err error
		if res.Unknown && !res.OK && !completed[it.ID] {
			err = deliveryErr
		}
		if err := cardledger.Attempt(ctx, store, n.CardOccurrence(), "outbox", res, err); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// LegacyReplay stops at the first uncertain item. Unsent followers have no attempt.
func LegacyReplay(items []assistantwire.OutboxItem, send func(assistantwire.OutboxItem) (assistantwire.NotifyResult, error), logf func(string, ...any)) (assistantwire.OutboxResult, error) {
	out := assistantwire.OutboxResult{Done: []string{}}
	for _, it := range items {
		res, err := send(it)
		if it.Notification != nil && err == nil {
			out.Notifications = append(out.Notifications, assistantwire.LegacyOutboxNotification(it.ID, res))
		}
		if err != nil && !pushrefuse.Refused(err) {
			return out, err
		}
		if err != nil {
			logf("outbox: %s: %v (dropped)", it.ID, err)
		}
		out.Done = append(out.Done, it.ID)
	}
	return out, nil
}
