package durablehistory

import (
	"context"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// durableTurnOriginBatchRows bounds each backward Postgres read when searching past a 2,000-row durable page
	// for the opening user input of a single huge turn.
	durableTurnOriginBatchRows = 2000
	// durableTurnOriginMaxBatches caps how far back durable history scans before failing closed.
	durableTurnOriginMaxBatches = 10
)

// durableTurnOrigin resolves TurnOrigin for a fresh, non-partial latest turns>0 page served from Postgres.
// When the opening user input is already inside items (and items starts at whole line boundaries, as ConversationItems
// guarantees), it extracts TurnOrigin directly without extra queries. When a single long turn exceeded the 2,000-row
// page cap, it walks backwards through covered stored rows in bounded batches to find the opening entry and every
// non-tool-result user item through the tail. Any gap, read error, or budget exhaustion fails closed (Complete=false).
func (c *Component) durableTurnOrigin(ctx context.Context, st PageStore, h *db.ConversationHistory, items []proto.Item, pageFrom, requestedFrom, rowsRead, limit int) *proto.TurnOrigin {
	if len(items) == 0 {
		return nil
	}
	// ConversationItems always returns whole sequence groups, so an opening entry at items[0] cannot have earlier
	// blocks on the same Seq before items[0]. When rowsRead < limit and pageFrom <= requestedFrom, items already
	// reaches the beginning of the conversation.
	reachedStart := pageFrom <= requestedFrom && rowsRead < limit
	if origin := transcript.ExtractTurnOrigin(items, reachedStart); origin != nil && origin.Complete {
		return origin
	}
	// If items wasn't capped (rowsRead < limit) and still had no opening entry, there is no earlier turn opener to find.
	if rowsRead < limit {
		return &proto.TurnOrigin{Complete: false}
	}
	// Walk backwards before items[0].Seq across covered durable history in bounded batches.
	if h == nil || h.History == "" || items[0].Seq <= requestedFrom+1 {
		return &proto.TurnOrigin{Complete: false}
	}
	read, cancel := c.DurableRead(logread.WithHistoryPageSource(ctx, logread.HistoryPageSourcePage()))
	defer cancel()

	var chunks [][]proto.Item
	// Keep only the current page items (already in ascending order).
	chunks = append(chunks, items)
	through := items[0].Seq - 1
	for batch := 0; batch < durableTurnOriginMaxBatches && through > requestedFrom; batch++ {
		if !logread.Covers(h.Coverage, requestedFrom, through) {
			// Coverage gap before the current turn: cannot prove what sits in the gap, fail closed.
			return &proto.TurnOrigin{Complete: false}
		}
		older, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, requestedFrom, through, durableTurnOriginBatchRows, true)
		if err != nil {
			c.historyDurableReadFailed(ctx, read, h, "turn origin", err)
			return &proto.TurnOrigin{Complete: false}
		}
		if len(older) == 0 {
			break
		}
		olderItems := make([]proto.Item, 0, len(older))
		for _, row := range older {
			olderItems = append(olderItems, historyItem(row, h))
		}
		chunks = append(chunks, olderItems)
		atStart := len(older) < durableTurnOriginBatchRows || olderItems[0].Seq <= requestedFrom+1
		// Check whether this batch contains the turn opener.
		if origin := extractCombinedTurnOrigin(chunks, atStart); origin != nil && origin.Complete {
			return origin
		}
		if atStart {
			return &proto.TurnOrigin{Complete: false}
		}
		through = olderItems[0].Seq - 1
	}
	return &proto.TurnOrigin{Complete: false}
}

func withoutTurnOriginImageData(origin *proto.TurnOrigin) *proto.TurnOrigin {
	if origin == nil {
		return nil
	}
	cp := origin.Clone()
	if cp.Opening != nil {
		stripped := proto.WithoutImageData([]proto.Item{*cp.Opening})
		cp.Opening = &stripped[0]
	}
	if len(cp.UserItems) > 0 {
		cp.UserItems = proto.WithoutImageData(cp.UserItems)
	}
	if len(cp.BriefItems) > 0 {
		cp.BriefItems = proto.WithoutImageData(cp.BriefItems)
	}
	return cp
}

func extractCombinedTurnOrigin(newestFirst [][]proto.Item, reachedStart bool) *proto.TurnOrigin {
	total := 0
	for _, ch := range newestFirst {
		total += len(ch)
	}
	combined := make([]proto.Item, 0, total)
	for i := len(newestFirst) - 1; i >= 0; i-- {
		combined = append(combined, newestFirst[i]...)
	}
	// Because ConversationItems always widens to whole Seq groups, combined begins on a whole line boundary.
	// Use ExtractTurnOrigin with reachedStart=true only when either we reached start OR the opening entry is
	// strictly past index 0; if the opening sits at index 0 of a whole-line batch, no earlier Seq can share its Seq.
	if origin := transcript.ExtractTurnOrigin(combined, true); origin != nil && origin.Complete {
		return origin
	}
	if reachedStart {
		return &proto.TurnOrigin{Complete: false}
	}
	return nil
}
