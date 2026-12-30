package kb

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

// PutCollectedItem stores an item a source collected outside the hub's connectors (the Lark minutes and documents
// import, assistant/kblark): a new one is marked seen now; an existing one of the same source keeps what the source
// does not send (tags, projects, first seen) and is tagged again, while a note it already has is kept, so a re-import
// never overwrites a note the user or an earlier run wrote. A note this call brings is locked, so item tagging does
// not replace it. It keeps the item's index row in step. It reports whether it wrote (false: nothing changed, or the
// id belongs to another source).
func (e *Engine) PutCollectedItem(it *Item) (bool, error) {
	if e.Store.ReadOnly() {
		return false, ErrReadOnly
	}
	old, ok := e.Store.Item(it.Kind, it.ID)
	if ok {
		// An ID alone cannot identify an owner: an item another source filed stays that source's.
		if e.itemSource(old) != it.Source {
			return false, nil
		}
		// Nothing the source says changed, and no missing note to fill: leave it (and its tagging) as it is.
		it.normalizeBody()
		if !it.bodyChanged(old) && old.Title == it.Title && old.URL == it.URL && old.At.Equal(it.At) && (it.Note == "" || old.Note != "") {
			return false, nil
		}
		note := it.Note
		carryOver(it, old)
		if old.Note == "" {
			it.Note = note // a note that was never there is filled in now
		}
	} else {
		it.Seen = time.Now().UTC()
		if it.Kind == KindDoc {
			if sel, ret := e.selection(), e.Retention(); sel != nil &&
				!sel.DocSelected(ret, DocFacts{Source: it.Source, ID: it.ID, Signals: it.Signals}) {
				return false, nil
			}
		}
	}
	if it.Note != "" && !slices.Contains(it.LockedFields, "note") {
		// Item tagging rewrites an unlocked note; a note this source owns is kept as written.
		it.LockedFields = append(it.LockedFields, "note")
		sort.Strings(it.LockedFields)
	}
	if err := e.Store.PutItem(it); err != nil {
		return false, err
	}
	e.index(it.Kind, it.ID, it.Title, it.Tagging, it.Note, it.At)
	return true, nil
}

// fillDocTitlesRetryPrefix isolates FillDocTitles backoff keys in Retries.docTitles from FillCollectDocTitles's
// "<source>\x00<id>" keys (including an empty source prefix "\x00"), so neither path's keepPrefix prunes the other.
const fillDocTitlesRetryPrefix = "\x01fill\x00"

// FillDocTitles gives documents that still lack a readable title one, making at most max lookup attempts per run
// (untitled documents ahead of legacy URL-fallback documents, newest first) by asking title for each one's URL; want,
// when given, says which documents to ask about. A document the selection keeps from being read is left alone, and a
// failed or unreadable lookup backs off through Retries.docTitles so unreadable links neither exhaust the per-run cap
// on every run nor starve readable documents. It keeps each filled document's index row in step and returns how many
// documents it filled.
func (e *Engine) FillDocTitles(ctx context.Context, max int, title func(context.Context, string) (string, error), want func(*Item) bool) int {
	if e.Store.ReadOnly() || max <= 0 || title == nil {
		return 0
	}
	items, err := e.Store.ItemsContext(ctx, KindDoc)
	if err != nil {
		return 0
	}
	sel := e.selection()
	now := time.Now()
	due := map[string]bool{}
	var candidates []*Item
	for _, it := range items {
		if !docTitleNeedsFill(it) || strings.TrimSpace(it.URL) == "" {
			continue
		}
		if sel != nil {
			if x := sel.Item(e.itemSource(it), ItemDoc, it.ID); x != nil && !x.Read {
				continue // the user keeps it from being read
			}
		}
		key := fillDocTitlesRetryPrefix + it.ID
		due[key] = true
		if want != nil && !want(it) {
			continue
		}
		if e.retries().docTitles.waits(key, it.URL, now) {
			continue
		}
		candidates = append(candidates, it)
	}
	e.retries().docTitles.keepPrefix(fillDocTitlesRetryPrefix, due)
	sortDocTitleCandidates(candidates)
	attempts, filled := 0, 0
	for _, it := range candidates {
		if attempts >= max || ctx.Err() != nil {
			break
		}
		key := fillDocTitlesRetryPrefix + it.ID
		attempts++
		t, err := title(ctx, it.URL)
		if ctx.Err() != nil {
			break
		}
		if err != nil || !readableDocTitle(t, it.URL) {
			e.retries().docTitles.fail(key, it.URL)
			continue
		}
		it.Title = strings.TrimSpace(t)
		if !it.Locked && !it.TaggedAt.IsZero() {
			it.TaggedAt = time.Time{}
		}
		if err := e.Store.PutItem(it); err != nil {
			continue
		}
		e.retries().docTitles.clear(key)
		e.index(it.Kind, it.ID, it.Title, it.Tagging, it.Note, it.At)
		filled++
	}
	return filled
}
