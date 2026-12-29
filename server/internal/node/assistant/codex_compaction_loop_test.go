package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestCodexCompactionLoopRules(t *testing.T) {
	t.Run("two fruitless compactions stop the turn", func(t *testing.T) {
		var l CodexCompactionLoop
		l.NoteCompacted(false, "turn-1")
		if l.NoteRequest(173247, 124518, "turn-1", "small-131k") || l.StopReason() != "" {
			t.Fatal("one fruitless compaction stopped the turn")
		}
		l.NoteCompacted(false, "turn-1")
		if !l.NoteRequest(170533, 124518, "turn-1", "small-131k") {
			t.Fatal("two fruitless compactions did not stop the turn")
		}
		want := i18n.T(i18n.Default, "node-codex-assistant.compaction_loop_stopped")
		stop, model := l.EndTurn()
		if stop != want || model != "small-131k" || l.StopReason() != "" {
			t.Fatalf("EndTurn = (%q, %q), want (%q, small-131k)", stop, model, want)
		}
	})

	t.Run("compaction making room resets count and next turn counts afresh", func(t *testing.T) {
		var l CodexCompactionLoop
		step := func(turn string, input int64) bool {
			l.NoteCompacted(false, turn)
			return l.NoteRequest(input, 124518, turn, "small-131k")
		}
		if step("turn-1", 30000) || step("turn-1", 120000) || step("turn-1", 40000) || step("turn-1", 118000) {
			t.Fatal("compaction making room should not stop")
		}
		l.EndTurn()
		l.Reset()
		if step("turn-2", 119000) || l.StopReason() != "" {
			t.Fatal("new turn's first fruitless compaction should not stop")
		}
	})

	t.Run("large request without compaction is not a loop", func(t *testing.T) {
		var l CodexCompactionLoop
		for range 3 {
			if l.NoteRequest(123000, 124518, "turn-1", "small-131k") {
				t.Fatal("request without compaction treated as loop")
			}
		}
		if l.StopReason() != "" {
			t.Fatalf("unexpected stop reason %q", l.StopReason())
		}
	})
}
