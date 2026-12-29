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
)

var (
	errToken       = errors.New("Linkwarden rejected the API key; replace it in extension settings")
	errUnavailable = errors.New("Linkwarden could not be reached; try again later")
	errNotFound    = errors.New("Linkwarden could not find that link")
	errRateLimited = errors.New("Linkwarden rate limit reached; try again later")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// close releases idle connections when the client is replaced, such as after
// credentials are removed or rotated. An in-flight call holds the same pointer
// and keeps reading it; the old client becomes unreachable once it finishes.
func (c *client) close() {
	if c == nil || c.http == nil {
		return
	}
	c.http.CloseIdleConnections()
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errors.New("Linkwarden API key is not configured")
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
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return context.Canceled
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		if isContextCanceled(ctx, err) {
			return context.Canceled
		}
		return errUnavailable
	}
	if len(data) > 4<<20 {
		// Drain a bounded remainder so the connection can be reused, then the
		// deferred Close still runs.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return errors.New("Linkwarden returned an oversized response")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		// Writes (out == nil) may return an empty body; reads must be complete.
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Linkwarden returned an empty response")
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Linkwarden returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		// Reads decode a JSON body, so 204 is a malformed response rather than
		// an empty zero value. Writes with out == nil legitimately use 204.
		if out != nil {
			return errors.New("Linkwarden returned an empty response")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Linkwarden rejected the link fields")
	default:
		return fmt.Errorf("Linkwarden returned HTTP %d", res.StatusCode)
	}
}

type searchResult struct {
	links      []link
	nextCursor int64
	hasMore    bool
}

func (c *client) search(ctx context.Context, query string, collectionID int64, cursor int64) (searchResult, error) {
	q := url.Values{}
	if query != "" {
		q.Set("searchQueryString", query)
	}
	if collectionID > 0 {
		q.Set("collectionId", strconv.FormatInt(collectionID, 10))
	}
	if cursor > 0 {
		q.Set("cursor", strconv.FormatInt(cursor, 10))
	}
	// The links are in data.links; data is an empty array when nothing matched.
	var out struct {
		Data json.RawMessage `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/search", q, nil, &out); err != nil {
		return searchResult{}, err
	}
	if len(out.Data) == 0 || out.Data[0] != '{' {
		return searchResult{}, nil
	}
	var found struct {
		Links      []link `json:"links"`
		NextCursor *int64 `json:"nextCursor"`
	}
	if err := json.Unmarshal(out.Data, &found); err != nil {
		return searchResult{}, errors.New("Linkwarden returned invalid JSON")
	}
	res := searchResult{links: found.Links}
	// A non-positive cursor is not a usable next page; treat 0 and negatives as
	// end-of-data so a server echoing cursor 0 cannot re-fetch the first page.
	if found.NextCursor != nil && *found.NextCursor > 0 {
		res.nextCursor = *found.NextCursor
		res.hasMore = true
	}
	return res, nil
}

// collectSearch follows the opaque cursor for up to pages pages. It walks from
// offset zero each time so page state stays small and replayable. A repeated
// cursor or an empty page ends the walk as a normal end, never a truncation.
func collectSearch(ctx context.Context, c *client, query string, collectionID int64, pages int) (items []link, serverMore bool, err error) {
	items, serverMore, _, err = collectSearchPages(ctx, c, query, collectionID, pages)
	return items, serverMore, err
}

// collectSearchPages is collectSearch that also reports how many search
// requests were made, so linkwarden_tags can disclose the scanned page count.
func collectSearchPages(ctx context.Context, c *client, query string, collectionID int64, pages int) (items []link, serverMore bool, scanned int, err error) {
	if pages < 1 {
		pages = 1
	}
	cursor := int64(0)
	seen := map[int64]bool{0: true}
	for range pages {
		res, err := c.search(ctx, query, collectionID, cursor)
		if err != nil {
			return nil, false, scanned, err
		}
		scanned++
		items = append(items, res.links...)
		// Stop only when the server signals the end (no positive nextCursor) or
		// repeats a cursor. An empty page with a fresh positive cursor still
		// advances: a concurrent deletion or server-side filter can empty one
		// page without ending the result set.
		if !res.hasMore || seen[res.nextCursor] {
			return items, false, scanned, nil
		}
		seen[res.nextCursor] = true
		cursor = res.nextCursor
	}
	return items, true, scanned, nil
}

// answer is what Linkwarden answers for a call other than the search: the result in response.
type answer[T any] struct {
	Response T `json:"response"`
}

func (c *client) collections(ctx context.Context) ([]collection, error) {
	var out answer[[]collection]
	err := c.do(ctx, http.MethodGet, "/collections", nil, nil, &out)
	return out.Response, err
}

func (c *client) link(ctx context.Context, id int64) (link, error) {
	var out answer[link]
	err := c.do(ctx, http.MethodGet, "/links/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out.Response, err
}

func (c *client) highlights(ctx context.Context, id int64) ([]highlight, error) {
	var out answer[[]highlight]
	err := c.do(ctx, http.MethodGet, "/links/"+strconv.FormatInt(id, 10)+"/highlights", nil, nil, &out)
	return out.Response, err
}

func (c *client) save(ctx context.Context, rawURL string) (link, error) {
	var out answer[link]
	err := c.do(ctx, http.MethodPost, "/links", nil, map[string]string{"url": rawURL}, &out)
	return out.Response, err
}

func (c *client) archive(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodPut, "/links/"+strconv.FormatInt(id, 10)+"/archive", nil, nil, nil)
}

// isContextCanceled recognizes a canceled request both through the wrapped
// transport error and the request context, so callers can match it with
// errors.Is even when a transport wraps the error in a non-sentinel string.
func isContextCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
