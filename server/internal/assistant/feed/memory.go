package feed

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Memory is the manager's storeless conversation feed and the per-day keys that
// serialize Today card writes. Both tables are allocated on first write; the
// zero value is ready to use. The dynamic table and its lock stay private:
// callers read and write the feed only through the named operations below.
type Memory struct {
	mu    sync.Mutex
	items map[string][]assistantwire.FeedItem

	// daysMu guards days. It is released before a key's own mutex is taken.
	daysMu sync.Mutex
	days   map[string]*dayLock
}

// copyBody detaches an item from the table's Body bytes, so callers cannot
// mutate a stored card through a returned value.
func copyBody(it assistantwire.FeedItem) assistantwire.FeedItem {
	it.Body = slices.Clone(it.Body)
	return it
}

// Append stores it under its conversation. once dedupes by item ID; a dismissed
// draft is fenced across conversations. The boolean results are fresh and
// proceed: a fenced draft returns (true, false), a duplicate (false, false),
// and a stored item (true, true). It performs no I/O.
func (m *Memory) Append(it assistantwire.FeedItem, once bool) (fresh, proceed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string][]assistantwire.FeedItem{}
	}
	if it.Kind == feedMessage && m.duplicateDismissedDraftLocked(it) {
		return true, false
	}
	if once && slices.ContainsFunc(m.items[it.Conversation], func(have assistantwire.FeedItem) bool {
		return have.ID == it.ID
	}) {
		return false, false
	}
	m.items[it.Conversation] = append(m.items[it.Conversation], copyBody(it))
	return true, true
}

// duplicateDismissedDraftLocked reports an earlier dismissed card for the same
// inbox message. Caller holds m.mu. Comparison spans conversations and uses the
// task's progress version only when the incoming card carries one.
func (m *Memory) duplicateDismissedDraftLocked(card assistantwire.FeedItem) bool {
	var next assistantwire.MessageCard
	_ = json.Unmarshal(card.Body, &next)
	for _, list := range m.items {
		for _, old := range list {
			if old.Kind != feedMessage || old.Ref != card.Ref || CardDismissalID(old) == "" {
				continue
			}
			var b assistantwire.MessageCard
			_ = json.Unmarshal(old.Body, &b)
			if b.TodoID == next.TodoID && b.MessageVersion == next.MessageVersion &&
				(next.ProgressVersion == "" || b.ProgressVersion == next.ProgressVersion) {
				return true
			}
		}
	}
	return false
}

// DecideDraft applies the user's draft decision to the same card body. Undo
// (when the decision supersedes an earlier dismissal) first fences a newer
// message draft on the same reference; then the exact ID and body must still
// match. It returns false when the draft was replaced, is missing, or is
// expired. It never broadcasts.
func (m *Memory) DecideDraft(before assistantwire.FeedItem, body json.RawMessage, undo bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if undo {
		for _, it := range m.items[before.Conversation] {
			if it.Kind == feedMessage && it.Ref == before.Ref &&
				(it.At.After(before.At) || it.At.Equal(before.At) && it.ID > before.ID) {
				return false
			}
		}
	}
	for i, it := range m.items[before.Conversation] {
		if it.ID == before.ID && string(it.Body) == string(before.Body) {
			it.Body = slices.Clone(body)
			m.items[before.Conversation][i] = it
			return true
		}
	}
	return false
}

// RecordReviewNotice appends the closed-review notice already built by the
// caller's transaction to the storeless feed. It neither dedupes nor
// broadcasts; the caller returns the broadcast in its post-commit action.
func (m *Memory) RecordReviewNotice(it assistantwire.FeedItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string][]assistantwire.FeedItem{}
	}
	m.items[it.Conversation] = append(m.items[it.Conversation], copyBody(it))
}

// Find returns the item with id from any conversation and a detached body.
// It reports false when absent.
func (m *Memory) Find(id string) (assistantwire.FeedItem, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, list := range m.items {
		for _, it := range list {
			if it.ID == id {
				return copyBody(it), true
			}
		}
	}
	return assistantwire.FeedItem{}, false
}

// History returns the wanted items of one conversation in feed order, with
// detached bodies. Missing IDs are not invented.
func (m *Memory) History(conversation string, ids []proto.FeedID) []assistantwire.FeedItem {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[string(id)] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []assistantwire.FeedItem
	for _, it := range m.items[conversation] {
		if want[it.ID] {
			out = append(out, copyBody(it))
		}
	}
	return out
}

// LastActivity returns the latest item time per missing conversation, using
// strict After against the zero time, so absent conversations stay absent.
func (m *Memory) LastActivity(missing []string) map[string]time.Time {
	out := make(map[string]time.Time, len(missing))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range missing {
		for _, it := range m.items[id] {
			if it.At.After(out[id]) {
				out[id] = it.At
			}
		}
	}
	return out
}

// ConversationsAbout lists the conversations holding items about each ref of
// the given kinds, deduplicated per ref.
func (m *Memory) ConversationsAbout(ids, kinds []string) map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for _, list := range m.items {
		for _, it := range list {
			if slices.Contains(ids, it.Ref) && slices.Contains(kinds, it.Kind) &&
				!slices.Contains(out[it.Ref], it.Conversation) {
				out[it.Ref] = append(out[it.Ref], it.Conversation)
			}
		}
	}
	return out
}

// Timeline returns the newest items about id of kinds, newest first, capped at
// limit. The table is read under m.mu; ordering and the cap run after release.
func (m *Memory) Timeline(id string, kinds []string, limit int) []assistantwire.FeedItem {
	m.mu.Lock()
	var items []assistantwire.FeedItem
	for _, list := range m.items {
		for _, it := range list {
			if it.Ref == id && slices.Contains(kinds, it.Kind) {
				items = append(items, copyBody(it))
			}
		}
	}
	m.mu.Unlock()
	slices.SortFunc(items, func(a, b assistantwire.FeedItem) int {
		return cmp.Or(b.At.Compare(a.At), strings.Compare(b.ID, a.ID))
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

// Since returns the kept items changed strictly after since: by their own time,
// a plan card by its plan's last change, and a message card by its send or
// dismissal change time. The plan join runs under m.mu, as the former combined
// scan did. Bodies of kept items are copied before the lock is released.
func (m *Memory) Since(plans *records.Plans, conversation string, since time.Time) []assistantwire.FeedItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []assistantwire.FeedItem
	for _, it := range plans.Feed(m.items[conversation], func(it assistantwire.FeedItem, planAt *time.Time, _ bool) bool {
		at, changed := CardSentAt(it), CardChangedAt(it)
		return it.At.After(since) || it.Kind == feedPlan && planAt != nil && planAt.After(since) ||
			it.Kind == feedMessage && (at != nil && at.After(since) || changed != nil && changed.After(since))
	}) {
		out = append(out, copyBody(it))
	}
	return out
}

// Window is one kept-feed read: a paged cursor, or the (After, Before] open
// interval.
type Window struct {
	cursor *feedwindow.Cursor
	after  time.Time
	before time.Time
}

// Window selects the kept cards for a page or an open-cards read. A non-nil
// Cursor follows the cursor and the feed window and returns no open-plan map;
// otherwise it applies the (After, Before] interval and returns the open state
// per plan ref. The plan join runs under m.mu; matched bodies are copied.
func (m *Memory) Window(plans *records.Plans, conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var openPlans map[string]bool
	if w.cursor == nil {
		openPlans = map[string]bool{}
	}
	var out []assistantwire.FeedItem
	for _, it := range plans.Feed(m.items[conversation], func(it assistantwire.FeedItem, planAt *time.Time, open bool) bool {
		return w.keep(it, planAt, open, openPlans)
	}) {
		out = append(out, copyBody(it))
	}
	return out, openPlans
}

// keep is the single predicate behind paged and open feed reads. In cursor mode
// it follows the cursor and the window's own bounds; otherwise it applies the
// (After, Before] interval and records whether the item's plan is open.
func (w Window) keep(it assistantwire.FeedItem, planAt *time.Time, open bool, openPlans map[string]bool) bool {
	if w.cursor != nil {
		return w.cursor.Follows(it.At, it.ID) && inFeedWindow(it, *w.cursor, planAt)
	}
	if it.At.After(w.after) && !it.At.After(w.before) {
		if openPlans != nil {
			openPlans[it.Ref] = open
		}
		return true
	}
	return false
}
