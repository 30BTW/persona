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
	errToken         = errors.New("Jellyfin rejected the API key; replace it in extension settings")
	errUnavailable   = errors.New("Jellyfin could not be reached; try again later")
	errNotFound      = errors.New("Jellyfin could not find that media item")
	errRateLimited   = errors.New("Jellyfin rate limit reached; try again later")
	errEmptyResponse = errors.New("Jellyfin returned an empty response")
	errInvalidJSON   = errors.New("Jellyfin returned invalid JSON")
	errOversized     = errors.New("Jellyfin returned an oversized response")
	errNotConfigured = errors.New("Jellyfin API key is not configured")
)

type client struct {
	base, token string
	http        *http.Client
	// doer is the request executor; http is retained for idle-connection
	// cleanup and is the default doer in production.
	doer httpDoer
}

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

func newClient(base, token string) *client {
	hc := &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &client{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(token), http: hc, doer: hc}
}

// do performs one request. Calls that decode into out are reads and fail closed
// on an empty/null/204 body; write calls pass out=nil and may legitimately
// return an empty 200/204.
func (c *client) do(ctx context.Context, method, path string, query url.Values, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.token == "" {
		return errNotConfigured
	}
	if strings.ContainsAny(c.token, `",`+"\r\n") {
		return errors.New("Jellyfin API key contains characters that are not allowed")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	// Jellyfin reads the token from this header; X-Emby-Token only counts when its legacy authorization option is on,
	// which is off by default.
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.token+`"`)
	req.Header.Set("Accept", "application/json")
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	doer := c.doer
	if doer == nil {
		doer = c.http
	}
	if doer == nil {
		doer = ext.NewSafeHTTPClient(20 * time.Second)
	} else if hc, ok := doer.(*http.Client); ok {
		doer = ext.CloneNoRedirectClient(hc)
	}
	res, err := doer.Do(req)
	if err != nil {
		// A non-nil response can accompany a transport/redirect error; close
		// its body so the connection is released instead of leaking.
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if errors.Is(err, context.Canceled) {
			// Preserve the original cancellation chain so callers can detect it
			// and avoid polluting lastErr; do not flatten it with %s/%v.
			return err
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	if len(data) > 4<<20 {
		return errOversized
	}
	read := out != nil
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		trimmed := bytes.TrimSpace(data)
		if read {
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return errEmptyResponse
			}
			if err := json.Unmarshal(trimmed, out); err != nil {
				return errInvalidJSON
			}
			return nil
		}
		// Writes may return an empty body or a single null.
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil
		}
		if out != nil {
			if err := json.Unmarshal(trimmed, out); err != nil {
				return errInvalidJSON
			}
		}
		return nil
	case http.StatusNoContent:
		if read {
			return errEmptyResponse
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	default:
		return fmt.Errorf("Jellyfin returned HTTP %d", res.StatusCode)
	}
}

func (c *client) currentUser(ctx context.Context) (user, error) {
	var out user
	if err := c.do(ctx, http.MethodGet, "/Users/Me", nil, &out); err != nil {
		return user{}, err
	}
	if out.ID == "" || !validMediaID(out.ID) {
		return user{}, errors.New("Jellyfin returned an invalid current user ID")
	}
	return out, nil
}

// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
const maxQueryChars = 200

// maxStartIndex bounds every startIndex accepted from page state, UI actions
// and tools; the client rejects anything larger as well.
const maxStartIndex = 1_000_000

func (c *client) items(ctx context.Context, userID, view, query string, start int) (itemPage, error) {
	if !validMediaID(userID) || start < 0 || start > maxStartIndex {
		return itemPage{}, errors.New("invalid user or start index")
	}
	path := "/Items"
	q := url.Values{"userId": {userID}, "startIndex": {strconv.Itoa(start)}, "limit": {"30"}, "enableUserData": {"true"}, "fields": {"Overview,SeriesName,SeasonName"}}
	switch view {
	case "resume":
		path = "/UserItems/Resume"
	case "favorites":
		q.Set("filters", "IsFavorite")
		q.Set("sortBy", "SortName")
		q.Set("sortOrder", "Ascending")
	case "search":
		query = strings.TrimSpace(query)
		if query == "" || len([]rune(query)) > maxQueryChars || !validSearchQuery(query) {
			return itemPage{}, errors.New("search requires at most 200 characters without control characters")
		}
		q.Set("searchTerm", query)
		q.Set("sortBy", "SortName")
		q.Set("sortOrder", "Ascending")
	default:
		return itemPage{}, errors.New("invalid media library view")
	}
	var out itemPage
	err := c.do(ctx, http.MethodGet, path, q, &out)
	return out, err
}

func (c *client) item(ctx context.Context, userID, itemID string) (mediaItem, error) {
	if !validMediaID(userID) || !validMediaID(itemID) {
		return mediaItem{}, errors.New("invalid media item ID")
	}
	var out mediaItem
	err := c.do(ctx, http.MethodGet, "/Users/"+userID+"/Items/"+itemID, nil, &out)
	return out, err
}

func (c *client) favorite(ctx context.Context, userID, itemID string, favorite bool) error {
	if !validMediaID(userID) || !validMediaID(itemID) {
		return errors.New("invalid media item ID")
	}
	method := http.MethodPost
	if !favorite {
		method = http.MethodDelete
	}
	q := url.Values{"userId": {userID}}
	return c.do(ctx, method, "/UserFavoriteItems/"+itemID, q, nil)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
