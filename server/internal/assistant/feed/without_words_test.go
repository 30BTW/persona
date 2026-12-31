package feed

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The record of a card that still waits, or was taken down while its bot was blocked, is served as the card is told. What ended before or
// had its answer is served as it is kept, and nothing that is kept changes.
func TestWithoutWords(t *testing.T) {
	rec := func(id, status, by string) db.InteractionRecord {
		return db.InteractionRecord{Interaction: proto.Interaction{ID: id, Summary: "SECRET"}, Status: status, EndedBy: by}
	}
	kept := []db.InteractionRecord{rec("waits", "pending", ""), rec("taken down", "cancelled", db.EndedByInOrca), rec("withdrawn before", "cancelled", db.EndedByWithdrawn),
		rec("answered", "resolved", db.EndedByDevice), rec("ran out", "expired", db.EndedByExpired)}
	outgoing := func(ix proto.Interaction) proto.Interaction { return proto.Interaction{ID: ix.ID} }
	paging := &pagingStore{cardStore: cardStore{recs: kept}, page: db.InteractionPage{Records: kept, NextBeforeID: "next"}}
	st := WithoutWords(paging, outgoing)
	check := func(what string, got []db.InteractionRecord, err error) {
		t.Helper()
		if err != nil || len(got) != len(kept) {
			t.Fatalf("%s: %d records, %v", what, len(got), err)
		}
		for i, rec := range got {
			if left := i < 2; rec.Interaction.ID != kept[i].Interaction.ID || (rec.Interaction.Summary == "") != left || rec.Status != kept[i].Status {
				t.Errorf("%s: %+v", what, rec)
			}
		}
		if kept[0].Interaction.Summary == "" {
			t.Errorf("%s: what is kept changed", what)
		}
	}
	got, err := st.Interactions(t.Context(), "studio", "s", 5)
	check("the newest", got, err)
	page, err := st.(interactionPager).InteractionsPage(t.Context(), db.InteractionQuery{})
	check("a page", page.Records, err)
	if page.NextBeforeID != "next" {
		t.Errorf("the next page is lost: %+v", page)
	}
	if _, err := WithoutWords(&cardStore{}, outgoing).(interactionPager).InteractionsPage(t.Context(), db.InteractionQuery{}); !errors.Is(err, errNoTable) {
		t.Errorf("a store that does not page: %v", err)
	}
}
