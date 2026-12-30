package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

type externalInboxStore interface {
	taskapp.ExternalSweepStore
	ConfiguredExternalRefs(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalRef, error)
	taskapp.ExternalRouteReader
	HasExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string) (bool, error)
	ClaimExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) (assistantwire.ExternalWatch, bool, error)
	ReleaseExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) error
	SaveExternalInboxItems(context.Context, []db.InboxRow, []assistantwire.ExternalInboxEvent, time.Time) error
	ClaimLegacyExternalInbox(context.Context, []assistantwire.ExternalInboxEvent, string, time.Time) (bool, error)
	LoadExternalInboxItem(context.Context, assistantwire.ExternalInboxItemID) (json.RawMessage, error)
}

func (s *Service) externalInboxDB() externalInboxStore {
	store, _ := s.store().(externalInboxStore)
	return store
}

func (s *Service) reserveLegacyExternalInbox(ctx context.Context, snap record.InboxItem, todo string) (func(context.Context) error, bool, error) {
	store := s.externalInboxDB()
	if store == nil {
		return nil, true, nil
	}
	s.inbox.sources.BackfillExternalPath(&snap)
	events := source.Events(&snap, assistantwire.ExternalInboxEvent{}, nil, namedClientID)
	if len(events) == 0 {
		return nil, true, nil
	}
	owner := namedClientID("legacy Inbox forward\n" + snap.ID + "\n" + snap.Last + "\n" + todo)
	if db, ok := store.(interface {
		ReserveLegacyExternalInbox(context.Context, []assistantwire.ExternalInboxEvent, string, time.Time) (func(context.Context) error, bool, error)
	}); ok {
		return db.ReserveLegacyExternalInbox(ctx, events, owner, time.Now().UTC())
	}
	won, err := store.ClaimLegacyExternalInbox(ctx, events, owner, time.Now().UTC())
	return nil, won, err
}

// prepareExternalInbox checks opt-in in bulk before publishing the batch. The source
// snapshot is held out of the old automatic paths while that decision is pending.
func (s *Service) prepareExternalInbox(ctx context.Context, changed []ledger.Ref) {
	store := s.externalInboxDB()
	if store == nil {
		return
	}
	refs := s.inbox.sources.RouteRefs(changed)
	if len(refs) == 0 {
		return
	}
	routes, err := taskapp.LoadExternalRoutes(ctx, store, refs)
	if err != nil {
		s.logf("inbox: checking external source configuration: %v", err)
	}
	now, owner := time.Now().UTC(), s.hello(ctx).Owner
	s.inbox.sources.Route(changed, routes, err != nil, owner, now)
}

// A scoped route owns the only automatic interpretation of the source batch.
// Keep the Inbox grouping structural and leave work classification to that route.
func (s *Service) externalGroupingConfigured(ctx context.Context, src assistantwire.InboxSource, thing connector.InboxThing) bool {
	store := s.externalInboxDB()
	if store == nil {
		return false
	}
	it := source.ThingItem(src.ID, thing)
	source.SetPath(it, src.Via, thing)
	if len(it.ExternalPath) == 0 {
		return false
	}
	configured, err := store.ConfiguredExternalRefs(ctx, it.ExternalPath)
	return err == nil && len(configured) > 0
}
