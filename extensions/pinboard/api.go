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

var (
	errToken         = errors.New("Pinboard rejected the API token; replace it in extension settings")
	errUnavailable   = errors.New("Pinboard could not be reached; try again later")
	errRateLimited   = errors.New("Pinboard rate limit reached; try again later")
	errNotConfigured = errors.New("Pinboard API token is not configured")
	errEmptyResponse = errors.New("Pinboard returned an empty response")
	errInvalidJSON   = errors.New("Pinboard returned invalid JSON")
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

func (c *client) do(ctx context.Context, path string, query url.Values, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.token == "" {
		// Carry a stable code so a read-tool refusal is valid under conformance.
		return &ext.Error{Code: "not_configured", Message: errNotConfigured.Error()}
	}
	if query == nil {
		query = url.Values{}
	}
	query.Set("auth_token", c.token)
	query.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return errUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.URL.RawQuery = query.Encode()
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	} else {
		httpClient = ext.CloneNoRedirectClient(httpClient)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		// Preserve cancellation so record() does not treat a canceled request as
		// a backend failure; the chain is kept with errors.Is.
		if errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		// Transport errors can include the entire URL, including the token and private notes.
		return errUnavailable
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		return errUnavailable
	}
	if len(data) > 4<<20 {
		return errors.New("Pinboard returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			// Write endpoints may return an empty successful body.
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errEmptyResponse
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errInvalidJSON
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errEmptyResponse
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusTooManyRequests:
		return errRateLimited
	default:
		return fmt.Errorf("Pinboard returned HTTP %d", res.StatusCode)
	}
}

func validTags(value string) error {
	if value == "" {
		return nil
	}
	parts := strings.Fields(value)
	if len(parts) > 3 {
		return errors.New("Pinboard supports at most three tag filters")
	}
	for _, part := range parts {
		if len([]rune(part)) > 255 || strings.Contains(part, ",") {
			return errors.New("invalid Pinboard tag filter")
		}
	}
	return nil
}

func (c *client) recent(ctx context.Context, tags string) (bookmarkList, error) {
	if err := validTags(tags); err != nil {
		return nil, err
	}
	q := url.Values{"count": {"50"}}
	if tags != "" {
		q.Set("tag", tags)
	}
	var out bookmarkList
	err := c.do(ctx, "/posts/recent", q, &out)
	return out, err
}

func (c *client) all(ctx context.Context, tags string, start int) (bookmarkList, error) {
	if err := validTags(tags); err != nil {
		return nil, err
	}
	if start < 0 || start > maxArchiveStart {
		return nil, errors.New("start is out of range")
	}
	q := url.Values{"start": {strconv.Itoa(start)}, "results": {"50"}}
	if tags != "" {
		q.Set("tag", tags)
	}
	var out bookmarkList
	err := c.do(ctx, "/posts/all", q, &out)
	return out, err
}

func (c *client) tags(ctx context.Context) (tagList, error) {
	var out tagList
	err := c.do(ctx, "/tags/get", nil, &out)
	return out, err
}

func (c *client) add(ctx context.Context, rawURL, title, notes, tags string) error {
	q := url.Values{"url": {rawURL}, "description": {title}, "replace": {"no"}, "shared": {"no"}, "toread": {"yes"}}
	if notes != "" {
		q.Set("extended", notes)
	}
	if tags != "" {
		q.Set("tags", tags)
	}
	var result struct {
		ResultCode string `json:"result_code"`
	}
	if err := c.do(ctx, "/posts/add", q, &result); err != nil {
		return err
	}
	if result.ResultCode != "done" {
		return errors.New("Pinboard did not add the bookmark; it may already exist or the input was rejected")
	}
	return nil
}

func safeBookmarkLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return raw
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
