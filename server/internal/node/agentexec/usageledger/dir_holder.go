package usageledger

import "sync/atomic"

// DirBookHolder is the connection-scoped slot for the directory book while the
// manager keeps directory attribution. The slot itself is owned by the ledger
// package so the node root holds no mutable directory state. The book is set
// when the feature is on and cleared when the connection ends.
type DirBookHolder struct {
	p atomic.Pointer[DirBook]
}

// Store replaces the active book.
func (h *DirBookHolder) Store(book *DirBook) { h.p.Store(book) }

// Load returns the active book, or nil when directory attribution is off.
func (h *DirBookHolder) Load() *DirBook { return h.p.Load() }

// CompareAndSwap clears the book only if it is still the one this connection
// installed, so an ended connection cannot remove a newer book.
func (h *DirBookHolder) CompareAndSwap(old, new *DirBook) bool {
	return h.p.CompareAndSwap(old, new)
}

// SessionDir names where a session started: Persona's stored cwd when present,
// otherwise the cwd its transcript head recorded. cwd is the state view the
// root looked up; the ledger owns the fallback and directory-key rule.
func SessionDir(recorded, cwd, home string, temps bool) string {
	if cwd != "" {
		return DirKey(cwd, home, temps)
	}
	return DirKey(recorded, home, temps)
}
