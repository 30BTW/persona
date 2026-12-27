package askround

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/db"
)

type lifecycleRows []db.TodoLifecycleColumns

func (r lifecycleRows) ListOpenTodoLifecycle(context.Context) ([]db.TodoLifecycleColumns, error) {
	return r, nil
}

func TestQuestionToolsUseSourceVerdict(t *testing.T) {
	const id = "todo_ask_case"
	now := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	rows := overviewdigest.LifecycleRows(t.Context(), lifecycleRows{{ID: id, LifecycleState: db.ItemLifecycleNeedsRecheck}})
	a := AskTodo{TodoID: id, AskedAt: now.Add(-4 * 24 * time.Hour)}
	check := &askroundwire.AskRecheck{At: now, Outcome: askroundwire.RecheckValid, Basis: "private note"}
	expect := func(at time.Time, done, reopened *time.Time, want string, checked bool) {
		t.Helper()
		book := toolLifecycle{rows: rows, asks: map[string]AskTodo{id: a}}
		for _, line := range []string{book.ListNote(id, done, reopened, at), AskTodoGetText(a, true, rows[id], time.UTC, time.RFC3339, done, reopened, at)} {
			if !strings.Contains(line, "lifecycle_state: needs_recheck") || strings.Contains(line, "private note") || strings.Contains(line, "source_checked_at:") != checked ||
				strings.Contains(line, "decision_freshness:") != (want != "") || !strings.Contains(line, want) {
				t.Fatalf("want %q, got %s", want, line)
			}
		}
	}
	expect(now, nil, nil, "recheck (needs_recheck_age)", false)
	a.Recheck = check
	expect(now, nil, nil, "current (source_valid)", true)
	expect(now.Add(24*time.Hour), nil, nil, "recheck (source_check_due)", true)
	expect(now, nil, &now, "recheck (needs_recheck_age)", false)
	expect(now, &now, nil, "", false)
	check.Outcome = askroundwire.RecheckUnknown
	expect(now, nil, nil, "recheck (source_unknown)", true)
}
