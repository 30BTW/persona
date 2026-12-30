package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	apiBase           = "https://dev.to/api"
	maxResponseBytes  = 4 << 20
	maxCacheEntries   = 64
	maxPathSeqEntries = 256
)

var errUnavailable = errors.New("DEV Community could not be reached; try again later")
var errNotFound = errors.New("DEV Community could not find that article")

type inputError string

func (e inputError) Error() string { return string(e) }

type client struct {
	base     string
	http     *http.Client
	mu       sync.Mutex
	cache    map[string]cached
	nextSeq  uint64
	floorSeq uint64
	pathSeq  map[string]uint64
	clock    func() time.Time
}

type cached struct {
	data []byte
	at   time.Time
	seq  uint64
}

func newClient(base string) *client {
	return &client{base: strings.TrimRight(base, "/"), http: &http.Client{
		Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, cache: map[string]cached{}, pathSeq: map[string]uint64{}}
}

func (c *client) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

func (c *client) get(ctx context.Context, path string, fresh time.Duration) ([]byte, error) {
	data, freshHit, seq, err := c.fetchSeq(ctx, path, fresh)
	if err != nil {
		return data, err
	}
	if !freshHit {
		c.storeCacheSeq(path, seq, data)
	}
	return data, nil
}

func (c *client) currentCached(path string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.cache[path]
	if !ok {
		return nil, false
	}
	return bytes.Clone(cur.data), true
}

func (c *client) fetchSeq(ctx context.Context, path string, fresh time.Duration) ([]byte, bool, uint64, error) {
	c.mu.Lock()
	if old, ok := c.cache[path]; ok && fresh > 0 {
		if age := c.now().Sub(old.at); age >= 0 && age < fresh {
			out := bytes.Clone(old.data)
			c.mu.Unlock()
			return out, true, 0, nil
		}
	}
	c.nextSeq++
	seq := c.nextSeq
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, false, seq, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		// A non-nil body can survive a transport/redirect error; close it so
		// connections are not leaked.
		if res != nil && res.Body != nil {
			res.Body.Close()
		}
		transportErr := transportError(ctx, err)
		if cur, ok := c.currentCached(path); ok {
			return cur, false, seq, fmt.Errorf("cached DEV data is stale: %w", transportErr)
		}
		return nil, false, seq, transportErr
	}
	defer res.Body.Close()

	// Classify HTTP status before reading the response body so an oversized or
	// truncated error page cannot mask 404 (or non-200) classification.
	if res.StatusCode == http.StatusNotFound {
		c.evictCacheSeq(path, seq)
		return nil, false, seq, errNotFound
	}
	if res.StatusCode != http.StatusOK {
		if cur, ok := c.currentCached(path); ok {
			return cur, false, seq, fmt.Errorf("cached DEV data is stale: HTTP %d", res.StatusCode)
		}
		return nil, false, seq, fmt.Errorf("DEV returned HTTP %d", res.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return nil, false, seq, transportError(ctx, err)
	}
	if len(data) > maxResponseBytes {
		return nil, false, seq, errors.New("DEV returned an oversized response")
	}
	if !json.Valid(data) {
		return nil, false, seq, errors.New("DEV returned invalid JSON")
	}
	return data, false, seq, nil
}

func (c *client) recordPathSeqLocked(path string, seq uint64) {
	if c.pathSeq == nil {
		c.pathSeq = map[string]uint64{}
	}
	c.pathSeq[path] = seq
	for len(c.pathSeq) > maxPathSeqEntries {
		var oldestPath string
		var oldestSeq uint64
		for k, s := range c.pathSeq {
			if k == path {
				continue
			}
			if oldestPath == "" || s < oldestSeq || (s == oldestSeq && k < oldestPath) {
				oldestPath, oldestSeq = k, s
			}
		}
		if oldestPath == "" {
			break
		}
		delete(c.pathSeq, oldestPath)
		if oldestSeq > c.floorSeq {
			c.floorSeq = oldestSeq
		}
	}
}

func (c *client) storeCacheSeq(path string, seq uint64, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq == 0 || seq <= c.floorSeq || seq <= c.pathSeq[path] {
		return
	}
	if c.cache == nil {
		c.cache = map[string]cached{}
	}
	c.recordPathSeqLocked(path, seq)
	c.cache[path] = cached{data: bytes.Clone(data), at: c.now(), seq: seq}
	for len(c.cache) > maxCacheEntries {
		var oldest string
		var oldestAt time.Time
		var oldestSeq uint64
		for k, entry := range c.cache {
			if k == path {
				continue
			}
			if oldest == "" || entry.at.Before(oldestAt) ||
				(entry.at.Equal(oldestAt) && (entry.seq < oldestSeq || (entry.seq == oldestSeq && k < oldest))) {
				oldest, oldestAt, oldestSeq = k, entry.at, entry.seq
			}
		}
		if oldest == "" {
			break
		}
		delete(c.cache, oldest)
	}
}

func (c *client) evictCacheSeq(path string, seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq == 0 {
		return
	}
	if existing, ok := c.cache[path]; ok && seq >= existing.seq {
		delete(c.cache, path)
	}
	if seq > c.floorSeq && seq > c.pathSeq[path] {
		c.recordPathSeqLocked(path, seq)
	}
}

func (c *client) getJSONWithSource(ctx context.Context, path string, fresh time.Duration, out any, badShape string) (bool, error) {
	data, freshHit, seq, err := c.fetchSeq(ctx, path, fresh)
	if err != nil {
		return false, err
	}
	// Fail closed on an empty, whitespace-only or literal-null body: decoding
	// null into a slice/struct succeeds and would otherwise fabricate an empty
	// list or a zero-value article.
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, errors.New(badShape)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return false, errors.New(badShape)
	}
	if !freshHit {
		c.storeCacheSeq(path, seq, data)
	}
	return freshHit, nil
}

// transportError preserves context cancellation/deadline as the sentinel so
// callers can skip recording an aborted read; other transport failures carry
// the redacted underlying detail.
func transportError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error()))
}

func (c *client) articlesWithSource(ctx context.Context, tag string, page int) ([]article, bool, error) {
	if page < 1 || page > 20 {
		return nil, false, inputError("page must be between 1 and 20")
	}
	q := url.Values{"per_page": {"30"}, "page": {strconv.Itoa(page)}}
	if tag != "" {
		q.Set("tag", tag)
	}
	var out []article
	fromCache, err := c.getJSONWithSource(ctx, "/articles?"+q.Encode(), 2*time.Minute, &out, "DEV returned an unexpected article list")
	if err != nil {
		return nil, false, err
	}
	return out, fromCache, nil
}

func (c *client) articles(ctx context.Context, tag string, page int) ([]article, error) {
	out, _, err := c.articlesWithSource(ctx, tag, page)
	return out, err
}

func (c *client) articleWithSource(ctx context.Context, id int64) (article, bool, error) {
	if id <= 0 {
		return article{}, false, inputError("invalid article ID")
	}
	var out article
	fromCache, err := c.getJSONWithSource(ctx, "/articles/"+strconv.FormatInt(id, 10), 5*time.Minute, &out, "DEV returned an unexpected article")
	if err != nil {
		return article{}, false, err
	}
	return out, fromCache, nil
}

func (c *client) article(ctx context.Context, id int64) (article, error) {
	out, _, err := c.articleWithSource(ctx, id)
	return out, err
}

func (c *client) commentsWithSource(ctx context.Context, id int64) ([]comment, bool, error) {
	if id <= 0 {
		return nil, false, inputError("invalid article ID")
	}
	var out []comment
	fromCache, err := c.getJSONWithSource(ctx, "/comments?a_id="+strconv.FormatInt(id, 10), 5*time.Minute, &out, "DEV returned an unexpected comment thread")
	if err != nil {
		return nil, false, err
	}
	return out, fromCache, nil
}

func (c *client) comments(ctx context.Context, id int64) ([]comment, error) {
	out, _, err := c.commentsWithSource(ctx, id)
	return out, err
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
