// Package sessionlist owns list policy, keep sets and row suggestions.
//
//persona:layer application
package sessionlist

import (
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// Book owns list policy and next-message suggestions attached to published rows.
// Its zero value is ready to use.
type Book struct {
	mu          sync.RWMutex
	filters     []proto.AgentFilter
	suggestions assistant.NativeSuggestionBook
	keep        Keep
	outside     Outside
}

// SetFilters takes the hub's filters (node.configure agent_filters); the next list has them applied.
func (b *Book) SetFilters(filters []proto.AgentFilter) {
	b.mu.Lock()
	b.filters = cloneFilters(filters)
	b.mu.Unlock()
}

// Filters returns a copy of the configured filters.
func (b *Book) Filters() []proto.AgentFilter {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cloneFilters(b.filters)
}

func cloneFilters(in []proto.AgentFilter) []proto.AgentFilter {
	out := slices.Clone(in)
	for i := range out {
		out[i].Agents = slices.Clone(in[i].Agents)
		out[i].Originators = slices.Clone(in[i].Originators)
		out[i].AddedDirs = slices.Clone(in[i].AddedDirs)
		out[i].FirstMessagePrefixes = slices.Clone(in[i].FirstMessagePrefixes)
	}
	return out
}

// Filtered says whether a filter takes the session in the transcript at path, of agent "claude" or "codex".
func (b *Book) Filtered(home, agent, path string) bool {
	b.mu.RLock()
	filters := b.filters
	b.mu.RUnlock()
	if len(filters) == 0 || path == "" {
		return false
	}
	return proto.AgentFiltered(filters, agent, transcriptindex.SessionMarks(path), home)
}

// Suggestions is the single owner of terminal and native next-message suggestions for list rows.
func (b *Book) Suggestions() *assistant.NativeSuggestionBook {
	return &b.suggestions
}

// ReplaceKeep installs the manager's kept-session set.
func (b *Book) ReplaceKeep(ids map[string]bool) bool { return b.keep.Replace(ids) }

// KeepHas reports whether id is kept.
func (b *Book) KeepHas(id string) bool { return b.keep.Has(id) }

// KeepSnapshot returns a copy of the kept set.
func (b *Book) KeepSnapshot() map[string]bool { return b.keep.Snapshot() }

// KeepSessionIDs returns the bounded list sent to runtime companions.
func (b *Book) KeepSessionIDs() []string { return b.keep.IDs(512) }

// ReplaceOutside installs the latest outside-Claude listing.
func (b *Book) ReplaceOutside(ids map[string]bool) { b.outside.Replace(ids) }

// OutsideHas reports whether id was listed by the latest outside scan.
func (b *Book) OutsideHas(id string) bool { return b.outside.Has(id) }
