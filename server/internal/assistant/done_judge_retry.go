package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const taskDoneRecoveryInterval = 15 * time.Minute

func (s *Service) retryFailedTaskJudgment(ctx context.Context, t Todo, e turns.TaskTurn, row proto.Session) {
	if !s.failedJudgmentCurrent(ctx, t, e) {
		return
	}
	items, read := s.lastTurnItems(ctx, row.MachineID, row.SessionID)
	end, closed := turnEndForSession(row, items)
	if !read || !(closed && (e.Of(row, end) || e.SameUnnamed(row, items, end)) ||
		!closed && e.Key == "" && e.SameRow(row)) {
		s.tasks.turns.DeferProbe(ctx, t.ID, e)
		return
	}
	s.autoFinishTaskMode(ctx, t, e.Work, true, false, &e)
}

func (s *Service) failedJudgmentCurrent(ctx context.Context, t Todo, expected turns.TaskTurn) bool {
	if !s.judgmentRunCurrent(ctx, t.ID, expected.Judged.Run) {
		return false
	}
	current, ok := s.todoNow(t.ID)
	if !ok || current.Supervision == nil || current.DoneAt != nil ||
		current.Phase == assistantwire.TaskPhaseWaiting || !sameTaskRuntime(t, current) ||
		current.Supervision.Supervisor != t.Supervision.Supervisor {
		return false
	}
	var linked bool
	for _, a := range current.Agents {
		if !a.Active() {
			continue
		}
		if a.LinkedAt.After(expected.Judged.At) {
			return false
		}
		linked = linked || a.MachineID == expected.Machine && a.SessionID == expected.Session
	}
	if !linked {
		return false
	}
	switch current.Supervision.StateOf(current) {
	case "", todobook.ReviewRework:
	default:
		return false
	}
	for _, review := range current.Supervision.Reviews {
		if !review.At.Before(expected.Judged.At) {
			return false
		}
	}
	return s.tasks.turns.JudgmentCurrent(ctx, t.ID, expected)
}

func (s *Service) completionFallbackReport(ctx context.Context, t Todo, work time.Time) (string, []string) {
	v := t.Supervision
	if v.UpdatedAt.After(work) {
		work = v.UpdatedAt
	}
	if t.ReopenedAt != nil && t.ReopenedAt.After(work) {
		work = *t.ReopenedAt
	}
	if p := v.Progress; p != nil && !p.At.Before(work) {
		if p.Kind != upReportDone {
			return "", nil
		}
		if p.Detail != "" {
			return p.Detail, slices.Clone(p.Evidence)
		}
		return p.Text, slices.Clone(p.Evidence)
	}
	items, err := s.rawFeed(ctx, v.Supervisor, work)
	if err != nil {
		return "", nil
	}
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Kind != feedReport || item.Ref != t.ID {
			continue
		}
		var report reportBody
		if json.Unmarshal(item.Body, &report) == nil && report.Kind == upReportDone {
			return report.Text, report.Evidence
		}
		break
	}
	return "", nil
}
