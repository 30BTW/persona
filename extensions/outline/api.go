package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxResponseBytes    = 4 << 20
	maxPaginationOffset = 1000000
)

var (
	errToken        = errors.New("Outline rejected the API key; replace it in extension settings")
	errInvalidToken = errors.New("Outline API key contains unsupported whitespace or control characters")
	errUnavailable  = errors.New("Outline could not be reached; try again later")
	errNotFound     = errors.New("Outline could not find that document or collection")
	errRateLimited  = errors.New("Outline rate limit reached; try again later")
)

type client struct {
	base, token  string
	tokenInvalid bool
	http         *http.Client
}

func newClient(base, token string) *client {
	base = strings.TrimRight(base, "/")
	if base != "" && !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	parsedToken, err := parseToken(token)
	return &client{
		base:         base,
		token:        parsedToken,
		tokenInvalid: err != nil,
		http:         ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func classifyTransportError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return errUnavailable
}

func (c *client) call(ctx context.Context, path string, in, out any) error {
	if c == nil || c.http == nil {
		return errors.New("Outline API key is not configured")
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if c.base == "" || c.token == "" {
		return errors.New("Outline API key is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return classifyTransportError(ctx, err)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(data))
	if err != nil {
		return errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	defer res.Body.Close()
	data, err = ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Outline returned an oversized response")
	}
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Outline rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Outline returned HTTP %d", res.StatusCode)
	}
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := decodeStrictJSONObject(data, &status, strictJSONOptions{
		topLevelExactMap: true,
		allowUnknown:     true,
	}); err != nil || !status.OK {
		return errors.New("Outline returned an unsuccessful or invalid JSON response")
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Outline returned an invalid response schema")
		}
	}
	return nil
}

func validateOffset(offset int) error {
	if offset < 0 || offset > maxPaginationOffset {
		return errors.New("invalid pagination offset")
	}
	return nil
}

// maxQueryChars is the longest search query, checked by the client, clipped by the page and kept in the page state.
const maxQueryChars = 200

type searchRequest struct {
	Offset          int    `json:"offset"`
	Limit           int    `json:"limit"`
	Query           string `json:"query"`
	SnippetMinWords int    `json:"snippetMinWords"`
	SnippetMaxWords int    `json:"snippetMaxWords"`
}

type documentRequest struct {
	ID string `json:"id"`
}

type collectionFilter struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
}

type collectionsRequest struct {
	Offset  int                `json:"offset"`
	Limit   int                `json:"limit"`
	Filters []collectionFilter `json:"filters"`
}

type createDocumentRequest struct {
	CollectionID string `json:"collectionId"`
	Title        string `json:"title"`
	Text         string `json:"text"`
	Publish      bool   `json:"publish"`
}

func (c *client) search(ctx context.Context, query string, offset int) (envelope[[]searchResult], error) {
	if err := validateOffset(offset); err != nil {
		return envelope[[]searchResult]{}, err
	}
	query = strings.TrimSpace(query)
	if query == "" || len([]rune(query)) > maxQueryChars {
		return envelope[[]searchResult]{}, errors.New("search requires at most 200 characters")
	}
	var out envelope[[]searchResult]
	err := c.call(ctx, "/documents.search", searchRequest{
		Offset:          offset,
		Limit:           25,
		Query:           query,
		SnippetMinWords: 10,
		SnippetMaxWords: 35,
	}, &out)
	return out, err
}

func (c *client) document(ctx context.Context, id string) (document, error) {
	if !validDocumentID(id) {
		return document{}, errors.New("invalid Outline document ID")
	}
	var out envelope[document]
	err := c.call(ctx, "/documents.info", documentRequest{ID: id}, &out)
	return out.Data, err
}

func (c *client) collections(ctx context.Context, offset int) (envelope[[]collection], error) {
	if err := validateOffset(offset); err != nil {
		return envelope[[]collection]{}, err
	}
	var out envelope[[]collection]
	err := c.call(ctx, "/collections.list", collectionsRequest{
		Offset:  offset,
		Limit:   25,
		Filters: []collectionFilter{{Field: "archivedAt", Operator: "isNull"}},
	}, &out)
	return out, err
}

func (c *client) create(ctx context.Context, collectionID, title, text string) (document, error) {
	if collectionID != "personal" && !uuidPattern.MatchString(collectionID) {
		return document{}, errors.New("collection must be a discovered UUID or personal")
	}
	var out envelope[document]
	if err := c.call(ctx, "/documents.create", createDocumentRequest{
		CollectionID: collectionID,
		Title:        title,
		Text:         text,
		Publish:      false,
	}, &out); err != nil {
		return document{}, err
	}
	if strings.TrimSpace(out.Data.ID) == "" {
		return document{}, errors.New("Outline did not return the created document ID")
	}
	return out.Data, nil
}

func nextOffset(p pagination, currentOffset int) (int, bool, error) {
	if p.NextPath == "" {
		return 0, false, nil
	}
	u, err := url.Parse(p.NextPath)
	if err != nil {
		return 0, false, errors.New("Outline returned an invalid nextPath")
	}
	next, err := strconv.Atoi(u.Query().Get("offset"))
	if err != nil || next <= currentOffset || next <= p.Offset || next > maxPaginationOffset {
		return 0, false, errors.New("Outline returned a non-advancing nextPath")
	}
	return next, true, nil
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
