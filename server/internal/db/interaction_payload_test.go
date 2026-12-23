package db

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A card that is kept says whose its titles are wherever it is read back; one kept before that was says that nobody knows.
func TestACardIsKeptWithWhoseItsTitlesAre(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Now().Add(-time.Minute).UTC()
	card := func(id string, resumable bool, titles proto.CardTitles) proto.Interaction {
		ix := proto.Interaction{ID: id, MachineID: "server", SessionID: "s", Kind: proto.IxPermission, SessionTitle: "Plan a trip",
			CreatedAt: at, Titles: titles}
		if resumable {
			ix.Resumable, ix.ExpiresAt = true, at.Add(time.Hour)
		}
		return ix
	}
	lent := proto.CardTitles{SessionTodo: "todo_trip", TaskTodo: "todo_trip"}
	want := map[string]proto.CardTitles{"lent": lent, "own": {Own: true}, "older": {}, "decided": lent, "cleared": lent}
	for _, id := range []string{"lent", "own", "older"} {
		if err := d.InsertInteraction(ctx, card(id, true, want[id])); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.InsertInteraction(ctx, card("cleared", false, lent)); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertResolvedInteraction(ctx, card("decided", false, lent), &proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	check := func(where string, cards []proto.Interaction, ids ...string) {
		t.Helper()
		var got []string
		for _, ix := range cards {
			got = append(got, ix.ID)
			if ix.Titles != want[ix.ID] || ix.SessionTitle != "Plan a trip" {
				t.Errorf("%s: %s has the title %q of %+v, want %+v", where, ix.ID, ix.SessionTitle, ix.Titles, want[ix.ID])
			}
		}
		if slices.Sort(got); !slices.Equal(got, ids) {
			t.Errorf("%s: the cards %v, want %v", where, got, ids)
		}
	}
	resumable, err := d.ResumableInteractions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check("to be restored", resumable, "lent", "older", "own")
	kept, cancelled, err := d.ExpireStaleInteractions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check("restored", kept, "lent", "older", "own")
	check("cancelled", cancelled, "cleared")
	records, err := d.Interactions(ctx, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var cards []proto.Interaction
	for _, rec := range records {
		cards = append(cards, rec.Interaction)
	}
	check("the history", cards, "cleared", "decided", "lent", "older", "own")
}
