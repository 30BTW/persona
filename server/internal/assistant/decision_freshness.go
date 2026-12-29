package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func hydrateTodoFreshness(ctx context.Context, st Store, list []listedTodo, selected map[string]bool, now time.Time) {
	reader, _ := st.(overviewdigest.LifecycleReader)
	overviewdigest.HydrateDecisionFreshness(ctx, reader, selected, now, len(list), func(i int) (string, bool, *assistantwire.TodoLifecycle, assistantwire.DecisionCheck, time.Time, bool) {
		row := &list[i]
		var check assistantwire.DecisionCheck
		if row.Ask != nil {
			check = row.Ask.SourceCheck
		}
		since, waiting := todoDecisionWaitingSince(*row)
		return row.ID, row.DoneAt == nil, &row.TodoLifecycle, check, since, waiting
	})
}

// todoDecisionWaitingSince is when a row's current owner wait began, mirroring the web Overview's
// decisionSinceAt: the ask's asked_at, the latest supervision review, else creation for an ask to-do.
// false means the row is not an owner decision/verification row.
func todoDecisionWaitingSince(t listedTodo) (time.Time, bool) {
	if a := t.Ask; a != nil && !a.AskedAt.IsZero() {
		return a.AskedAt, true
	}
	if t.Supervision != nil {
		for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
			if at := t.Supervision.Reviews[i].At; !at.IsZero() {
				return at, true
			}
		}
	}
	if isAskTodo(t.ID) {
		return t.CreatedAt, true
	}
	return time.Time{}, false
}
