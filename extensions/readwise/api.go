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
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const apiBase = "https://readwise.io/api/v3"

var (
	errToken       = errors.New("Readwise rejected the access token; replace it in extension settings")
	errUnavailable = errors.New("Readwise could not be reached; try again later")
	errNotFound    = errors.New("Readwise could not find that document")
	errRateLimited = errors.New("Readwise rate limit reached; try again later")
)

// redactedError keeps the unavailable sentinel and the underlying transport
// cause in the error chain while exposing only a redacted message.
type redactedError struct {
	kind  error
	cause error
	msg   string
}

func (e *redactedError) Error() string {
	return e.kind.Error() + ": " + e.msg
}

func (e *redactedError) Unwrap() []error {
	if e.cause != nil {
		return []error{e.kind, e.cause}
	}
	return []error{e.kind}
}

func wrapRedacted(cause error, token string) error {
	msg := ""
	if cause != nil {
		msg = redactSecrets(cause.Error(), token)
	}
	return &redactedError{kind: errUnavailable, cause: cause, msg: msg}
}

type client struct {
	base, token string
	http        *http.Client
}

func validToken(token string) error {
	if token == "" || len(token) > 256 || !utf8.ValidString(token) ||
		strings.ContainsFunc(token, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) {
		return errors.New("Readwise access token is invalid; enter it again in extension settings")
	}
	return nil
}

func newClient(base, token string) *client {
	return &client{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errors.New("Readwise access token is not configured")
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
		return wrapRedacted(err, c.token)
	}
	req.Header.Set("Authorization", "Token "+c.token)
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
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return wrapRedacted(err, c.token)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return wrapRedacted(err, c.token)
	}
	if len(data) > 8<<20 {
		return errors.New("Readwise returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Readwise returned an empty JSON response")
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Readwise returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errors.New("Readwise returned no content for a JSON request")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest:
		return errors.New("Readwise rejected the document fields")
	default:
		return fmt.Errorf("Readwise returned HTTP %d", res.StatusCode)
	}
}

func listQuery(params listParams) url.Values {
	q := url.Values{}
	if params.ID != "" {
		q.Set("id", params.ID)
	}
	if params.Location != "" {
		q.Set("location", params.Location)
	}
	if params.Category != "" {
		q.Set("category", params.Category)
	}
	if params.HTML {
		q.Set("withHtmlContent", "true")
	}
	if params.Cursor != "" {
		q.Set("pageCursor", params.Cursor)
	}
	return q
}

func (c *client) list(ctx context.Context, params listParams) (listPage, error) {
	var page listPage
	err := c.do(ctx, http.MethodGet, "/list/", listQuery(params), nil, &page)
	return page, err
}

func (c *client) highlights(ctx context.Context, parentID string) ([]document, error) {
	var out []document
	cursor, seen := "", map[string]bool{}
	for range 4 {
		page, err := c.list(ctx, listParams{Category: "highlight", Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Results {
			if item.ParentID == parentID {
				out = append(out, item)
			}
		}
		if page.Cursor == "" {
			break
		}
		if seen[page.Cursor] {
			return nil, errors.New("Readwise repeated its pagination cursor")
		}
		seen[page.Cursor], cursor = true, page.Cursor
	}
	return out, nil
}

func (c *client) save(ctx context.Context, rawURL string) (document, error) {
	var out document
	err := c.do(ctx, http.MethodPost, "/save/", nil, map[string]string{"url": rawURL}, &out)
	return out, err
}

func (c *client) update(ctx context.Context, id string, patch updatePatch) error {
	return c.do(ctx, http.MethodPatch, "/update/"+url.PathEscape(id)+"/", nil, patch, nil)
}
