package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
)

// How loud a track may be (#13472, docs/assistant/health.md "Tracks and kinds"): a push from a track's conversation
// that is not a card (notify_user, a turn's finished push) carries at most its track's push_cap (attention.push_cap
// of its effective config). The manager settles the level before the hub gets the push, so the hub needs nothing new.
// A card (a question, an approval, a decision) keeps its own level: what needs the owner is never held back by it.

func pushLevelRank(level string) int         { return trackdispatch.PushLevelRank(level) }
func impliedLevel(kind, level string) string { return trackdispatch.ImpliedLevel(kind, level) }
func cappedLevel(kind, level, limit string) string {
	return trackdispatch.CappedLevel(kind, level, limit)
}
func cardPush(n Notification) bool { return trackdispatch.CardPush(n) }

// anyTrackCapped: some track that is not archived caps its pushes below P0, so a push may need its conversation's
// track looked up at all.
func (s *Service) anyTrackCapped(ctx context.Context) bool {
	return slices.ContainsFunc(s.tracks(ctx), func(e trackEntry) bool {
		return !e.Archived && pushLevelRank(e.Config.Attention.PushCap) > 0
	})
}

// trackPushCap is the push_cap of the track conversation sid runs in: "" for the main space, a conversation whose track
// cannot be told, or a track the registry does not know (it keeps the level it was given).
func (s *Service) trackPushCap(ctx context.Context, sid string) string {
	if sid == "" {
		return ""
	}
	space, known := s.conversationSpace(ctx, sid)
	if !known || space == "" {
		return ""
	}
	if e, ok := s.trackEntryOf(ctx, space); ok {
		return e.Config.Attention.PushCap
	}
	return ""
}

// capTrackPush holds push n, when it is no card, to its conversation's track's push_cap. With no track capped below P0
// (every built-in kind, the health space) it looks nothing up and changes nothing.
func (s *Service) capTrackPush(ctx context.Context, n *Notification) {
	if cardPush(*n) || n.SessionID == "" || !s.anyTrackCapped(ctx) {
		return
	}
	n.Level = cappedLevel(n.Kind, n.Level, s.trackPushCap(ctx, n.SessionID))
}
