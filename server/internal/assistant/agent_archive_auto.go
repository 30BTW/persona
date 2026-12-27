package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxArchiveClosedDays    = archiveread.MaxArchiveClosedDays
	maxArchiveMergedPRHours = archiveread.MaxArchiveMergedPRHours
)

var (
	autoArchiveEvery = 5 * time.Minute
	autoArchiveBatch = 20
)

func (s *Service) archiveClosedAfter(ctx context.Context) time.Duration {
	return archiveread.ArchiveClosedAfter(s.settings(ctx).ArchiveClosedDays)
}

func (s *Service) sessionLinks() archiveread.SessionLinks {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	in := make([]archiveread.TodoLinkInput, 0, len(s.todos.todos))
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		facts := make([]archiveread.PRFactInput, 0, 1+len(t.OtherPRs))
		if t.PRStatus != nil {
			facts = append(facts, archiveread.PRFactInput{URL: t.PRStatus.URL, State: t.PRStatus.State, MergedAt: t.PRStatus.MergedAt, CheckedAt: t.PRStatus.CheckedAt})
		}
		for _, f := range t.OtherPRs {
			facts = append(facts, archiveread.PRFactInput{URL: f.URL, State: f.State, MergedAt: f.MergedAt, CheckedAt: f.CheckedAt})
		}
		agents := make([]archiveread.TodoAgentInput, 0, len(t.Agents))
		for _, a := range t.Agents {
			agents = append(agents, archiveread.TodoAgentInput{
				MachineID: a.MachineID, SessionID: a.SessionID,
				Review: a.Source == sourceReview, Released: a.ReleasedAt != nil, Dismissed: a.DismissedAt != nil,
			})
		}
		in = append(in, archiveread.TodoLinkInput{DoneAt: t.DoneAt, Facts: facts, URLs: append([]string{t.PRURL}, t.PRs...), Agents: agents})
	}
	active := make(map[[2]string]bool, len(s.todos.activeBySession))
	for key := range s.todos.activeBySession {
		active[key] = true
	}
	return archiveread.BuildSessionLinks(in, active, normalizePRKey)
}

func (s *Service) autoArchiveHost() archiveread.SweepHost {
	return archiveread.SweepHost{
		Policy: func(ctx context.Context) archiveread.AutoArchivePolicy {
			cfg := s.settings(ctx)
			return archiveread.PolicyFromSettings(cfg.ArchiveClosedDays, cfg.KeepOpenPRSessions, cfg.ArchiveMergedPRHours)
		},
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
