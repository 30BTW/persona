package inboxview

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/connector"
)

// KeepWithoutFoldedNoise reports whether an item stays visible when folded noise is omitted.
// Items with handoffs remain visible so conversations can show their wrap-up chips.
func KeepWithoutFoldedNoise(hasHandoffs bool, status, nowKey string) bool {
	return hasHandoffs || status != "noise" || nowKey != "folded"
}

// DoneCut is the oldest done item a bounded list still carries (by done_at DESC, then id DESC):
// a done item older than it is left out. The zero value leaves none out.
type DoneCut struct {
	at  time.Time
	id  string
	set bool
}

// IsZero reports whether no done-window cut is active.
func (c DoneCut) IsZero() bool { return !c.set }

// DoneWithin reports whether a done item falls within cutoff and matches the source scope.
func DoneWithin(doneAt *time.Time, hasConnector bool, cutoff time.Time, all bool) bool {
	return doneAt != nil && !doneAt.Before(cutoff) && (all || !hasConnector)
}

// ComputeDoneCut finds the limit-th newest done item within cutoff across items, or zero when at most
// limit done items qualify.
func ComputeDoneCut[T any](
	items map[string]*T,
	cutoff time.Time,
	all bool,
	limit int,
	inspect func(*T) (id string, doneAt *time.Time, hasConnector bool),
) DoneCut {
	if limit <= 0 {
		return DoneCut{}
	}
	n := 0
	for _, it := range items {
		_, doneAt, hasConnector := inspect(it)
		if DoneWithin(doneAt, hasConnector, cutoff, all) {
			n++
		}
	}
	if n <= limit {
		return DoneCut{}
	}
	type doneEntry struct {
		at time.Time
		id string
	}
	done := make([]doneEntry, 0, n)
	for _, it := range items {
		id, doneAt, hasConnector := inspect(it)
		if DoneWithin(doneAt, hasConnector, cutoff, all) {
			done = append(done, doneEntry{at: *doneAt, id: id})
		}
	}
	slices.SortFunc(done, func(x, y doneEntry) int { return DoneOrder(&x.at, x.id, &y.at, y.id) })
	last := done[limit-1]
	return DoneCut{at: last.at, id: last.id, set: true}
}

// Shows reports whether a list made with cutoff, c, and all includes the item.
func (c DoneCut) Shows(id, mergedInto string, doneAt *time.Time, hasConnector bool, cutoff time.Time, all bool) bool {
	if mergedInto != "" { // a member of a merged row: its survivor shows
		return false
	}
	if !all && hasConnector {
		return false
	}
	if doneAt == nil {
		return true
	}
	if doneAt.Before(cutoff) {
		return false
	}
	return !c.set || DoneOrder(doneAt, id, &c.at, c.id) <= 0
}

// LarkRelated identifies a hidden duplicate Lark mention projected onto its surviving row.
type LarkRelated struct {
	id     string
	title  string
	source string
}

func (r LarkRelated) ID() string     { return r.id }
func (r LarkRelated) Title() string  { return r.title }
func (r LarkRelated) Source() string { return r.source }

// LarkDuplicates holds the hidden CLI mention IDs and surviving-row links for one list projection.
type LarkDuplicates struct {
	hidden  map[string]bool
	related map[string]LarkRelated
}

// Hidden reports whether id is superseded by another row in this projection.
func (d LarkDuplicates) Hidden(id string) bool { return d.hidden[id] }

// Related returns the hidden duplicate linked to surviving row id, if any.
func (d LarkDuplicates) Related(id string) (LarkRelated, bool) {
	ref, ok := d.related[id]
	return ref, ok
}

// LarkDuplicateCandidate carries the read-only fields of one visible larkcli/larkx row used for
// cross-source mention deduplication.
type LarkDuplicateCandidate struct {
	id         string
	source     string
	kind       string
	title      string
	sender     string
	last       string
	preview    string
	context    string
	updatedAt  time.Time
	tags       []connector.Tag
	canReply   bool
	action     bool
	open       bool
	keepOwnRow bool
}

// NewLarkDuplicateCandidate constructs a candidate from one visible larkcli/larkx row.
func NewLarkDuplicateCandidate(
	id, source, kind, title, sender, last, preview, context string,
	updatedAt time.Time,
	tags []connector.Tag,
	canReply, action, open, keepOwnRow bool,
) LarkDuplicateCandidate {
	return LarkDuplicateCandidate{
		id:         id,
		source:     source,
		kind:       kind,
		title:      title,
		sender:     sender,
		last:       last,
		preview:    preview,
		context:    context,
		updatedAt:  updatedAt,
		tags:       tags,
		canReply:   canReply,
		action:     action,
		open:       open,
		keepOwnRow: keepOwnRow,
	}
}

// LarkMentionSource reports whether the reader participates in mention pairing.
func LarkMentionSource(source string) bool {
	return source == "larkcli" || source == "larkx"
}

// FindLarkDuplicates projects a single Inbox row for an unambiguous latest Lark mention across
// larkcli and larkx. Stored rows and their source-specific actions keep their original identity.
func FindLarkDuplicates[T any](
	items map[string]*T,
	all bool,
	extract func(*T) (LarkDuplicateCandidate, bool),
) LarkDuplicates {
	var duplicates LarkDuplicates
	if !all {
		return duplicates
	}
	type pair struct {
		cli, other LarkDuplicateCandidate
		hasCLI     bool
		hasOther   bool
		ambiguous  bool
	}
	var matches map[string]pair
	for _, it := range items {
		cand, ok := extract(it)
		if !ok || !LarkMentionSource(cand.source) {
			continue
		}
		key, ok := larkMentionMatchKey(cand)
		if !ok {
			continue
		}
		if matches == nil {
			matches = make(map[string]pair)
		}
		m := matches[key]
		if cand.source == "larkcli" {
			m.ambiguous = m.ambiguous || m.hasCLI
			m.cli = cand
			m.hasCLI = true
		} else {
			m.ambiguous = m.ambiguous || m.hasOther
			m.other = cand
			m.hasOther = true
		}
		matches[key] = m
	}
	for _, m := range matches {
		if m.ambiguous || !m.hasCLI || !m.hasOther {
			continue
		}
		// Keep a known working reply route and any separately managed work visible.
		if (m.cli.canReply && !m.other.canReply) ||
			(m.cli.action && m.other.open && !m.other.action) ||
			m.cli.keepOwnRow {
			continue
		}
		if duplicates.hidden == nil {
			duplicates.hidden = make(map[string]bool)
			duplicates.related = make(map[string]LarkRelated)
		}
		duplicates.hidden[m.cli.id] = true
		duplicates.related[m.other.id] = LarkRelated{id: m.cli.id, title: m.cli.title, source: m.cli.source}
	}
	return duplicates
}

func larkMentionMatchKey(c LarkDuplicateCandidate) (string, bool) {
	if c.kind != "mention" || c.last == "" || c.updatedAt.IsZero() || c.title == "" || c.sender == "" {
		return "", false
	}
	tags := make([][3]string, 0, len(c.tags))
	for _, tag := range c.tags {
		tags = append(tags, [3]string{tag.Key, tag.Name, tag.Value})
	}
	return inboxread.MatchLarkMention(c.source, c.kind, c.title, c.sender, c.last, c.preview, c.context, c.updatedAt, tags)
}
