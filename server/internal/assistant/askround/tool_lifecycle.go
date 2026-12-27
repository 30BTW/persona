package askround

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type toolLifecycle struct {
	rows map[string]overviewdigest.LifecycleSignals
	asks map[string]AskTodo
}

// ToolLifecycle snapshots the book once per list. No private source text goes
// into the verdict; the asker's existing private note is separate.
func ToolLifecycle(ctx context.Context, h Host, b *AskTodoBook) toolLifecycle {
	v := toolLifecycle{rows: OpenLifecycle(ctx, h)}
	b.Lock()
	defer b.Unlock()
	if LoadAskTodos(ctx, h, b) {
		v.asks = make(map[string]AskTodo, len(b.list))
		for _, a := range b.list {
			v.asks[string(a.TodoID)] = a
		}
	}
	return v
}

func (v toolLifecycle) ListNote(id string, done, reopened *time.Time, now time.Time) string {
	row := v.rows[id]
	return TodoListLifecycleNote(id, row.State()) + v.asks[id].sourceVerdict(row, done, reopened, now)
}

func (a AskTodo) sourceVerdict(row overviewdigest.LifecycleSignals, done, reopened *time.Time, now time.Time) string {
	if done != nil || a.AskedAt.IsZero() || !a.AnsweredAt.IsZero() || !a.DroppedAt.IsZero() || !a.AskerClosedAt.IsZero() || a.ByDefault {
		return ""
	}
	check := a.SourceCheck(reopened)
	group, reason := check.DecisionFreshness(assistantwire.OverviewLifecycleState(row.State()), overviewdigest.TimeValue(row.ExpiresAt()), a.AskedAt, true, now)
	line := "  decision_freshness: " + string(group)
	if reason != "" {
		line += " (" + reason + ")"
	}
	if at := check.CheckedAt(reason); !at.IsZero() {
		line += "; source_checked_at: " + at.Format(time.RFC3339)
	}
	if group == assistantwire.TodoFreshnessRecheck {
		line += "; verify the source before relying on this question"
	}
	return line + "\n"
}
