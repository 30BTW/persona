// Package agentlookup remembers where a node's login shell found each agent CLI, and where it found none (#35407).
//
//persona:layer application
package agentlookup

import (
	"context"
	"os"
	"runtime"
	"sync"
	"time"
)

// Listed is the launcher list a lookup was made against: the generation of the list the login shell last published
// and how many times the node's PATH setup invalidated it. The zero Listed is the list before any read.
type Listed struct {
	generation, invalidated uint64
}

// ListedAs is the launcher list of that generation after that many invalidations.
func ListedAs(generation, invalidated uint64) Listed {
	return Listed{generation: generation, invalidated: invalidated}
}

// Book is where the login shell found each CLI, and when and against which list it found none. A miss stands while the
// list it was looked up against does, within its TTL, so that an ordinary read (a launchers.list looks for the Codex
// App's codex on every read) does not start a login shell each time and run past the hub's timeout on a machine with
// slow rc files; a new list (a refresh reads one at once) or a PATH change looks again. The zero Book is not usable;
// New makes one.
type Book struct {
	mu      sync.Mutex
	missTTL time.Duration
	timeout time.Duration
	found   map[string]string
	missed  map[string]miss
}

type miss struct {
	at     time.Time
	listed Listed
}

// New is a Book whose misses stand missTTL at most and whose lookups each get timeout.
func New(missTTL, timeout time.Duration) *Book {
	return &Book{missTTL: missTTL, timeout: timeout, found: map[string]string{}, missed: map[string]miss{}}
}

// Find is where the login shell finds bin, "" where it does not: the path found before while it is still an
// executable, "" while a miss stands for listed at now, else what lookup answers, remembered either way.
func (b *Book) Find(bin string, listed Listed, now time.Time, lookup func(context.Context, string) string) string {
	b.mu.Lock()
	path, hit := b.found[bin]
	last, missed := b.missed[bin]
	b.mu.Unlock()
	if hit && executable(path) {
		return path
	}
	if !hit && missed && last.listed == listed && now.Sub(last.at) < b.missTTL {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	path = lookup(ctx, bin)
	if path != "" && !executable(path) {
		path = ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if path != "" {
		b.found[bin] = path
		delete(b.missed, bin)
	} else {
		delete(b.found, bin)
		b.missed[bin] = miss{at: now, listed: listed}
	}
	return path
}

// Forget drops what the book knows of bin.
func (b *Book) Forget(bin string) {
	b.mu.Lock()
	delete(b.found, bin)
	delete(b.missed, bin)
	b.mu.Unlock()
}

func executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows")
}
