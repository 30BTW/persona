package launchhook

// Where a node's login shell found each agent CLI before a launch, and where it found none (#35407): agentExecutable
// in the node root asks the login shell only when the CLI is not on disk, and remembers the answer here.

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

// ExecutableBook is where the login shell found each CLI, and when and against which list it found none. A miss
// stands while the list it was looked up against does, so that an ordinary read (a launchers.list looks for the Codex
// App's codex on every read) does not start a login shell each time and run past the hub's timeout on a machine with
// slow rc files; a new list (a refresh reads one at once) or a PATH change looks again. A miss the shell settled (it
// ran the lookup to the end) stands missTTL; one it did not (it exited first or timed out) only retryAfter. The zero
// ExecutableBook is not usable; NewExecutableBook makes one.
type ExecutableBook struct {
	mu         sync.Mutex
	missTTL    time.Duration
	retryAfter time.Duration
	timeout    time.Duration
	entries    map[string]executableEntry
	started    uint64 // lookups started so far: each one's number orders their answers
}

// executableEntry is the last answer for one CLI: a path, or a miss looked up at at against listed that stands ttl.
// seq is the number of the lookup that gave it.
type executableEntry struct {
	path   string
	at     time.Time
	ttl    time.Duration
	listed Listed
	seq    uint64
}

// NewExecutableBook is an ExecutableBook whose settled misses stand missTTL at most, unsettled ones retryAfter, and
// whose lookups each get timeout.
func NewExecutableBook(missTTL, retryAfter, timeout time.Duration) *ExecutableBook {
	return &ExecutableBook{missTTL: missTTL, retryAfter: retryAfter, timeout: timeout,
		entries: map[string]executableEntry{}}
}

// Find is where the login shell finds bin, "" where it does not: the path found before while it is still an
// executable, "" while a miss stands for listed at now, else what lookup answers (the path, and whether the shell
// settled the lookup), remembered either way. An answer is remembered only while no lookup started after it has
// answered: two reads that look at once never let the older answer replace the newer one.
func (b *ExecutableBook) Find(bin string, listed Listed, now time.Time,
	lookup func(context.Context, string) (path string, settled bool)) string {
	b.mu.Lock()
	last, known := b.entries[bin]
	b.mu.Unlock()
	if known && last.path != "" && isExecutable(last.path) {
		return last.path
	}
	if known && last.path == "" && last.listed == listed && now.Sub(last.at) < last.ttl {
		return ""
	}
	b.mu.Lock()
	b.started++
	seq := b.started
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	path, settled := lookup(ctx, bin)
	if path != "" && !isExecutable(path) {
		path = ""
	}
	ttl := b.missTTL
	if !settled {
		ttl = b.retryAfter
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if newer, ok := b.entries[bin]; ok && newer.seq > seq {
		if newer.path != "" {
			return newer.path
		}
		return path
	}
	b.entries[bin] = executableEntry{path: path, at: now, ttl: ttl, listed: listed, seq: seq}
	return path
}

// Forget drops what the book knows of bin.
func (b *ExecutableBook) Forget(bin string) {
	b.mu.Lock()
	delete(b.entries, bin)
	b.mu.Unlock()
}

func isExecutable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows")
}
