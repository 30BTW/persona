package assistant

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

// memory.entries answers (schema/extension/memory.schema.json, docs/extensions/extensions.md
// "Memory sources") are mapped to the assembler's input here. Entry-base and applicability validation,
// subject normalization and the other pure rules live in memoryapp; this keeps page bounds and ordering.

// Bounds of reading one complete memory_sources contribution into the shared cache.
const (
	memoryExtensionPageLimit = 200
	memoryExtensionMaxPages  = 250
	// Time and byte limits fail the read rather than caching a prefix that hides later targeted-recall entries.
	memoryExtensionReadTimeout = 2 * time.Minute
	memoryExtensionTotalMost   = 128 << 20
	memoryExtensionCallTimeout = 10 * time.Second
	// Answer bytes; limit only caps entries, and the extension ends a page early to stay within it.
	memoryExtensionAnswerMost = 1 << 20
)

// memoryExtensionBatchOf maps one source's pages. Tagged is true only when every page promised origin_space
// and categories. Base-invalid entries and duplicate ids (the first wins) are dropped; unknown categories stay
// for memoryExtensionUses; standing/rank only order entries. The assembler reads oldest first and spends
// newest-first, so the extension's important-first order is kept among alike entries and the whole reversed.
func memoryExtensionBatchOf(pages []wire.MemoryEntriesResult) memoryExtensionBatch {
	b, _ := memoryExtensionBatchOfReported(pages)
	return b
}

// memoryExtensionBatchOfReported also returns one source's ignored-dimension counters.
func memoryExtensionBatchOfReported(pages []wire.MemoryEntriesResult) (memoryExtensionBatch, map[string]int) {
	b := memoryExtensionBatch{Tagged: len(pages) > 0}
	var drops map[string]int
	type ranked struct {
		e        memoryExtensionEntry
		standing bool
		rank     int
	}
	var keep []ranked
	seen := map[string]bool{}
	for _, p := range pages {
		b.Tagged = b.Tagged && p.Tagged
		b.StandingBytes = max(b.StandingBytes, p.StandingBytes)
		for _, w := range p.Entries {
			e, ok, entryDrops := memoryExtensionEntryOfReported(w)
			drops = memoryapp.MergeDrops(drops, entryDrops)
			if !ok || seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			keep = append(keep, ranked{e, w.Standing, w.Rank})
		}
	}
	slices.SortStableFunc(keep, func(x, y ranked) int {
		if x.standing != y.standing {
			if x.standing {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.rank, x.rank)
	})
	slices.Reverse(keep)
	for _, k := range keep {
		b.Entries = append(b.Entries, k.e)
	}
	return b, drops
}

// memoryExtensionEntryOf maps a validated wire entry, keeping its trimmed text and normalized subject tags.
func memoryExtensionEntryOf(w wire.MemoryEntry) (memoryExtensionEntry, bool) {
	e, ok, _ := memoryExtensionEntryOfReported(w)
	return e, ok
}

func memoryExtensionEntryOfReported(w wire.MemoryEntry) (memoryExtensionEntry, bool, map[string]int) {
	where, who, when, ok, drops := memoryapp.ValidateReported(w)
	if !ok {
		return memoryExtensionEntry{}, false, drops
	}
	return memoryExtensionEntry{ID: w.ID, Text: strings.TrimSpace(w.Text), OriginSpace: w.OriginSpace,
		Categories: slices.Clone(w.Categories), Tags: memoryapp.NormalizeSubjects(w.Subjects), Facet: w.Facet,
		Standing: w.Standing, Rank: w.Rank, Where: where, Who: who, When: when}, true, drops
}
