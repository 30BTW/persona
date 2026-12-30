package directionidle

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sync"
)

// ReportGate skips redundant non-stuck leader-report passes when the to-do
// generation and active supervisor list have not changed since the last clean pass.
type ReportGate struct {
	mu      sync.Mutex
	valid   bool
	todoGen uint64
	leads   []string
}

// CleanAt is the generation of the last clean pass, while it was made for leads: a book
// still at it has nothing new. It is never zero, so in-memory test fixtures that mutate
// to-dos directly without bumping the generation are never skipped.
func (g *ReportGate) CleanAt(leads []string) (todoGen uint64, ok bool) {
	if g == nil {
		return 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.valid || !slices.Equal(g.leads, leads) {
		return 0, false
	}
	return g.todoGen, true
}

// Mark records a clean pass for todoGen and leads.
func (g *ReportGate) Mark(todoGen uint64, leads []string) {
	if g == nil || todoGen == 0 {
		return
	}
	g.mu.Lock()
	g.valid = true
	g.todoGen = todoGen
	g.leads = slices.Clone(leads)
	g.mu.Unlock()
}

// Invalidate forces the next non-stuck pass to rescan even if todoGen is unchanged.
func (g *ReportGate) Invalidate() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.valid = false
	g.mu.Unlock()
}

// ReportID returns the stable wire identifier for a leader report key.
func ReportID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "lrep_" + hex.EncodeToString(sum[:8])
}

// LazyLookup memoizes per-key boolean queries within one pass.
type LazyLookup struct {
	seen map[string]bool
}

// Get returns the cached result for key, invoking fn on the first lookup.
func (l *LazyLookup) Get(key string, fn func() bool) bool {
	if v, ok := l.seen[key]; ok {
		return v
	}
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	v := fn()
	l.seen[key] = v
	return v
}

// MaskStuckDetail formats a stuck-task signal line, masking both direction name
// and task detail when private is true.
func MaskStuckDetail(name, text string, private bool, placeholder func() string, fallback string, clipFn func(string, int) string) string {
	if private {
		name, text = placeholder(), fallback
	}
	return clipFn(name+" · "+text, 200)
}

// RunIf invokes fn only when due is true.
func RunIf(due bool, fn func()) {
	if due {
		fn()
	}
}
