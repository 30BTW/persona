package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	autoArchiveEvery = 5 * time.Minute
	autoArchiveBatch = 20
)

func (s *Service) sessionLinks() archiveread.SessionLinks {
	in, active := s.todos.archiveInputs()
	return archiveread.BuildSessionLinks(in, active, taskapp.NormalizePRURL)
}

func (s *Service) autoArchiveHost() archiveread.SweepHost {
	return archiveread.SweepHost{
		Policy: func(ctx context.Context) archiveread.AutoArchivePolicy { return s.settings(ctx).Archiving.Policy() },

		TodosReady: s.todosLoaded,
		Links:      s.sessionLinks,
		Filed: func(ctx context.Context) (map[[2]string]bool, error) {
			return s.directionFiledSessions(ctx, s.settings(ctx))
		},
		Devices: func(ctx context.Context) []string {
			var ids []string
			for _, d := range s.devices(ctx) {
				if d.Reachable {
					ids = append(ids, d.ID)
				}
			}
			return ids
		},
		Sessions:  s.sessions,
		Canonical: s.canonical,
		Pinned:    func(m string) func(string) bool { return s.agentPrefs().PinnedMatcher(m) },
		Snoozed:   func(m string, c proto.Session, now time.Time) bool { return s.agentPrefs().IsSnoozed(m, c, now) },
		Target:    s.agentArchiveTarget,
		Archive: func(ctx context.Context, row proto.Session) error {
			return s.noteAgentArchive(withArchiveSource(ctx, &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed, Action: proto.ArchiveActionAutoClosed}), row, true)
		},
		Publish: func(m string) { s.publishList(m) },
		Logf:    s.logf,
	}
}

func (s *Service) autoArchiveCandidates(ctx context.Context, now time.Time) [][2]string {
	return archiveread.Candidates(ctx, now, s.autoArchiveHost())
}

func (s *Service) archiveClosedSessions(ctx context.Context, now time.Time) int {
	return archiveread.ArchiveClosed(ctx, now, autoArchiveBatch, s.autoArchiveHost())
}
