package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func botTargetOf(r *channel.Run) botTarget { return channelpace.BotTargetOf(r) }

func (s *Service) runProgress(r *channel.Run) assistantwire.RunProgress {
	waiting := s.runWaiting(r)
	v := s.runLiveView(r.ID)
	v.Waiting, v.Target = waiting, botTargetOf(r)
	return v
}

func (s *Service) runLiveView(id string) assistantwire.RunProgress {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[id]; p != nil {
		return p.notes.Snapshot(c.clock())
	}
	return assistantwire.RunProgress{Now: c.clock()}
}

func (s *Service) runWaiting(r *channel.Run) string {
	c := &s.chans
	c.mu.Lock()
	p := c.live[r.ID]
	if p == nil {
		c.mu.Unlock()
		return ""
	}
	receiptPending, from, queued, seen := r.ReceiptPending, p.from, p.queued, r.Seen
	hasActivity := len(p.items) > 0 || p.live != "" || p.notes.HasCalls()
	msgIDs := slices.Clone(r.MsgIDs)
	c.mu.Unlock()
	keptWaiting := false
	if !receiptPending && from == 0 && !queued && !seen && len(msgIDs) > 0 {
		keptWaiting, _, _ = s.keptMessages().RunMessageStatus(context.Background(), r.SessionID, msgIDs)
	}
	return channelpace.RunWaitingState(receiptPending, from, queued, seen, hasActivity, keptWaiting)
}
