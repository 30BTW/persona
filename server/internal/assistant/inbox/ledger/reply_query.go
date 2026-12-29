package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReplyPreview returns a bounded single-line preview for replyTo in target from open, non-excluded items matching the
// channel's family, enforcing the visibility boundary fail closed and breaking ties deterministically by
// UpdatedAt descending, then ID ascending. It reads copies of the coordinates under the lock and never hands items out.
func (b *Book) ReplyPreview(channel, target, replyTo string, visCfg *assistantwire.InboxVisibilityConfig) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return inboxreconcile.SelectInboxReplyPreview(b.items, inboxcontext.OutboundChannelFamily(channel), target, replyTo,
		func(it *record.InboxItem) (id string, open bool, itemFamily string, excluded bool, feed, connThread, last, replyMarker, summary, contextText string, updatedAt time.Time) {
			if it == nil {
				return "", false, "", true, "", "", "", "", "", "", time.Time{}
			}
			feed, replyMarker, connThread = it.ReplyCoordinates()
			return it.ID, it.Open(), inboxcontext.OutboundChannelFamily(it.Source),
				b.VisibilityWithMembersExcludedLocked(it, visCfg),
				feed, connThread, it.Last, replyMarker, it.Summary, it.Context, it.UpdatedAt
		}, b.messageTarget)
}

// messageTarget normalizes a stored connector thread through the root's outbound thread grammar.
func (b *Book) messageTarget(thread string) string {
	if b.targets == nil {
		return ""
	}
	return b.targets.MessageTarget(thread)
}
