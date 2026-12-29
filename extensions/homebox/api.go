package main

import (
	"bytes"
	"context"
	"crypto/rand"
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
	errToken            = errors.New("Homebox rejected the API token; replace it in extension settings")
	errUnavailable      = errors.New("Homebox could not be reached; try again later")
	errNotFound         = errors.New("Homebox could not find that entity")
	errRateLimited      = errors.New("Homebox rate limit reached; try again later")
	errNotConfigured    = errors.New("Homebox API token is not configured")
	errEmptyResponse    = errors.New("Homebox returned an empty response")
	errInvalidJSON      = errors.New("Homebox returned invalid JSON")
	errOversized        = errors.New("Homebox returned an oversized response")
	errCreatedMissingID = errors.New("Homebox returned a created entity without an id")
)

type client struct {
	base, token string
	reviewScope string // Discard outstanding warranty previews on any connection replacement.
	http        *http.Client
}

func newClient(base, token string) *client {
	base = strings.TrimRight(base, "/")
	if base != "" && !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	return &client{base: base, token: strings.TrimSpace(token), reviewScope: rand.Text(), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do performs a request. bodyPresent reports whether a non-empty JSON body
// (other than a single null) was read, so write callers can tell a genuinely
// empty success response from an object that is missing required fields.
func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.token == "" {
		return false, errNotConfigured
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return false, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return false, fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	} else {
		httpClient = ext.CloneNoRedirectClient(httpClient)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		// net/http may return a non-nil response alongside a redirect/transport
		// error; close its body so the connection is not leaked.
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if errors.Is(err, context.Canceled) {
			// Preserve the original cancellation chain so callers can detect it
			// and avoid polluting lastErr; do not flatten it with %s/%v.
			return false, err
		}
		return false, fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, err
		}
		return false, fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	if len(data) > 4<<20 {
		return false, errOversized
	}

	read := method == http.MethodGet
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		trimmed := bytes.TrimSpace(data)
		bodyPresent := len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
		if read {
			if !bodyPresent {
				return false, errEmptyResponse
			}
			if out != nil {
				if err := json.Unmarshal(trimmed, out); err != nil {
					return false, errInvalidJSON
				}
			}
			return true, nil
		}
		// Writes legitimately return an empty body or a single null: neither
		// carries an entity. Any other body must be a JSON object we parsed.
		if !bodyPresent {
			return false, nil
		}
		if out != nil {
			if err := json.Unmarshal(trimmed, out); err != nil {
				return false, errInvalidJSON
			}
		}
		return true, nil
	case http.StatusNoContent:
		if read {
			return false, errEmptyResponse
		}
		return false, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, errToken
	case http.StatusNotFound:
		return false, errNotFound
	case http.StatusTooManyRequests:
		return false, errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return false, errors.New("Homebox rejected the operation; check the fields and permissions")
	default:
		return false, fmt.Errorf("Homebox returned HTTP %d", res.StatusCode)
	}
}

// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
const maxQueryChars = 200

const entityPageSize = 30

func (c *client) entities(ctx context.Context, query string, page int) (entityPage, error) {
	if page < 1 || page > 100000 {
		return entityPage{}, errors.New("invalid page number")
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(entityPageSize)}, "orderBy": {"updatedAt"}, "orderDirection": {"desc"}}
	if query = strings.TrimSpace(query); query != "" {
		if !validSearchQuery(query) {
			return entityPage{}, errors.New("search query must be at most 200 characters without control characters")
		}
		q.Set("q", query)
	}
	var out entityPage
	_, err := c.do(ctx, http.MethodGet, "/v1/entities", q, nil, &out)
	return out, err
}

func (c *client) entity(ctx context.Context, id string) (entity, error) {
	if !validEntityID(id) {
		return entity{}, errors.New("invalid Homebox entity ID")
	}
	var out entity
	_, err := c.do(ctx, http.MethodGet, "/v1/entities/"+id, nil, nil, &out)
	return out, err
}

func (c *client) entityTypes(ctx context.Context) ([]entityType, error) {
	var out []entityType
	_, err := c.do(ctx, http.MethodGet, "/v1/entity-types", nil, nil, &out)
	return out, err
}

func (c *client) locations(ctx context.Context) ([]treeItem, error) {
	var out []treeItem
	_, err := c.do(ctx, http.MethodGet, "/v1/entities/tree", url.Values{"withItems": {"false"}}, nil, &out)
	return out, err
}

func (c *client) tags(ctx context.Context) ([]tag, error) {
	var out []tag
	_, err := c.do(ctx, http.MethodGet, "/v1/tags", nil, nil, &out)
	return out, err
}

func (c *client) createItem(ctx context.Context, typeID, locationID, name, description string, quantity float64, tagIDs []string) (entity, error) {
	if !validEntityID(typeID) || !validEntityID(locationID) {
		return entity{}, errors.New("a discovered type and location are required")
	}
	body := map[string]any{"entityTypeId": typeID, "parentId": locationID, "name": name, "description": description, "quantity": quantity, "tagIds": tagIDs}
	var out entity
	bodyPresent, err := c.do(ctx, http.MethodPost, "/v1/entities", nil, body, &out)
	if err != nil {
		return entity{}, err
	}
	// A 204/empty/null write response carries no id: accept it as success
	// without inventing one. A non-empty JSON object that omits id is a
	// malformed server response and must not be cached as an id-less success.
	if out.ID == "" {
		if bodyPresent {
			return entity{}, errCreatedMissingID
		}
		return entity{}, nil
	}
	if !validEntityID(out.ID) {
		return entity{}, errors.New("Homebox returned an invalid created entity id")
	}
	return out, nil
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
