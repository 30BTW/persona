package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only full publications reuse the view caches under sentMu. Live rows may need a timed republish.
func (s *Service) attachViews(views *fleetcountadapt.Views, machine string, list []proto.Session, archived bool) time.Time {
	cards, _ := s.visiblePendingCards()
	if archived {
		views.Attach(list, func(sess *proto.Session) bool { return s.mutedAs(machine, sess.SessionID, sess.SpaceName) }, cards)
		return time.Time{}
	}
	now := time.Now()
	snoozeDue := s.agentPrefs().ApplySnoozes(machine, list, now)
	s.projectSupervision(list)
	views.Attach(list, func(sess *proto.Session) bool {
		return s.mutedAs(machine, sess.SessionID, sess.SpaceName) || sess.IsSnoozedAt(now)
	}, cards)
	cfg, cfgOK := s.cachedSettingsRead()
	settleDue := s.agentPrefs().ProjectQuietUnread(machine, list, now, func(id string) (time.Time, bool) {
		return s.fleet.list.LastUserMessage(machine, id)
	}, func(id string) (bool, bool) {
		s.fleet.rep.mu.RLock()
		defer s.fleet.rep.mu.RUnlock()
		v, inBook := s.fleet.rep.sessions[id]
		_, ow := s.fleet.rep.originWork[id]
		return fleetinventory.AssistantProtected(id, cfg.Main, cfg.BackgroundSupervisor, mainTitle, cfg.Lists.Pins(), s.fleet.rep.profile, s.fleet.rep.got && !s.fleet.rep.stalePartial, cfgOK, inBook, s.fleet.rep.inbox[id], ow, v)
	})
	return fleetinventory.EarliestDue(snoozeDue, settleDue)
}

func (s *Service) attachArchivedViews(machine string, rows []proto.Session) {
	s.attachViews(&s.fleet.archViews, machine, rows, true)
}

func (s *Service) projectSupervision(list []proto.Session) {
	s.fleet.rep.mu.RLock()
	fleetinventory.ProjectSupervision(list, s.fleet.rep.originWork, s.fleet.rep.sessions)
	s.fleet.rep.mu.RUnlock()
}
