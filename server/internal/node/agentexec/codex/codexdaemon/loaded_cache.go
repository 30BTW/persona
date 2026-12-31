package codexdaemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// DefaultLoadedCacheTTL bounds how long background joins share one paginated
// thread/loaded/list snapshot (#13578).
const DefaultLoadedCacheTTL = 2 * time.Second

type loadedFlight struct {
	done chan struct{}
	set  map[string]bool
	err  error
}

// LoadedCache holds the latest paginated thread/loaded/list snapshot for one
// app-server connection and coalesces concurrent callers into a single RPC.
// Zero value is ready to use.
type LoadedCache struct {
	mu     sync.Mutex
	at     time.Time
	set    map[string]bool
	active *loadedFlight
}

// Note records a fresh loaded thread ID list at at.
func (c *LoadedCache) Note(ids []string, at time.Time) {
	set := make(map[string]bool, len(ids))
	for _, raw := range ids {
		set[raw] = true
	}
	c.mu.Lock()
	c.set = set
	c.at = at
	c.mu.Unlock()
}

// Get returns the loaded thread ID set, reusing a recent snapshot when fresh is
// false and coalescing concurrent fetches.
func (c *LoadedCache) Get(ctx, ownerCtx context.Context, fresh bool, ttl, wait time.Duration, fetch func(context.Context) ([]string, error)) (map[string]bool, error) {
	c.mu.Lock()
	if !fresh && c.set != nil && time.Since(c.at) < ttl {
		set := c.set
		c.mu.Unlock()
		return set, nil
	}
	if f := c.active; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.set, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &loadedFlight{done: make(chan struct{})}
	c.active = f
	c.mu.Unlock()

	go func() {
		lctx, cancel := context.WithTimeout(ownerCtx, wait)
		ids, err := fetch(lctx)
		cancel()
		var set map[string]bool
		if err == nil {
			set = make(map[string]bool, len(ids))
			for _, raw := range ids {
				set[raw] = true
			}
		}
		f.set, f.err = set, err
		c.mu.Lock()
		if c.active == f {
			c.active = nil
		}
		c.mu.Unlock()
		close(f.done)
	}()

	select {
	case <-f.done:
		return f.set, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type loadedListParams struct {
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor,omitempty"`
}

// ListLoadedThreads paginates thread/loaded/list through call and returns all
// loaded thread IDs, rejecting repeated cursors.
func ListLoadedThreads(ctx context.Context, call func(ctx context.Context, method string, params, reply any) error) ([]string, error) {
	var ids []string
	cursor := ""
	seen := map[string]bool{}
	for {
		var page struct {
			Data       json.RawMessage `json:"data"`
			NextCursor *string         `json:"nextCursor"`
		}
		p := loadedListParams{Limit: 100, Cursor: cursor}
		if err := call(ctx, "thread/loaded/list", p, &page); err != nil {
			return nil, err
		}
		raw := bytes.TrimSpace(page.Data)
		if len(raw) == 0 || raw[0] != '[' {
			return nil, errors.New("app-server thread/loaded/list response missing data array")
		}
		var pageIDs []string
		if err := json.Unmarshal(raw, &pageIDs); err != nil {
			return nil, err
		}
		ids = append(ids, pageIDs...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			return ids, nil
		}
		cursor = *page.NextCursor
		if seen[cursor] {
			return nil, errors.New("app-server returned repeated pagination cursor")
		}
		seen[cursor] = true
	}
}
