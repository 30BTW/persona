package assistant

import (
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

// w122WindowCatalog caches a launcher's declared model windows. A failed
// read is cached as well, so a Codex without the debug subcommand is not
// invoked on every recovery attempt.
type w122WindowCatalog struct {
	mu  sync.Mutex
	at  map[string]time.Time
	got map[string]map[string]int
}

// W122NewWindowCatalog builds an empty window catalog cache.
func W122NewWindowCatalog() *w122WindowCatalog {
	return &w122WindowCatalog{at: map[string]time.Time{}, got: map[string]map[string]int{}}
}

// Windows returns key's cached windows while fresh; otherwise it loads the
// raw `codex debug models` output through load and parses it. The load/parse
// error is returned alongside the (possibly nil) windows so the node can log.
func (c *w122WindowCatalog) Windows(key string, now time.Time, ttl time.Duration, load func() ([]byte, error)) (map[string]int, error) {
	c.mu.Lock()
	if at, ok := c.at[key]; ok && !now.Before(at) && now.Sub(at) < ttl {
		w := maps.Clone(c.got[key])
		c.mu.Unlock()
		return w, nil
	}
	c.mu.Unlock()
	if load == nil {
		return nil, errors.New("assistant: nil codex window loader")
	}
	var windows map[string]int
	out, err := load()
	if err == nil {
		windows, err = assistantrecovery.CodexWindows(out)
	}
	c.mu.Lock()
	if c.at == nil || len(c.at) > 64 {
		c.at, c.got = map[string]time.Time{}, map[string]map[string]int{}
	}
	c.at[key], c.got[key] = now, maps.Clone(windows)
	c.mu.Unlock()
	return windows, err
}
