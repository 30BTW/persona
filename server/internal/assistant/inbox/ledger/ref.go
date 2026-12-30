package ledger

import "github.com/nwverse/persona/server/internal/assistant/inbox/record"

// Ref names the one item object a flow acted on, across the book's lock. The fields are unexported: only the ledger
// can resolve a Ref, and ID is the frozen identity for logs and the item id. A Ref is comparable and keys maps; the
// zero value names no item. Refs never enter storage, protocols, settings or logs.
//
// The same object mints equal refs whether they are captured by a book operation or by a settled Write, so the
// credential carries no book back-reference.
type Ref struct {
	it *record.InboxItem
	id string
}

// ID is the item id frozen when the Ref was made; it does not read the item after unlocking.
func (r Ref) ID() string { return r.id }

// ref captures the object identity of it at the original locked point.
func (b *Book) ref(it *record.InboxItem) Ref {
	if it == nil {
		return Ref{}
	}
	return Ref{it: it, id: it.ID}
}

// original returns the exact object the Ref names, without looking the id up again. The zero Ref yields nil.
func (b *Book) original(r Ref) *record.InboxItem {
	return r.it
}

// current reports whether the named object is still the one held under its id, comparing object identity.
func (b *Book) current(r Ref) bool {
	return r.it != nil && b.items[r.it.ID] == r.it
}

// originalRows keeps length, position and duplicates of rs, resolving the saved objects.
func (b *Book) originalRows(rs []Ref) []*record.InboxItem {
	out := make([]*record.InboxItem, len(rs))
	for i, r := range rs {
		out[i] = b.original(r)
	}
	return out
}

// refs keeps length, position and duplicates of items, capturing each object's identity.
func (b *Book) refs(items []*record.InboxItem) []Ref {
	out := make([]Ref, len(items))
	for i, it := range items {
		out[i] = b.ref(it)
	}
	return out
}

// Of returns the item r names for use only within the step; the zero Ref yields nil.
func (s *Step) Of(r Ref) *record.InboxItem { return s.b.original(r) }

// Ref names it for after the step.
func (s *Step) Ref(it *record.InboxItem) Ref { return s.b.ref(it) }
