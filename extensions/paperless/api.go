package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxResponseBytes  = 4 << 20
	maxErrorBodyBytes = 4 << 10
	maxQueryChars     = 500
	maxPageNumber     = 100000
)

var (
	errToken            = errors.New("Paperless-ngx rejected the API token; replace it in extension settings")
	errUnavailable      = errors.New("Paperless-ngx could not be reached; try again later")
	errNotFound         = errors.New("Paperless-ngx could not find that document")
	errEndpointNotFound = errors.New("Paperless-ngx API endpoint was not found; check the instance URL")
	errPageNotFound     = errors.New("Paperless-ngx has no results for that page; request an earlier page")
	errRateLimited      = errors.New("Paperless-ngx rate limit reached; try again later")
	errInvalidInput     = errors.New("invalid Paperless-ngx input")
	errNotConfigured    = errors.New("Paperless-ngx is not configured")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(strings.TrimSpace(base), "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
}

var unconfiguredClient = newClient("", "")

func hasForbiddenTokenControl(raw string) bool {
	if raw == "" {
		return false
	}
	if !utf8.ValidString(raw) {
		return true
	}
	for _, r := range raw {
		if unicode.IsControl(r) || isUnsafeControl(r) {
			return true
		}
	}
	return false
}

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isUnsafeControl(r) {
			return false
		}
	}
	return true
}

func validQuery(query string) error {
	if !utf8.ValidString(query) {
		return fmt.Errorf("%w: search query must be valid UTF-8", errInvalidInput)
	}
	if utf8.RuneCountInString(query) > maxQueryChars {
		return fmt.Errorf("%w: search query must be at most 500 characters", errInvalidInput)
	}
	for _, r := range query {
		if isUnsafeControl(r) {
			return fmt.Errorf("%w: search query contains unsupported control characters", errInvalidInput)
		}
	}
	return nil
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactText(err.Error(), token))
}

func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	if c == nil || c.base == "" {
		return fmt.Errorf("%w: Paperless-ngx instance URL is not configured", errNotConfigured)
	}
	if _, err := instanceURL(c.base); err != nil {
		return fmt.Errorf("%w: %v", errInvalidInput, err)
	}
	if c.token == "" {
		return fmt.Errorf("%w: Paperless-ngx API token is not configured", errNotConfigured)
	}
	if !validToken(c.token) {
		return errToken
	}
	if c.http == nil {
		return errUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Token "+c.token)
	req.Header.Set("Accept", "application/json")
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusOK:
		data, err := ext.ReadBounded(res.Body, maxResponseBytes)
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return errors.New("Paperless-ngx returned an oversized response")
		}
		if err != nil {
			return sanitizeTransportError(ctx, err, c.token)
		}
		if err := decodeStrictAPIObject(data, out); err != nil {
			return errors.New("Paperless-ngx returned invalid JSON")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBodyBytes))
		return errToken
	case http.StatusNotFound:
		body, readErr := ext.ReadBounded(res.Body, maxErrorBodyBytes)
		if readErr == nil && query != nil && query.Get("page") != "" && isDRFInvalidPage(body) {
			return errPageNotFound
		}
		return errEndpointNotFound
	case http.StatusTooManyRequests:
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBodyBytes))
		return errRateLimited
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBodyBytes))
		return fmt.Errorf("Paperless-ngx returned HTTP %d", res.StatusCode)
	}
}

func isDRFInvalidPage(body []byte) bool {
	var payload struct {
		Detail string `json:"detail"`
	}
	if err := decodeStrictEnvelope(body, &payload, maxErrorBodyBytes, false); err != nil {
		return false
	}
	detail := strings.TrimSuffix(strings.TrimSpace(payload.Detail), ".")
	return strings.EqualFold(detail, "invalid page")
}

func parseNextPage(next *string, current int) (bool, int, error) {
	if next == nil {
		return false, 0, nil
	}
	raw := strings.TrimSpace(*next)
	if raw == "" {
		return false, 0, errors.New("Paperless-ngx returned an invalid next link")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false, 0, errors.New("Paperless-ngx returned an invalid next link")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false, 0, errors.New("Paperless-ngx returned an invalid next link")
	}
	vals := q["page"]
	if len(vals) != 1 {
		return false, 0, errors.New("Paperless-ngx returned a non-advancing page link")
	}
	nextPage, err := strconv.Atoi(vals[0])
	if err != nil || nextPage <= current || nextPage > maxPageNumber {
		return false, 0, errors.New("Paperless-ngx returned a non-advancing page link")
	}
	return true, nextPage, nil
}

func (c *client) documents(ctx context.Context, query string, pageNumber int) (documentPage, error) {
	if pageNumber < 1 || pageNumber > maxPageNumber {
		return documentPage{}, fmt.Errorf("%w: invalid page number", errInvalidInput)
	}
	q := url.Values{"page": {strconv.Itoa(pageNumber)}, "page_size": {"25"}, "ordering": {"-added"}}
	if query = strings.TrimSpace(query); query != "" {
		if err := validQuery(query); err != nil {
			return documentPage{}, err
		}
		q.Set("query", query)
	}
	var raw page[document]
	if err := c.get(ctx, "/api/documents/", q, &raw); err != nil {
		return documentPage{}, err
	}
	hasMore, nextPage, err := parseNextPage(raw.Next, pageNumber)
	if err != nil {
		return documentPage{}, err
	}
	return documentPage{
		Items:    raw.Results,
		Count:    max(0, raw.Count),
		HasMore:  hasMore,
		NextPage: nextPage,
	}, nil
}

func (c *client) document(ctx context.Context, id int64) (document, error) {
	if id <= 0 {
		return document{}, fmt.Errorf("%w: document ID must be positive", errInvalidInput)
	}
	var out document
	if err := c.get(ctx, "/api/documents/"+strconv.FormatInt(id, 10)+"/", nil, &out); err != nil {
		if errors.Is(err, errEndpointNotFound) {
			return document{}, errNotFound
		}
		return document{}, err
	}
	if out.ID != id {
		return document{}, errors.New("Paperless-ngx returned a mismatched document")
	}
	return out, nil
}

func (c *client) named(ctx context.Context, kind string, pageNumber int) (namedPage, error) {
	if kind != "tags" && kind != "correspondents" {
		return namedPage{}, fmt.Errorf("%w: invalid Paperless-ngx lookup", errInvalidInput)
	}
	if pageNumber < 1 || pageNumber > maxPageNumber {
		return namedPage{}, fmt.Errorf("%w: invalid page number", errInvalidInput)
	}
	var raw page[namedObject]
	if err := c.get(ctx, "/api/"+kind+"/", url.Values{"page": {strconv.Itoa(pageNumber)}, "page_size": {"100"}}, &raw); err != nil {
		return namedPage{}, err
	}
	hasMore, nextPage, err := parseNextPage(raw.Next, pageNumber)
	if err != nil {
		return namedPage{}, err
	}
	return namedPage{
		Items:    raw.Results,
		Count:    max(0, raw.Count),
		HasMore:  hasMore,
		NextPage: nextPage,
	}, nil
}

func (c *client) originalURL(id int64) string {
	if c == nil || id <= 0 {
		return ""
	}
	base, err := instanceURL(c.base)
	if err != nil || !strings.HasPrefix(base, "https://") {
		return ""
	}
	target := base + "/api/documents/" + strconv.FormatInt(id, 10) + "/download/?original=true"
	if err := wire.CheckHTTPS(target, "link"); err != nil {
		return ""
	}
	return target
}
