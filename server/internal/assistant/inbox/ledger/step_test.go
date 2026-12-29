package ledger

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// A step sees what the running round started and has not let in: without it, one thing would start two items.
func TestStepCountsTheRunningRound(t *testing.T) {
	b, _, _ := loaded(t, &item{ID: "kept", Source: "chat"})
	b.change(func() { b.BeginRound(false).Stage(&item{ID: "started", Source: "chat"}, "chat") })
	b.Step(func(s *Step) {
		seen := map[string]bool{}
		s.Each(func(it *record.InboxItem) { seen[it.ID] = true })
		open, _ := s.Threads(func(it *record.InboxItem) (string, bool) { return it.ID, true }, nil).OpenFor("started")
		if !seen["kept"] || !seen["started"] || !s.Has("started") || open == nil {
			t.Errorf("each %v, has %v, by thread %v", seen, s.Has("started"), open)
		}
		if s.Item("started") != nil {
			t.Error("the Inbox has the item already")
		}
	})
}
