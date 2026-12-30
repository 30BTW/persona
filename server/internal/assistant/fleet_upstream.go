package assistant

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// upstreamSnapshotLine describes a gateway/upstream failure streak in the Agents page. The streak book and threshold
// live with the session list; the wording stays in the root.
func (s *Service) upstreamSnapshotLine(l i18n.Lang, machine string, c proto.Session) string {
	retrying := (c.Work != nil && !c.Work.WakeAt.IsZero()) || c.Loop != nil || c.TurnErrorResumes
	errText := clip(oneLine(c.TurnError), 120)
	if n := s.fleet.list.UpstreamAttempts(machine, c); n > 1 {
		if retrying {
			return workT(l, "upstream_unavailable_streak_retrying", i18n.Args{"n": n, "error": errText})
		}
		return workT(l, "upstream_unavailable_streak_stopped", i18n.Args{"n": n, "error": errText})
	}
	if retrying {
		return workT(l, "upstream_unavailable_retrying", i18n.Args{"error": errText})
	}
	return workT(l, "upstream_unavailable_stopped", i18n.Args{"error": errText})
}
