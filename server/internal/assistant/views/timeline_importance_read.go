package views

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- the timeline's importance: its eligibility and what it reads of a conversation's history ----

const (
	timelineImportanceReadPages = 10
	timelineImportanceReadLimit = 200
)

// TimelineHistoryStore is the durable conversation history the timeline importance reader and highlight metadata
// read. The root supplies the durable-history store with its enablement gate (durablehistory.Component.DB).
type TimelineHistoryStore interface {
	ConversationHistory(ctx context.Context, machine, session string) (*db.ConversationHistory, error)
	ConversationItems(ctx context.Context, machine, session, history string, fromSeq, throughSeq, limit int, lazyImages bool) ([]logwire.Item, error)
	ConversationItem(ctx context.Context, machine, session, history, itemID string) (*logwire.Item, error)
}

type timelineItemMetaStore interface {
	ConversationItemMeta(ctx context.Context, machine, session, history string, ids []string) (map[string]db.ConversationItemSummary, error)
}

type timelineLiveItemsParams struct {
	Session    wireids.SessionID `json:"session_id"`
	Turns      int               `json:"turns"`
	LazyImages bool              `json:"lazy_images"`
}

type timelineLiveItemsReply struct {
	History string       `json:"history"`
	Items   []proto.Item `json:"items"`
}

// timelineImportanceEligible is the timeline importance judge's own eligibility rule: an Assistant conversation that
// has left its starting state, or any live logical conversation.
func (c *Component) timelineImportanceEligible(ctx context.Context, machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	if sess, ok := c.host.DecoratedSession(machine, sid); ok {
		return sess.Assistant && !sess.Starting
	}
	if sess, ok := c.host.Session(ctx, machine, sid); ok {
		return sess.Assistant && !sess.Starting
	}
	if lst, ok := c.host.Store().(logicalhistory.LogicalConversationStore); ok {
		if conv, err := lst.LogicalConversation(ctx, machine, sid); err == nil && conv != nil && !conv.Deleted {
			return true
		}
	}
	return false
}

func (c *Component) readTimelineImportanceItems(ctx context.Context, machine, sid, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool) {
	if lst, ok := c.host.Store().(logicalhistory.LogicalConversationStore); ok {
		if conv, err := lst.LogicalConversation(ctx, machine, sid); err == nil && conv != nil && !conv.Deleted && len(logicalhistory.VisibleSegments(conv)) > 0 {
			if wantHistory != "" && conv.History != wantHistory {
				return "", nil, false
			}
			items, ok := c.readLogicalTailItems(ctx, conv, wantTurns)
			if ok && len(items) > 0 {
				return conv.History, items, true
			}
		}
	}
	if st := c.host.TimelineHistory(ctx); st != nil {
		if h, err := st.ConversationHistory(ctx, machine, sid); err == nil && h != nil && h.History != "" && h.TailSeq != nil && *h.TailSeq > 0 {
			if wantHistory != "" && h.History != wantHistory {
				return "", nil, false
			}
			items, ok := readPhysicalTailItems(ctx, st, h.MachineID, h.SessionID, h.History, *h.TailSeq, wantTurns)
			if ok && len(items) > 0 {
				return h.History, items, true
			}
		}
	}
	if !allowLiveFallback {
		return "", nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var res timelineLiveItemsReply
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, timelineLiveItemsParams{
		Session:    wireids.SessionID(sid),
		Turns:      max(wantTurns, 3),
		LazyImages: true,
	}, &res); err != nil {
		return "", nil, false
	}
	if res.History == "" || (wantHistory != "" && res.History != wantHistory) {
		return "", nil, false
	}
	return res.History, res.Items, len(res.Items) > 0
}

func (c *Component) readLogicalTailItems(ctx context.Context, conv *db.LogicalConversation, wantTurns int) ([]proto.Item, bool) {
	var chunks [][]proto.Item
	var before *int
	turnsSeen := 0
	for pageIdx := 0; pageIdx < timelineImportanceReadPages; pageIdx++ {
		pageItems, hasMore, err := c.host.LogicalTimelinePage(ctx, conv, before, timelineImportanceReadLimit)
		if err != nil || len(pageItems) == 0 {
			break
		}
		chunks = append(chunks, pageItems)
		turnsSeen += countGenuineUserTurns(pageItems)
		if !hasMore || turnsSeen >= wantTurns {
			break
		}
		firstSeq := pageItems[0].Seq
		if firstSeq <= 1 || (before != nil && firstSeq >= *before) {
			break
		}
		next := firstSeq
		before = &next
	}
	if len(chunks) == 0 {
		return nil, false
	}
	slices.Reverse(chunks)
	total := 0
	for _, ch := range chunks {
		total += len(ch)
	}
	all := make([]proto.Item, 0, total)
	for _, ch := range chunks {
		all = append(all, ch...)
	}
	return all, true
}

func readPhysicalTailItems(ctx context.Context, st TimelineHistoryStore, machine, sid, history string, tailSeq, wantTurns int) ([]proto.Item, bool) {
	var chunks [][]proto.Item
	through := tailSeq
	turnsSeen := 0
	for pageIdx := 0; pageIdx < timelineImportanceReadPages && through > 0; pageIdx++ {
		rows, err := st.ConversationItems(logread.WithHistoryPageSource(ctx, logread.HistoryPageSourceTailItems()), machine, sid, history, 0, through, timelineImportanceReadLimit, true)
		if err != nil || len(rows) == 0 {
			break
		}
		chunk := make([]proto.Item, 0, len(rows))
		for _, row := range rows {
			chunk = append(chunk, row.Item)
		}
		chunks = append(chunks, chunk)
		turnsSeen += countGenuineUserTurns(chunk)
		firstSeq := chunk[0].Seq
		if len(rows) < timelineImportanceReadLimit || firstSeq <= 1 || turnsSeen >= wantTurns {
			break
		}
		through = firstSeq - 1
	}
	if len(chunks) == 0 {
		return nil, false
	}
	slices.Reverse(chunks)
	total := 0
	for _, ch := range chunks {
		total += len(ch)
	}
	all := make([]proto.Item, 0, total)
	for _, ch := range chunks {
		all = append(all, ch...)
	}
	return all, true
}

func countGenuineUserTurns(items []proto.Item) int {
	positions := transcript.UserInputPositionsWithHighlights(items, true, nil, nil)
	n := 0
	for _, p := range positions {
		if p.Origin == "" {
			n++
		}
	}
	return n
}

// timelineImportanceFingerprint asks the models owner for the timeline purpose binding fingerprint that judgments
// are cached by.
func (c *Component) timelineImportanceFingerprint(ctx context.Context) (string, error) {
	return c.host.PurposeModelFingerprint(ctx, models.PurposeTimelineImportance)
}

func (c *Component) loadHighlightItemMeta(ctx context.Context, machine, session, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	st := c.host.TimelineHistory(ctx)
	if st == nil {
		return nil
	}
	// Resolve logical conversations across their visible segments if present.
	if lst, ok := c.host.Store().(logicalhistory.LogicalConversationStore); ok {
		if conv, err := lst.LogicalConversation(ctx, machine, session); err == nil && conv != nil && len(logicalhistory.VisibleSegments(conv)) > 0 {
			return c.loadLogicalHighlightItemMeta(ctx, st, conv, inputs, stars)
		}
	}
	return loadPhysicalHighlightItemMeta(ctx, st, machine, session, history, collectMetaIDs(inputs, stars))
}

func (c *Component) loadLogicalHighlightItemMeta(ctx context.Context, st TimelineHistoryStore, conv *db.LogicalConversation, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	ids := collectMetaIDs(inputs, stars)
	if len(ids) == 0 {
		return nil
	}
	out := map[string]db.ConversationItemSummary{}
	for _, seg := range logicalhistory.HistorySegments(conv, false) {
		var segIDs []string
		rawToPublic := map[string]string{}
		for _, id := range ids {
			if itemID, ok := seg.SourceItemID(id); ok {
				segIDs = append(segIDs, itemID)
				rawToPublic[itemID] = id
			}
		}
		if len(segIDs) == 0 {
			continue
		}
		found := loadPhysicalHighlightItemMeta(ctx, st, seg.MachineID, seg.SessionID, "", segIDs)
		for rawID, summary := range found {
			if seg.FrozenEnd != nil && summary.Seq > *seg.FrozenEnd {
				continue
			}
			publicSeq, err := logread.Seq(seg, summary.Seq)
			if err != nil {
				continue
			}
			summary.Seq = publicSeq
			if seg.Ordinal > 1 && summary.SourceFingerprint != "" && !strings.HasPrefix(summary.SourceFingerprint, "segment:") {
				summary.SourceFingerprint = seg.ItemID(summary.SourceFingerprint)
			}
			out[rawToPublic[rawID]] = summary
		}
	}
	return out
}

func loadPhysicalHighlightItemMeta(ctx context.Context, st TimelineHistoryStore, machine, session, history string, ids []string) map[string]db.ConversationItemSummary {
	if len(ids) == 0 {
		return nil
	}
	if history == "" {
		h, err := st.ConversationHistory(ctx, machine, session)
		if err != nil || h == nil || h.History == "" {
			return nil
		}
		history = h.History
	}
	if ms, ok := st.(timelineItemMetaStore); ok {
		if m, err := ms.ConversationItemMeta(ctx, machine, session, history, ids); err == nil {
			return m
		}
	}
	// Fallback for lightweight in-memory stores in unit tests.
	out := make(map[string]db.ConversationItemSummary, len(ids))
	for _, id := range ids {
		row, err := st.ConversationItem(ctx, machine, session, history, id)
		if err == nil && row != nil {
			out[id] = db.ConversationItemSummary{
				Seq:               row.Item.Seq,
				TS:                row.Item.TS,
				SourceFingerprint: row.Item.SourceFingerprint,
			}
		}
	}
	return out
}

func collectMetaIDs(inputs []proto.UserInputPosition, stars []saved.Star) []string {
	seen := make(map[string]bool, len(inputs)+len(stars))
	out := make([]string, 0, len(inputs)+len(stars))
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, pos := range inputs {
		add(pos.ID)
	}
	for _, star := range stars {
		add(star.Item)
	}
	return out
}
