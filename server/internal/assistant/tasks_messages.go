package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// ---- messages about a task ----

// messageCard puts the card into the conversation that opened the task (none when the task is gone or done).
func (s *Service) messageCard(ctx context.Context, itemID string, body MessageCard) {
	t, ok, err := s.todo(ctx, body.TodoID)
	if err != nil || !ok || t.DoneAt != nil || t.Origin == "" {
		return
	}
	body.ProgressVersion = s.draftProgressVersion(ctx, t)
	if _, err := s.appendFeedAt(ctx, t.Origin, feedMessage, itemID, body, time.Now()); err != nil {
		s.logf("task %s: message card: %v", body.TodoID, err)
	}
}

// draftProgressVersion changes with Agent output, not polling, read receipts or
// task-decision timestamps. Missing sessions fail closed: an offline Agent is not
// evidence of a new progress generation. No transcript text is exposed in the key.
func (s *Service) draftProgressVersion(ctx context.Context, t Todo) string {
	type progress struct {
		Machine, Session, Last, Activity string
		Rev                              int64
		ActivityAt                       int64
	}
	var rows []progress
	expected := 0
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			expected++
		}
	}
	agents := s.taskAgents(ctx, t)
	if len(agents) != expected {
		return ""
	}
	for _, a := range agents {
		r := progress{Machine: a.MachineID, Session: a.SessionID, Last: a.LastText, Activity: a.Activity, Rev: a.Rev}
		if a.ActivityAt != nil {
			r.ActivityAt = a.ActivityAt.UnixMicro()
		}
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b progress) int {
		return cmp.Or(cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Session, b.Session))
	})
	raw, _ := json.Marshal(rows)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

// markCardsSent records on the cards about an inbox item put in by at that its reply went out (text: what it said;
// empty: not known) and tells the clients (tell), which draw them sent; the cards it changed. The inbox says when a
// reply went out (replyInboxFrom).
func (s *Service) markCardsSent(ctx context.Context, itemID string, at time.Time, text string, tell bool) []assistantwire.FeedItem {
	at = at.UTC()
	patch, _ := json.Marshal(struct {
		SentAt time.Time `json:"sent_at"`
		Sent   string    `json:"sent,omitempty"`
	}{at, text})
	var out []assistantwire.FeedItem
	if st := s.store(); st == nil {
		out = s.tasks.memory.MarkSent(itemID, at, patch)
		if tell {
			for _, it := range out {
				s.broadcastFeedItem(ctx, it.Conversation, it)
			}
		}
		return out
	} else {
		items, err := feedwindow.MarkSentItems(ctx, st, feedMessage, itemID, at, patch, tell, s.broadcastFeedItem)
		if err != nil {
			s.logf("inbox %s: mark the cards sent: %v", itemID, err)
		}
		return append(out, items...)
	}
}

// settleCards restores a missing send time from the Inbox's send record. A source reply only files the draft.
func (s *Service) settleCards(ctx context.Context, items []assistantwire.FeedItem) {
	feed.SettleMessageCards(ctx, items, s.inboxSentAt, func(ctx context.Context, ref string, at time.Time) []assistantwire.FeedItem {
		return s.markCardsSent(ctx, ref, at, "", false)
	})
}

// fileCards adds filed_at to unsent message cards whose inbox item is filed (projected on read, never stored).
func (s *Service) fileCards(ctx context.Context, items []assistantwire.FeedItem) {
	feed.FileMessageCards(ctx, items, s.inboxFiledAt)
}

func (s *Service) broadcastFiledMessageCards(ctx context.Context, updates feed.FilingUpdate) {
	if err := feed.BroadcastFiledMessageCards(ctx, s.store(), updates, func(refs []string) []assistantwire.FeedItem {
		return s.tasks.memory.Unsent(refs)
	}, s.broadcastFeedItem); err != nil {
		s.logf("inbox: broadcast filed message cards: %v", err)
	}
}

// cardSent is whether card cardID, about inbox item itemID, says its reply went out ("Send" on the card sends once per
// card: sendFromCard).
func (s *Service) cardSent(ctx context.Context, cardID, itemID string) (bool, error) {
	card, err := s.feedItem(ctx, cardID)
	if err != nil {
		return false, err
	}
	if card != nil && card.Kind == feedMessage && card.Ref == itemID && feed.CardDismissalID(*card) != "" {
		return false, errDraftDismissed
	}
	return card != nil && card.Kind == feedMessage && card.Ref == itemID && feed.CardSentAt(*card) != nil, nil
}

// feedItem is one feed item by its id; nil when there is none.
func (s *Service) feedItem(ctx context.Context, id string) (*assistantwire.FeedItem, error) {
	st := s.store()
	if st == nil {
		it, ok := s.tasks.memory.Find(id)
		if !ok {
			return nil, nil
		}
		return &it, nil
	}
	r, err := st.FeedItem(ctx, id)
	if err != nil || r == nil {
		return nil, err
	}
	it := feedwindow.FeedItemOfRow(*r)
	return &it, nil
}

// activeTasks are the tasks going on, as the inbox's judge and AI twin see them.
func (s *Service) activeTasks(ctx context.Context) []prompts.InboxTask {
	var out []prompts.InboxTask
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && !t.Cancelled() }) {
		agents := s.taskAgents(ctx, t)
		task := snapshotTask(t, taskState(t, agents), agents, time.Now())
		out = append(out, prompts.InboxTask{ID: t.ID, Title: t.Title, State: task.State, Last: task.Last, Notes: clip(t.Notes, 1200)})
	}
	// The assistant's brief is capped and age-filtered; the task judge must see every open candidate.
	slices.SortFunc(out, func(a, b prompts.InboxTask) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
