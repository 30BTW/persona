package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/db"
)

// An unlisted conversation has no current inventory revision and no periodic history sweep.
// Check its opaque generation on demand. Readers can use the new export immediately while
// its pages replace the previously stored generation, starting at sequence zero.
func (s *Service) archivedAgyChanged(ctx context.Context, st conversationHistoryStore, h *db.ConversationHistory) bool {
	if !agyHistorySession(h.SessionID) || ctx.Value(frozenSegmentReadKey{}) != nil || s.historyMachineOffline(ctx, h.MachineID) {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, historyDurableReadTimeout)
	defer cancel()
	probe, err := s.historySharedRead(probeCtx, h.MachineID, map[string]any{
		"session_id": h.SessionID, "before_seq": 1, "limit": 1, "lazy_images": true,
	})
	if err != nil || probe.History == "" || probe.History == h.History {
		return false
	}
	s.history.archiveSync.DoChan(h.MachineID+"\x00"+h.SessionID+"\x00"+probe.History, func() (any, error) {
		live, _ := devicelist.LiveContext(ctx)
		syncCtx, stop := context.WithTimeout(context.WithoutCancel(live), histguard.ReadTimeout)
		defer stop()
		cancelOnShutdown := context.AfterFunc(s.runCtx(), stop)
		defer cancelOnShutdown()
		err := s.retainArchivedHistory(syncCtx, st, h, probe.History)
		if err != nil && syncCtx.Err() == nil && !errors.Is(err, db.ErrConversationHistoryChanged) && !isConversationDeletedErr(err) {
			s.logf("assistant: refresh archived history: %v", err)
		}
		return nil, err
	})
	return true
}

// Retain only pages of the generation the reader observed. The first write is fenced against
// the old generation. Subsequent writes are fenced against the replacement. A stopped repair
// leaves only the coverage actually read, so later ordinary reads can fill the remaining ranges.
func (s *Service) retainArchivedHistory(ctx context.Context, st conversationHistoryStore, h *db.ConversationHistory, generation string) error {
	previous := *h
	after := 0
	for ctx.Err() == nil {
		page, err := s.historyAfter(ctx, h.MachineID, h.SessionID, after)
		if err != nil {
			return err
		}
		if page.History != generation {
			return db.ErrConversationHistoryChanged
		}
		next := page.endSeq()
		if page.MoreAfter && next <= after {
			return errors.New("runtime history cursor did not advance")
		}
		p := historyParams{SessionID: h.SessionID, After: &after, LazyImages: true}
		if err := s.historyRemember(ctx, st, h.MachineID, h.SessionID, &previous, p, page, 0); err != nil || !page.MoreAfter {
			return err
		}
		previous.History = generation
		after = next
	}
	return ctx.Err()
}
