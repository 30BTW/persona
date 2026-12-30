package assistant

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/proto"
)

// quiet_rows.go decorates the hub's device rows with the verdict the quiet book keeps in task/quiet.

// pruneGoneQuiet lets go of the verdicts and Stops of machine's sessions its node no longer lists (setSessions, on
// the node's own news of its list). The device list is read here, outside the book lock; the book applies the pruning.
func (s *Service) pruneGoneQuiet(machine string) {
	if s.devs == nil {
		return
	}
	s.tasks.quiet.PruneGone(machine, cmp.Or(s.tasks.timings.QuietMarkKeep, quiet.QuietMarkKeep),
		func(m string, seen func(proto.Session) bool) bool {
			_, ok := s.devs.SessionsWhere(m, func(c *proto.Session) bool { return seen(*c) })
			return ok
		})
}

// taskStretch is when task t's current stretch of work began, as settleTurn counts it (its since): when one of its
// agents last started a turn, or its creation when no start was heard (a hub restarted since).
func (s *Service) taskStretch(t Todo) time.Time {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return quiet.TaskStretch(t.ID, s.tasks.working, t.CreatedAt)
}
