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
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBody = 4 << 20

var (
	errToken           = errors.New("Miniflux rejected the API key; replace it in extension settings")
	errUnavailable     = errors.New("Miniflux could not be reached; try again later")
	errNotFound        = errors.New("Miniflux could not find that item")
	errRateLimited     = errors.New("Miniflux rate limit reached; try again later")
	errTooManyFeeds    = errors.New("Miniflux returned too many feeds")
	errTooManyCounters = errors.New("Miniflux returned too many feed counters")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errors.New("Miniflux API key is not configured")
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Auth-Token", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
			return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	defer func() {
		// Drain a bounded remainder so the connection can be reused, then close.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
	}()
	data, err := ext.ReadBounded(res.Body, maxResponseBody)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Miniflux returned an oversized response")
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, ctxErr)
		}
		return errUnavailable
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			// Write calls pass no output and legitimately return an empty 200/201.
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			// Reads must fail closed rather than decode a blank or null body into a zero value.
			return errors.New("Miniflux returned an empty response")
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			if errors.Is(err, errTooManyFeeds) || errors.Is(err, errTooManyCounters) {
				return err
			}
			return errors.New("Miniflux returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Miniflux rejected the operation; check the request and filters")
	default:
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			return errors.New("Miniflux redirected the request; redirects are not allowed")
		}
		return fmt.Errorf("Miniflux returned HTTP %d", res.StatusCode)
	}
}

const maxQueryChars = 200

const (
	// maxFeeds bounds the decoded feed list and maxCounterEntries bounds both
	// counter maps together so a hostile response cannot grow memory without limit.
	maxFeeds          = 5000
	maxCounterEntries = 50000
)

// feeds lists the configured account's subscriptions with a bounded body.
func (c *client) feeds(ctx context.Context) ([]feed, error) {
	var out feedList
	if err := c.do(ctx, http.MethodGet, "/v1/feeds", nil, nil, &out); err != nil {
		return nil, err
	}
	return []feed(out), nil
}

// feedCounters reads per-feed read and unread counts. Missing entries are zero
// and negative counts are clamped to zero.
func (c *client) feedCounters(ctx context.Context) (reads, unreads map[string]int, err error) {
	var raw feedCounters
	if err := c.do(ctx, http.MethodGet, "/v1/feeds/counters", nil, nil, &raw); err != nil {
		return nil, nil, err
	}
	normalize := func(in map[string]int) map[string]int {
		out := make(map[string]int, len(in))
		for key, value := range in {
			if value < 0 {
				value = 0
			}
			out[key] = value
		}
		return out
	}
	return normalize(raw.Reads), normalize(raw.Unreads), nil
}

func (c *client) entries(ctx context.Context, view, query string, offset int, feedID int64) (entryPage, error) {
	if view != "unread" && view != "starred" && view != "search" {
		return entryPage{}, errors.New("view must be unread, starred or search")
	}
	if offset < 0 {
		return entryPage{}, errors.New("offset must not be negative")
	}
	if feedID < 0 {
		return entryPage{}, errors.New("feed ID must be positive")
	}
	if len([]rune(query)) > maxQueryChars || strings.ContainsRune(query, 0) {
		return entryPage{}, errors.New("invalid search text")
	}
	q := url.Values{"limit": {"50"}, "offset": {strconv.Itoa(offset)}, "direction": {"desc"}, "order": {"published_at"}}
	switch view {
	case "unread":
		q.Set("status", "unread")
	case "starred":
		q.Set("starred", "true")
	case "search":
		if strings.TrimSpace(query) == "" {
			return entryPage{}, errors.New("search text is required")
		}
		q.Set("search", query)
	}
	path := "/v1/entries"
	if feedID > 0 {
		path = "/v1/feeds/" + strconv.FormatInt(feedID, 10) + "/entries"
	}
	var out entryPage
	err := c.do(ctx, http.MethodGet, path, q, nil, &out)
	return out, err
}

func (c *client) entry(ctx context.Context, id int64) (entry, error) {
	var out entry
	if id <= 0 {
		return out, errors.New("entry ID must be positive")
	}
	err := c.do(ctx, http.MethodGet, "/v1/entries/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out, err
}

func (c *client) markRead(ctx context.Context, id int64) error {
	if id <= 0 {
		return errors.New("entry ID must be positive")
	}
	return c.do(ctx, http.MethodPut, "/v1/entries", nil, map[string]any{"entry_ids": []int64{id}, "status": "read"}, nil)
}

func (c *client) toggleBookmark(ctx context.Context, id int64) error {
	if id <= 0 {
		return errors.New("entry ID must be positive")
	}
	return c.do(ctx, http.MethodPut, "/v1/entries/"+strconv.FormatInt(id, 10)+"/bookmark", nil, nil, nil)
}

func safeArticleLink(raw string) string {
	return safeHTTPSLink(raw)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
