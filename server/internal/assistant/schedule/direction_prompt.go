package schedule

import (
	"context"
	"time"
)

// directionTaskPrompt builds a scheduled task's prompt, attaching the direction's unassigned to-dos when the task is
// recurring and its session is the direction's leader. The direction owner decides which to-dos are unassigned.
func (c *Component) directionTaskPrompt(ctx context.Context, t Task, due, now time.Time, loc *time.Location, manual, kb bool) string {
	if t.Repeat != RepeatOnce && c.direction.IsDirectionLeader(ctx, t.SessionID) {
		t.DirectionTodos = c.direction.UnassignedDirectionTodos(ctx, t.SessionID)
	}
	return TaskPrompt(t, due, now, loc, manual, kb, false)
}
