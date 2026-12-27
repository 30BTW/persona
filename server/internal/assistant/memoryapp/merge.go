package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

// SourceRead is a detached result from one shared memory provider.
type SourceRead struct {
	extension, namespace, name string
	pages                      []wire.MemoryEntriesResult
	drops                      map[string]int
	sceneMatched, failed       bool
}

func ReadSource(extension, contribution, dataset, name string, pages []wire.MemoryEntriesResult, drops map[string]int, matched, failed bool) SourceRead {
	namespace := ""
	if dataset != "" {
		namespace = extension + "/" + contribution + "/" + dataset + "/"
	}
	return SourceRead{extension, namespace, name, pages, drops, matched, failed}
}

// Merged retains source diagnostics while deduplicating provider-local identifiers.
type Merged struct {
	generation      *uint64
	entries         []Entry
	tagged          bool
	names           []string
	standingBytes   int
	drops, semantic map[string]int
	outcome         memrecall.ReadOutcome
}

func (m Merged) Entries() []Entry               { return m.entries }
func (m Merged) Tagged() bool                   { return m.tagged }
func (m Merged) Names() []string                { return m.names }
func (m Merged) Budget() int                    { return m.standingBytes }
func (m Merged) Drops() map[string]int          { return m.drops }
func (m Merged) SemanticDrops() map[string]int  { return m.semantic }
func (m Merged) Outcome() memrecall.ReadOutcome { return m.outcome }

// CachedPool restores the validated entries and trust metadata of a cache hit.
func CachedPool(entries []Entry, tagged bool, names []string, budget int, drops map[string]int, generation *uint64) Merged {
	return Merged{entries: entries, tagged: tagged, names: names, standingBytes: budget, drops: drops, generation: generation}
}

func (m Merged) Generation() *uint64 { return m.generation }

// ForScene restricts a detached view without changing the cached source pool.
func (m Merged) ForScene(scene Scene) Merged {
	m.entries = scene.FilterEntries(m.entries)
	return m
}

// WithPool never upgrades the trust of an untagged pool.
func (m Merged) WithPool(pool Merged, generation uint64, scene Scene) Merged {
	m.generation = &generation
	if pool.entries == nil && pool.names == nil && pool.drops == nil && pool.standingBytes == 0 {
		return m.ForScene(scene)
	}
	m.tagged = m.tagged && pool.tagged
	m.entries = scene.Combine(m.entries, pool.entries)
	m.standingBytes = max(m.standingBytes, pool.standingBytes)
	m.drops = MergeDrops(m.drops, pool.drops)
	m.names = MergeIDs(m.names, pool.names)
	return m
}

// MergeSources preserves the first occurrence of each validated id and keeps failed sources out of the pool.
func MergeSources(reads []SourceRead) Merged {
	return mergeSources(reads, true)
}

// MergeSearchSources validates and deduplicates search results in provider relevance order.
func MergeSearchSources(reads []SourceRead) Merged {
	return mergeSources(reads, false)
}

func mergeSources(reads []SourceRead, assemblyOrder bool) Merged {
	if assemblyOrder && slices.ContainsFunc(reads, func(r SourceRead) bool { return r.namespace != "" }) {
		// Assembly spends from the end. Configured providers arrive highest priority first.
		reads = slices.Clone(reads)
		slices.Reverse(reads)
	}
	out := Merged{tagged: true}
	var semantic map[string]int
	seen := map[string]bool{}
	for _, r := range reads {
		out.outcome = out.outcome.WithSource(r.failed)
		if r.failed {
			continue
		}
		entries, tagged, budget, drops := validatedBatch(r.pages)
		if assemblyOrder {
			orderEntriesForAssembly(entries)
		}
		out.drops = MergeDrops(out.drops, PrefixDrops(r.extension, r.drops))
		sourceDrops := PrefixDrops(r.extension, drops)
		semantic = MergeDrops(semantic, sourceDrops)
		out.drops = MergeDrops(out.drops, sourceDrops)
		out.standingBytes = max(out.standingBytes, budget)
		added := false
		for _, e := range entries {
			// These rows require live source checks unavailable in the standing cache.
			if assemblyOrder && (e.record.Observation || len(e.record.SourceRefs) > 0 || strings.HasPrefix(e.SourceRef(), "shared:")) {
				continue
			}
			if r.namespace != "" {
				e.id = r.namespace + e.record.ID
			}
			if seen[e.ID()] {
				continue
			}
			seen[e.ID()] = true
			out.entries = append(out.entries, e.AtSource(r.extension, tagged, r.sceneMatched))
			added = true
		}
		if added && r.name != "" {
			out.names = append(out.names, r.name)
		}
	}
	out.semantic = semantic
	return out
}
