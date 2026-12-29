package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
)

func (s *Service) entityReconContext(ctx context.Context) source.EntityStates {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return source.EntityStates{}
	}
	return source.NewEntityStates(cfg.Visibility, cfg.Agent.Enabled, func(src string) bool { return s.inboxVisibilityProviderAllowed(cfg.Visibility, src) })
}

func (s *Service) reconcileItemExternalEntityState(ctx context.Context, it *record.InboxItem) {
	if it == nil {
		return
	}
	if writes := s.inbox.sources.Ended(it, s.entityReconContext(ctx), time.Now()); len(writes) > 0 {
		s.inbox.SaveWrites(ctx, writes, "its external entity state")
		s.handInbox(ctx)
	}
}
