package ledger

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ObserveClean orders new evidence with activity publication.
func (b *Book) ObserveClean(ctx context.Context, url, head, base string, at time.Time) error {
	defer b.OneRound()()
	return inboxcontext.ObserveClean(ctx, b.core.Store(), url, head, base, at)
}

// RememberSuppression records the unattempted cursor before retiring its work.
func (b *Book) RememberSuppression(ctx context.Context, work assistantwire.ExternalInboxWork, it *record.InboxItem) error {
	defer b.OneRound()()
	return inboxcontext.RememberSuppression(ctx, b.core.Store(), work, it.Kind, it.Connector.URL, string(it.Connector.HeadOID), it.UpdatedAt)
}
