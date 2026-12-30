package termhost

import (
	"maps"
	"sync"
)

// ExpectedTokens is the hub-reported persona_* token expectation per session. It owns
// the map and its sync flag; reconciliation reads a copy so the connection never mutates
// the held table.
type ExpectedTokens struct {
	mu     sync.Mutex
	tokens map[string]map[string]string
	synced bool
}

// Set replaces the expectations and marks the first full sync as received. A nil map
// means no expected tokens.
func (e *ExpectedTokens) Set(expected map[string]map[string]string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if expected == nil {
		e.tokens = map[string]map[string]string{}
	} else {
		e.tokens = expected
	}
	e.synced = true
}

// Snapshot returns a deep copy and whether a sync has ever been received. Before the first
// sync the reconciler is read-only and must not clear tokens.
func (e *ExpectedTokens) Snapshot() (map[string]map[string]string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.synced {
		return nil, false
	}
	out := make(map[string]map[string]string, len(e.tokens))
	for sid, tokens := range e.tokens {
		out[sid] = maps.Clone(tokens)
	}
	return out, true
}
