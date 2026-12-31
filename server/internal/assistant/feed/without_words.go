package feed

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// withoutWords is a store whose records of cards that a blocked bot still waits on have only what is told of such a card (#51007).
type withoutWords struct {
	InteractionStore
	outgoing func(proto.Interaction) proto.Interaction
}

// WithoutWords is st with the record of a card that is pending, or was taken down while its bot was blocked (db.EndedByInOrca), as
// outgoing lets anybody outside have the card. The record of any other card is as it is kept, and so is this one once the bot is not
// blocked.
func WithoutWords(st InteractionStore, outgoing func(proto.Interaction) proto.Interaction) InteractionStore {
	return withoutWords{st, outgoing}
}

func (s withoutWords) told(recs []db.InteractionRecord) []db.InteractionRecord {
	recs = slices.Clone(recs)
	for i, rec := range recs {
		if rec.Status == "pending" || rec.EndedBy == db.EndedByInOrca {
			recs[i].Interaction = s.outgoing(rec.Interaction)
		}
	}
	return recs
}

func (s withoutWords) Interactions(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error) {
	recs, err := s.InteractionStore.Interactions(ctx, machine, session, limit)
	return s.told(recs), err
}

// InteractionsPage is interactionPager's, an error for a store that does not page.
func (s withoutWords) InteractionsPage(ctx context.Context, q db.InteractionQuery) (db.InteractionPage, error) {
	pager, ok := s.InteractionStore.(interactionPager)
	if !ok {
		return db.InteractionPage{}, errNoTable
	}
	page, err := pager.InteractionsPage(ctx, q)
	page.Records = s.told(page.Records)
	return page, err
}
