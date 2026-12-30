package ledger

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// A Ref names the original object even after the same id is replaced or removed, and is comparable as a map key.
func TestRefDistinguishesReplacementAndRemoval(t *testing.T) {
	it := &item{ID: "a", Source: "chat", Title: "first"}
	b, _, _ := loaded(t, it)
	r := b.ref(it)
	if r.ID() != "a" || r == (Ref{}) {
		t.Fatalf("zero/identity ref wrong: %+v", r)
	}
	if r != b.ref(it) {
		t.Fatal("two refs to the same object must compare equal")
	}
	keys := map[Ref]bool{r: true}
	if !keys[b.ref(it)] {
		t.Fatal("ref did not key the map")
	}

	replacement := *it
	replacement.Title = "second"
	b.change(func() { b.items["a"] = &replacement })
	if b.current(r) {
		t.Fatal("the replaced object must not be current")
	}
	if got := b.original(r); got != it {
		t.Fatalf("original Ref resolved to %p, want the saved object %p", got, it)
	}
	b.change(func() { delete(b.items, "a") })
	if b.current(r) {
		t.Fatal("a removed object must not be current")
	}
	if b.original(Ref{}) != nil {
		t.Fatal("the zero Ref resolves to nil")
	}
}

// CopyOf reads the object the Ref names; ListedFor reads the current object under the id first and only falls back to
// the named original once the id is gone.
func TestRefReadsOriginalAndListedReadsCurrent(t *testing.T) {
	it := &item{ID: "a", Source: "chat", Title: "first"}
	b, _, _ := loaded(t, it)
	r := b.ref(it)

	replacement := *it
	replacement.Title = "second"
	b.change(func() { b.items["a"] = &replacement })

	if got := b.CopyOf(r).Title; got != "first" {
		t.Fatalf("CopyOf must read the named original, got %q", got)
	}
	if got := b.ListedFor(r).Title; got != "second" {
		t.Fatalf("ListedFor must prefer the current object, got %q", got)
	}

	b.change(func() { delete(b.items, "a") })
	if got := b.ListedFor(r).Title; got != "first" {
		t.Fatalf("ListedFor must fall back to the named original, got %q", got)
	}
}

// Copies handed out by the read operations share no mutable slice or nested object with the stored row.
func TestDetachedItemsCannotWriteBack(t *testing.T) {
	it := &item{
		ID:     "a",
		Source: "chat",
		Title:  "first",
		Connector: &assistantwire.InboxConnector{
			Thread: "thread",
		},
		SuggestionAttempts: []*record.InboxSuggestionAttempt{
			{Version: 1, Mentions: []connectorwire.InboxMention{{Name: "mention"}}},
		},
	}
	it.CaptureMoves([]assistantwire.ExternalInboxEvent{{
		Key:      "k",
		Path:     []assistantwire.ExternalRef{{Provider: "path"}},
		Senders:  []string{"sender"},
		Mentions: []string{"at"},
	}})
	it.Suggestion = &record.InboxSuggestion{Version: 1, Text: "reply", MailTarget: &record.InboxMailTarget{UID: 7, Version: "v"}}
	b, _, _ := loaded(t, it)

	cp, ok := b.ItemCopy("a")
	if !ok {
		t.Fatal("item copy missing")
	}
	cp.Title = "changed"
	cp.Connector.Thread = "other"
	cp.CapturedMoves()[0].Senders[0] = "changed-sender"
	if cp.SuggestionAttempts[0] != nil {
		cp.SuggestionAttempts[0].Mentions[0].Name = "changed-mention"
	}

	if it.Title != "first" || it.Connector.Thread != "thread" {
		t.Fatalf("exported fields wrote back: %+v %+v", it.Title, it.Connector)
	}
	if moves := it.CapturedMoves(); moves[0].Senders[0] != "sender" {
		t.Fatalf("captured moves wrote back: %+v", moves[0])
	}
	if name := it.SuggestionAttempts[0].Mentions[0].Name; name != "mention" {
		t.Fatalf("attempt mentions wrote back: %q", name)
	}

	cp2 := b.CopyOf(b.ref(it))
	cp2.CapturedMoves()[0].Senders[0] = "again"
	cp2.CapturedMoves()[0].Path[0].Provider = "changed-path"
	if got := it.CapturedMoves()[0].Senders[0]; got != "sender" {
		t.Fatalf("CopyOf shared moves: %q", got)
	}
	if got := it.CapturedMoves()[0].Path[0].Provider; got != "path" {
		t.Fatalf("CopyOf shared event path: %q", got)
	}

	// Clearing the original's pending events after the copy was taken must not move the copy's events, and vice versa.
	it.RouteChecked(nil)
	if len(it.CapturedMoves()) != 0 {
		t.Fatalf("clearing original events left them on the item: %+v", it.CapturedMoves())
	}
	if got := cp2.CapturedMoves(); len(got) != 1 || got[0].Senders[0] != "again" || got[0].Path[0].Provider != "changed-path" {
		t.Fatalf("copy events were affected by clearing the original: %+v", got)
	}

	// A returned suggestion and its mail target are independent of the stored suggestion.
	if cp.Suggestion != nil {
		cp.Suggestion.Text = "changed"
		if cp.Suggestion.MailTarget != nil {
			cp.Suggestion.MailTarget.Version = "changed"
		}
	}
	if it.Suggestion.Text != "reply" || it.Suggestion.MailTarget.Version != "v" {
		t.Fatalf("suggestion or mail target wrote back: %+v", it.Suggestion)
	}
}

// Restored publishes a detached copy; mutating the caller's row after the call never reaches the book, and a later
// restore for the same id does not overwrite what is already stored.
func TestRestoredDoesNotAdoptCallerMemory(t *testing.T) {
	b, _, _ := loaded(t)
	row := &item{ID: "a", Source: "chat", Title: "stored"}
	b.Restored(row)
	row.Title = "caller changed"
	b.change(func() {
		if got := b.items["a"].Title; got != "stored" {
			t.Fatalf("Restored adopted caller memory: %q", got)
		}
		if b.items["a"] == row {
			t.Fatal("the caller's pointer became the stored object")
		}
	})

	other := &item{ID: "a", Source: "chat", Title: "second restore"}
	b.Restored(other)
	b.change(func() {
		if got := b.items["a"].Title; got != "stored" {
			t.Fatalf("existing row was overwritten by a second restore: %q", got)
		}
	})
}

// What a flow hands in is copied once on the way in, so changing it afterwards, or changing what the book handed out,
// never reaches the stored suggestion.
func TestPublishedSuggestionIsDetached(t *testing.T) {
	due := time.Now().Add(time.Hour)
	given := func(kind string) *record.InboxSuggestion {
		return &record.InboxSuggestion{Kind: kind, Text: "Yes", Mentions: []connectorwire.InboxMention{{Name: "mention"}},
			Links: []assistantwire.InboxSuggestionLink{{Title: "link"}}, Changes: []assistantwire.DocChange{{Ref: "row", Field: "Status", Value: "Approved"}}}
	}
	spoil := func(g *record.InboxSuggestion) {
		g.Text, g.Version, g.Mentions[0].Name, g.Links[0].Title, g.Changes[0].Value = "changed", 9, "changed", "changed", "changed"
	}
	kept := func(t *testing.T, b *Book, it *item) {
		t.Helper()
		b.mu.Lock()
		defer b.mu.Unlock()
		g := it.Suggestion
		if g == nil || g.Text != "Yes" || g.Version != 1 || g.Mentions[0].Name != "mention" || g.Links[0].Title != "link" || g.Changes[0].Value != "Approved" {
			t.Fatalf("the stored suggestion changed: %+v", g)
		}
	}

	t.Run("proposal", func(t *testing.T) {
		it := processedItem()
		b, _, _ := loaded(t, it)
		g, follow := given(record.SuggestReply), &assistantwire.InboxFollow{Who: "Alice", CheckAt: &due}
		p := NewProposal("turn", "", "", "", nil).WithSuggestion(g, "", "Suggested", ReplyRules{}, nil).WithFollow(follow, time.UTC)
		spoil(g)
		done, err := view(t, b, "", "s").Take(t.Context(), p, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if g.At != (time.Time{}) || follow.Due {
			t.Fatalf("the ledger wrote into what it was handed: %+v, %+v", g, follow)
		}
		checkAt := due
		follow.Who, *follow.CheckAt = "Bob", due.Add(time.Hour)
		spoil(done.Offered())
		spoil(done.Item().Suggestion)
		done.Item().Follow.Who = "Bob"
		kept(t, b, it)
		if it.Follow.Who != "Alice" || !it.Follow.CheckAt.Equal(checkAt) {
			t.Fatalf("the stored follow changed: %+v", it.Follow)
		}
	})

	t.Run("draft", func(t *testing.T) {
		it := processedItem()
		b, _, _ := loaded(t, it)
		was, _ := b.ItemCopy("a")
		g := given(record.SuggestReply)
		o := NewDraftOffer(g, was, NewDraftBasis(record.StateOf(it), nil, false, false, false, nil), true, true, "Suggested", "Yes")
		spoil(g)
		p, err := b.OfferDraft(t.Context(), "a", o, ReplyRules{})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Commit(t.Context()); err != nil {
			t.Fatalf("the draft is no longer the one the ledger holds: %v", err)
		}
		if p.Version() != 1 {
			t.Fatalf("version %d", p.Version())
		}
		kept(t, b, it)
	})

	t.Run("none", func(t *testing.T) {
		if p := NewProposal("turn", "", "", "", nil).WithSuggestion(nil, "", "", ReplyRules{}, nil); p.g != nil {
			t.Fatalf("no suggestion became %+v", p.g)
		}
	})
}
