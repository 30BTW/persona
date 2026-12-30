package record

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// DoneByTask is the done_by value a task-bridge filing records.
const DoneByTask = "task"

// KindGroup and KindMention are the stored item kinds that denote a group conversation.
const (
	KindGroup   = "group"
	KindMention = "mention"
)

// IsGroupChat reports whether the item is a group conversation, including older source rows that only carry the
// group flag on their source payload.
func (it *InboxItem) IsGroupChat() bool {
	return it.Kind == KindGroup || it.Kind == KindMention || it.Lark != nil && it.Lark.IsGroup
}

// RepliedDoneAt returns the done stamp when the item was filed by a reply and its sent chain entry sits at that same
// instant; otherwise nil.
func (it *InboxItem) RepliedDoneAt() *time.Time {
	if it.DoneAt != nil && it.DoneBy == "replied" && it.HasChainEventAt(ChainSent, *it.DoneAt) {
		return it.DoneAt
	}
	return nil
}

// ChatFeedTitle returns the item's display title when it belongs to the named chat feed, else "". The feed id is
// matched on the source payload or a chat tag; the caller clips the result.
func (it *InboxItem) ChatFeedTitle(feed string) string {
	if it.Lark != nil && it.Lark.FeedID == feed {
		return it.whereOrTitle()
	}
	if it.Connector != nil {
		for _, tag := range it.Connector.Tags {
			if tag.Key == connector.TagChat && tag.Value == feed {
				return it.whereOrTitle()
			}
		}
	}
	return ""
}

// whereOrTitle is the best display title field: the where line when present, else the title.
func (it *InboxItem) whereOrTitle() string {
	if it.Where != "" {
		return it.Where
	}
	return it.Title
}

// OwnSend reports whether the item's agent sent its last content (or the named last) from this manager.
func (it *InboxItem) OwnSend(last string) bool {
	a := it.Agent
	return a != nil && it.Handling != nil && a.SentOf != "" && a.SentOf == it.Last && (last == "" || it.HoldsLast(last))
}

// AtMeMention reports whether the source payload marks the item as an at-me mention.
func (it *InboxItem) AtMeMention() bool { return it.Lark != nil && it.Lark.AtMe }

// ReplyCoordinates returns the chat feed, the reply marker and the generic connector thread a reply lookup matches.
func (it *InboxItem) ReplyCoordinates() (feed, replyTo, connThread string) {
	if it.Lark != nil {
		feed, replyTo = it.Lark.FeedID, it.Lark.ReplyTo
	}
	if it.Connector != nil {
		connThread = it.Connector.Thread
	}
	return feed, replyTo, connThread
}

// IsHandledForUrgency reports whether the item is already dealt with: filed, read, answered by the owner, or its
// settlement recorded. A missing key is treated as handled (nothing urgent to surface).
func (it *InboxItem) IsHandledForUrgency() bool {
	return it.DoneAt != nil || it.Read || it.OwnerResponse != nil || it.SettledOf != ""
}

// QuarantineReleaseState reports whether an excluded item still has an active processing conversation (active) or
// queued agent work (pending) that the retroactive visibility quarantine must release.
func (it *InboxItem) QuarantineReleaseState() (active, pending bool) {
	a, h := it.Agent, it.Handling
	active = it.Open() && it.ExternalReview == nil && (h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) ||
		h == nil && a != nil && (a.State == AgentQueued || a.State == AgentRunning))
	pending = a != nil && (len(a.Pending) > 0 || a.Wake || a.Back != "" || a.RetryAfter != nil || !a.DebounceUntil.IsZero() || a.DeferredAt != nil || a.WakeSlot)
	return active, pending
}

// QuarantineDetach clears an item's processing conversation, its coordinates and queued wake state, so later tool calls
// cannot find an item the visibility boundary excluded. A handling with no conversation of its own keeps what it names.
func (it *InboxItem) QuarantineDetach() {
	if a := it.Agent; a != nil {
		a.Pending, a.Wake, a.Back, a.RetryAfter = nil, false, "", nil
		a.DeferredAt, a.WakeSlot = nil, false
		a.MachineID, a.SessionID = "", ""
		if it.Handling != nil {
			it.Handling.MachineID, it.Handling.SessionID = "", ""
		}
	}
}

// ReadContext builds the merged context text for a read projection: the item's own context plus the contexts of its
// merged members, cleaned by the shared helper.
func (it *InboxItem) ReadContext(members map[string]*InboxItem) string {
	segments := make([]inboxreconcile.MailContextSegment, 0, len(it.MergedFrom))
	for _, ref := range it.MergedFrom {
		member := members[ref.ID]
		if member == nil || member.Context == "" {
			continue
		}
		segments = append(segments, inboxreconcile.NewMailContextSegment(member.Context, member.SourcePreviewFromMail()))
	}
	return inboxreconcile.CleanMailContext(it.Context, segments, it.SourcePreviewFromMail())
}

// This file gives the book (package inbox/ledger) neutral names for the one-row decisions that touch stored fields
// whose names belong to a source or a flow. The record package is the long-lived exception the split design keeps for
// those stored names; the book itself must not name the source or the flow.

// PathByUser says a path was set by the user and must not be moved by a background pass.
const PathByUser = "user"

// PathSettingsKey is the stored setting key for the user's path grouping. It is the on-disk name and stays byte-identical.
const PathSettingsKey = "inbox_folders"

// NormalizePath keeps a path as it is stored: segments trimmed, inner spaces collapsed, control characters and empty /
// "." / ".." segments dropped, each segment clipped, at most the depth and byte limits. "" is no path.
func NormalizePath(s string) string { return assistantwire.NormalizeInboxFolder(s) }

// UserPath is the stored path the item is filed under.
func (it *InboxItem) UserPath() string { return it.Folder }

// ApplyUserPath is the user's move: path files the item there ("" in no path), nil hands it back to the background pass.
func (it *InboxItem) ApplyUserPath(path *string) {
	if path != nil {
		it.Folder, it.FolderBy = *path, PathByUser
		return
	}
	it.Folder, it.FolderBy, it.FolderOf = "", "", ""
}

// ApplyModelPath files the item where a model says it goes, and marks what it holds now as asked about even when that is
// no usable path.
func (it *InboxItem) ApplyModelPath(path string) {
	if f := NormalizePath(path); f != "" {
		it.Folder, it.FolderBy = f, FolderByModel
	}
	it.FolderOf = it.Last
}

// PlacedByUser says the user filed the item under a path by hand.
func (it *InboxItem) PlacedByUser() bool { return it.FolderBy == PathByUser && it.Folder != "" }

// RetitleMerged gives a merged row the title written for all its rows, and remembers the one it had before the first.
func (it *InboxItem) RetitleMerged(title string) {
	if it.MergeTitle == "" {
		it.PreMergeTitle, it.PreMergeTitleBy = it.Title, it.TitleBy
	}
	it.Title, it.TitleBy, it.MergeTitle = title, TitleByMerged, title
}

// VisibilityMatches evaluates only stored metadata against the configured visibility boundary. Explicit ids match
// groups and direct chats; the direct-chat switch fails closed when a verifiable type is missing.
func (it *InboxItem) VisibilityMatches(cfg *assistantwire.InboxVisibilityConfig) bool {
	if it == nil {
		return false
	}
	var feed string
	var group bool
	if it.Lark != nil {
		feed, group = it.Lark.FeedID, it.Lark.IsGroup
	}
	var tags []connector.Tag
	if it.Connector != nil {
		tags = it.Connector.Tags
	}
	return inboxview.VisibilityMatch(cfg, it.Source, it.Kind, it.Lark != nil, feed, group, it.Connector != nil, tags)
}

// IsVisibilityExcluded reports the persistent quarantine marker or the configured boundary.
func (it *InboxItem) IsVisibilityExcluded(cfg *assistantwire.InboxVisibilityConfig) bool {
	return it != nil && (it.VisibilityExcluded || it.VisibilityMatches(cfg))
}

// ChatTag is the (source, chat id) pair the item belongs to, for rule visibility.
func (it *InboxItem) ChatTag() (source, chatID string, ok bool) {
	if it == nil {
		return "", "", false
	}
	var tags []connector.Tag
	if it.Connector != nil {
		tags = it.Connector.Tags
	}
	var feed string
	hasChat := it.Lark != nil && it.Doc == nil && it.Moment == nil
	if hasChat {
		feed = it.Lark.FeedID
	}
	return inboxcontext.ChatTagOf(it.Source, tags, it.Connector != nil, feed, hasChat)
}

// ClearReplyVerdict drops the server-owned reply classification so a merged or re-judged row is classified again.
func (it *InboxItem) ClearReplyVerdict() {
	it.ReplyCategory, it.ReplyMode, it.ReplyClassifiedOf, it.ReplyPolicyRev = "", "", "", ""
	it.ReplyReviewed = false
	it.ReplyPolicy = nil
}

// ResetJudgment clears the last sorting stamp and the rule tier source so the row is judged again after a merge.
func (it *InboxItem) ResetJudgment() {
	it.TriagedAt, it.RuleOf = "", ""
}

// MuteSkipsSender reports whether a mute match must not use the sender tag for this item: an assigned owner bot's
// direct chat is matched by its chat, not its sender.
func (it *InboxItem) MuteSkipsSender() bool {
	return it.FromTrustedSource() && it.Connector != nil && it.Connector.OwnerAssigned
}

// PolicyTierApplies reports whether a policy that sets a tier may apply to the item: a main-chat hand-off is no request.
func (it *InboxItem) PolicyTierApplies() bool {
	return !(it.FromTrustedSource() && it.Kind == "bot_handoff")
}

// OwnerPromiseKeepsTwin reports whether a connector's owner promise keeps the item's handling theirs.
func (it *InboxItem) OwnerPromiseKeepsTwin() bool {
	return it.Connector != nil && it.Connector.OwnerPromise != nil
}

// AtomKey identifies the conversation atom an item belongs to, so related items across atoms are linked.
func (it *InboxItem) AtomKey() string {
	switch {
	case it.Group != nil:
		return it.Group.Connector + "\x00" + it.Group.Thread
	case it.Connector != nil:
		return it.Source + "\x00" + it.Connector.Thread
	case it.Mail != nil:
		return "mail\x00" + it.Mail.FolderKey() + "\x00" + it.Mail.Thread
	}
	return it.Source + "\x00" + MigratedThread(it)
}

// Relate lists two items of different atoms in each other's Related, capped. It reports whether it changed either.
func Relate(a, c *InboxItem) bool {
	if a == nil || c == nil || a == c || a.AtomKey() == c.AtomKey() {
		return false
	}
	var one, two bool
	a.Related, one = inboxcontext.AppendUniqueCapped(a.Related, 10, func(r InboxRelated) bool { return r.ID == c.ID }, InboxRelated{ID: c.ID, Title: c.Title, Source: c.Source})
	c.Related, two = inboxcontext.AppendUniqueCapped(c.Related, 10, func(r InboxRelated) bool { return r.ID == a.ID }, InboxRelated{ID: a.ID, Title: a.Title, Source: a.Source})
	return one || two
}

// OfAgentSession is the item an Agent session works on, nil when none names it.
func OfAgentSession(items map[string]*InboxItem, sessionID string) *InboxItem {
	it, _ := inboxautoagent.SelectItemByAgentSession(items, sessionID, func(o *InboxItem) (string, string, bool, time.Time) {
		if o == nil || o.Agent == nil {
			return "", "", false, time.Time{}
		}
		return o.ID, o.Agent.SessionID, o.Open(), o.UpdatedAt
	})
	return it
}

// ArchiveIDForTask returns the chain entry id that filed the item as the given task's archive, or "" when the item is
// not that task's archive. The task bridge owns the archive credential; the row only knows its chain.
func (it *InboxItem) ArchiveIDForTask(task string) string {
	if it.DoneAt == nil || it.DoneBy != DoneByTask {
		return ""
	}
	for _, e := range slices.Backward(it.Chain) {
		if e.Kind == ChainDone {
			if e.By == DoneByTask && e.At.Equal(*it.DoneAt) && e.Link != nil && e.Link.ID == task {
				return e.ID
			}
			break
		}
	}
	return ""
}

// ChainReplyInstruction returns the latest instructed reply on the chain, unless a confirmed or rejected entry ends it.
func ChainReplyInstruction(chain []InboxChainEntry) *InboxChainEntry {
	for i := len(chain) - 1; i >= 0; i-- {
		switch chain[i].Kind {
		case ChainConfirmed, ChainRejected:
			return nil
		case ChainInstructed:
			instruction := chain[i]
			return &instruction
		}
	}
	return nil
}

// TierChainNote returns the tier chain entry for the item and whether the chain does not already carry that text.
func (it *InboxItem) TierChainNote(lang i18n.Lang) (InboxChainEntry, bool) {
	e := TriagedEntry(lang, it)
	needs := inboxcontext.NeedsTriagedEntry(it.Chain, ChainTriaged, e.Text,
		func(c InboxChainEntry) string { return c.Kind },
		func(c InboxChainEntry) string { return c.Text })
	return e, needs
}

// Lean is a listed copy as a list asked with chain=last lists it (#4742): a done item keeps its newest chain entry and
// says how many it has. nil when the copy is listed the same either way.
func (it *InboxItem) Lean() *InboxItem {
	chain, count, ok := inboxview.LeanChain(it.DoneAt != nil, it.Chain)
	if !ok {
		return nil
	}
	l := *it
	l.Chain, l.ChainCount = chain, count
	return &l
}

// Viewed is what the item's associations are read by.
func (it *InboxItem) Viewed() inboxview.Item {
	var forward, agent string
	if it.TodoForward != nil {
		forward = it.TodoForward.TodoID
	}
	if it.Agent != nil {
		agent = it.Agent.TodoID
	}
	return inboxview.NewItem(it.ExternalPath, forward, agent).WithEntityContext(it.EntityContext())
}

func (it *InboxItem) ActivityThread() string {
	c := it.Connector
	return inboxcontext.ActivityThread(it.Kind, c.Thread, c.URL, c.Tags)
}

func (it *InboxItem) ForwardEnvelope(todoID, canonicalURL, matchKind, body string) string {
	author := strings.TrimSpace(it.Sender)
	if author == "" && it.Mail != nil {
		author = strings.TrimSpace(it.Mail.From.Email)
	}
	return inboxcontext.ForwardEnvelope(it.Source, it.ID, author, it.Title, body, todoID, canonicalURL, matchKind)
}
