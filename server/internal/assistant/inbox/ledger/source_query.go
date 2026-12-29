package ledger

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SourcePresence reports the built-in sources retained in memory (the memo when it is clean for the current item
// count, otherwise a scan of the live items). The root combines it with the durable store's history and writes the
// response; a store failure makes the answer unknown, never empty.
func (b *Book) SourcePresence() assistantwire.InboxStoredSources {
	b.mu.Lock()
	defer b.mu.Unlock()
	out, cached := b.listMemo.Sources(len(b.items))
	if cached {
		return out
	}
	for _, it := range b.items {
		inboxview.IncludeSource(&out, it.Source)
	}
	return out
}

// NamedSources are the sources an item or one of the user's rules names, each mapped to false for the caller to fill.
func (b *Book) NamedSources() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]bool{}
	for _, it := range b.items {
		out[it.Source] = false
	}
	for _, m := range b.mutes {
		out[m.Source] = false
	}
	for _, p := range b.policies {
		out[p.Source] = false
	}
	return out
}

// SourceLabels returns the distinct (source, label) pairs live items carry, as values, for the source-options list.
func (b *Book) SourceLabels() [][2]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	seen := map[[2]string]bool{}
	for _, it := range b.items {
		key := [2]string{it.Source, it.SourceLabel}
		if seen[key] {
			continue
		}
		seen[key] = true
	}
	out := make([][2]string, 0, len(seen))
	for key := range seen {
		out = append(out, key)
	}
	return out
}

// StoredSourcesFromStore reads source presence from the durable inbox store without taking the items' lock.
func StoredSourcesFromStore(ctx context.Context, st Rows) (assistantwire.InboxStoredSources, error) {
	sources, err := st.StoredInboxSources(ctx)
	if err != nil {
		return assistantwire.InboxStoredSources{}, err
	}
	var out assistantwire.InboxStoredSources
	for _, source := range sources {
		inboxview.IncludeSource(&out, source)
	}
	return out, nil
}
