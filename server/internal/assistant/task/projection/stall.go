package projection

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// LastSessionProgress is the latest activity that the supervision timeout clock observes.
func LastSessionProgress(c proto.Session) time.Time {
	at := c.UpdatedAt
	advance := func(t time.Time) {
		if t.After(at) {
			at = t
		}
	}
	if c.ActivityAt != nil {
		advance(*c.ActivityAt)
	}
	for _, w := range c.Workflows {
		advance(w.StartedAt)
		advance(w.UpdatedAt)
		if !w.EndedAt.IsZero() {
			advance(w.EndedAt)
		}
		for _, a := range w.Agents {
			advance(a.StartedAt)
			advance(a.UpdatedAt)
			if !a.EndedAt.IsZero() {
				advance(a.EndedAt)
			}
		}
	}
	for _, a := range c.Subagents {
		if a.Running {
			advance(a.StartedAt)
		}
		advance(a.UpdatedAt)
	}
	for _, b := range c.Background {
		advance(b.StartedAt)
	}
	return at
}

// WorkflowRunning reads both versions of the workflow live status.
func WorkflowRunning(w proto.Workflow) bool {
	if w.Status != "" && w.Status != proto.WorkflowRunning {
		return false
	}
	return w.Running || w.Status == proto.WorkflowRunning
}

// AliveBackgroundWork reports whether c has live background work (running workflows, running subagents,
// unexpired monitors, or active non-waiting/non-stalled background tasks) that keeps it from being stalled or timed out.
func AliveBackgroundWork(c proto.Session, now time.Time) bool {
	for _, w := range c.Workflows {
		if WorkflowRunning(w) {
			return true
		}
	}
	for _, a := range c.Subagents {
		if a.Running {
			return true
		}
	}
	for _, t := range c.Background {
		switch t.Kind {
		case "workflow", "agent":
			return true
		case "monitor":
			if t.ExpiresAt != nil && t.ExpiresAt.After(now) {
				return true
			}
			if t.ExpiresAt == nil && !c.BackgroundWaiting && c.BackgroundStalledSince == 0 {
				return true
			}
		default:
			if !c.BackgroundWaiting && c.BackgroundStalledSince == 0 {
				return true
			}
		}
	}
	return false
}

// ForegroundStallSince is alert evidence from the node, still current in the
// task's session view. It does not participate in the supervision timeout clock.
func ForegroundStallSince(s *proto.Session, now time.Time) time.Time {
	since := s.ForegroundStalledSince.Time()
	if since.IsZero() || since.After(now) || s.Status != proto.StatusWorking || s.State != proto.StateWorking ||
		s.PaneID == "" || s.Starting || s.Assistant || s.IsSubagent || s.PendingInteractions != 0 ||
		s.BackgroundWorking || len(s.Background) > 0 || AliveBackgroundWork(*s, now) {
		return time.Time{}
	}
	children := s.Children()
	if children.Working > 0 || children.NeedsYou > 0 || children.SidesWorking > 0 || children.SidesNeedsYou > 0 {
		return time.Time{}
	}
	// The wire clock has whole-second precision. Allow progress recorded in
	// the same second as the initial static screen, which could precede it.
	stampEnd := since.Add(time.Second)
	if !s.UpdatedAt.Before(stampEnd) || s.ActivityAt != nil && !s.ActivityAt.Before(stampEnd) {
		return time.Time{}
	}
	return since
}
