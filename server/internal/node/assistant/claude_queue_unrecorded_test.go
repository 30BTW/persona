package assistant

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Without a journal, as on nodes that cannot lock one, queue changes still go in and failures are still told.
func TestClaudeQueueWithoutJournal(t *testing.T) {
	q := failureQueue("A", "B")
	if _, edited, err := q.p.EditQueue(t.Context(), []int{1, 0}, nil, ""); err != nil || !edited || !slices.Equal(q.tags, []string{"B", "A"}) {
		t.Fatalf("edited=%v err=%v queue=%v", edited, err, q.tags)
	}
	urgent := agentexec.ProcessInput{Text: "U", Content: tagged("U")}
	if _, err := q.p.WriteUrgent(t.Context(), urgent, ""); err != nil || !slices.Equal(q.tags, []string{"U", "B", "A"}) {
		t.Fatalf("err=%v queue=%v", err, q.tags)
	}
	q = failureQueue("A", "B")
	q.failAt, q.once = "A", true
	if _, _, err := q.p.EditQueue(t.Context(), []int{1, 0}, nil, ""); err == nil || !slices.Equal(q.tags, []string{"B"}) {
		t.Fatalf("a failed rewrite was not told: err=%v queue=%v", err, q.tags)
	}
}
