package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// attachViews attaches snooze deadlines, five-phase views, projects opt-in Unread quiet rules, and returns any pending
// timed republish deadline (snooze expiry or unread settle). sentMu is held.
func (s *Service) attachViews(machine string, list []proto.Session) time.Time {
	now := time.Now()
	snoozeDue := s.agentPrefs().ApplySnoozes(machine, list, now)
	cards, _ := s.visiblePendingCards()
	s.projectSupervision(list)
	s.fleet.views.Attach(list, func(sess *proto.Session) bool {
		return s.mutedAs(machine, sess.SessionID, sess.SpaceName) || sess.IsSnoozedAt(now)
	}, cards)
	cfg, cfgOK := s.cachedSettingsRead()
	settleDue := s.agentPrefs().ProjectQuietUnread(machine, list, now, func(id string) (time.Time, bool) {
		return s.engagementPoint(machine, id)
	}, func(id string) (bool, bool) {
		s.fleet.rep.mu.RLock()
		defer s.fleet.rep.mu.RUnlock()
		v, inBook := s.fleet.rep.sessions[id]
		_, ow := s.fleet.rep.originWork[id]
		return fleetinventory.AssistantProtected(id, cfg.Main, cfg.BackgroundSupervisor, mainTitle, cfg.PinnedConversations, s.fleet.rep.profile, s.fleet.rep.got && !s.fleet.rep.stalePartial, cfgOK, inBook, s.fleet.rep.inbox[id], ow, v)
	})
	return fleetinventory.EarliestDue(snoozeDue, settleDue)
}

func (s *Service) attachArchivedViews(machine string, rows []proto.Session) {
	cards, _ := s.visiblePendingCards()
	s.fleet.archViews.Attach(rows, func(sess *proto.Session) bool { return s.mutedAs(machine, sess.SessionID, sess.SpaceName) }, cards)
}

func (s *Service) projectSupervision(list []proto.Session) {
	s.fleet.rep.mu.RLock()
	fleetinventory.ProjectSupervision(list, s.fleet.rep.originWork, s.fleet.rep.sessions)
	s.fleet.rep.mu.RUnlock()
}
