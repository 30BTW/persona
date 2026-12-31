package claude

import (
	"sync"
	"time"
)

// PaneGraceBook owns when the outside-session list first saw each Claude whose
// environment names an engine pane. Its lock is private: the node no longer
// keeps this map under its own connection lock. The zero value is ready.
type PaneGraceBook struct {
	mu   sync.Mutex
	seen map[int]PaneGraceSeen
}

// Observe records one sighting and reports whether the first sight is still
// inside grace. procStart tells a reused pid from the previous process.
func (g *PaneGraceBook) Observe(pid int, procStart string, now time.Time, grace, forget time.Duration) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return ObservePaneGrace(g.seenMap(), pid, procStart, now, grace, forget)
}

func (g *PaneGraceBook) seenMap() map[int]PaneGraceSeen {
	if g.seen == nil {
		g.seen = make(map[int]PaneGraceSeen)
	}
	return g.seen
}
