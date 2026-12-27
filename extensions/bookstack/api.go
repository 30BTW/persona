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
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxResponseBytes    = 4 << 20
	maxPaginationOffset = 100000
	maxSearchPage       = 2000
	maxTokenPartLen     = 512
)

var (
	errToken        = errors.New("BookStack rejected the API token; replace it in extension settings")
	errInvalidToken = errors.New("BookStack API token contains unsupported whitespace, colon, or control characters")
	errUnavailable  = errors.New("BookStack could not be reached; try again later")
	errNotFound     = errors.New("BookStack could not find that book or page")
	errRateLimited  = errors.New("BookStack rate limit reached; try again later")
	errRedirect     = errors.New("BookStack redirected the request; redirects are not allowed")
)

type client struct {
	base, tokenID, tokenSecret string
	baseInvalid, tokenInvalid  bool
	http                       *http.Client
}

type createPagePayload struct {
	BookID   int64  `json:"book_id"`
	Name     string `json:"name"`
	Markdown string `json:"markdown"`
}

type updatePagePayload struct {
	Name     string `json:"name,omitempty"`
	Markdown string `json:"markdown"`
}

func validateTokenPart(value string) error {
	if value == "" || len(value) > maxTokenPartLen {
		return errInvalidToken
	}
	for _, r := range value {
		if r == ':' || unicode.IsSpace(r) || isForbiddenSingleLineRune(r) || r < 0x21 || r > 0x7e {
			return errInvalidToken
		}
	}
	return nil
}

func newClient(base, tokenID, tokenSecret string) *client {
	tokenID = strings.TrimSpace(tokenID)
	tokenSecret = strings.TrimSpace(tokenSecret)
	c := &client{
		tokenID:     tokenID,
		tokenSecret: tokenSecret,
		http:        ext.NewSafeHTTPClient(20 * time.Second),
	}
	if base != "" {
		if cleanBase, err := instanceURL(base); err != nil {
			c.baseInvalid = true
		} else {
			c.base = cleanBase
		}
	}
	if (tokenID != "" && validateTokenPart(tokenID) != nil) || (tokenSecret != "" && validateTokenPart(tokenSecret) != nil) {
		c.tokenInvalid = true
	}
	return c
}

func (c *client) configured() bool {
	return c != nil && !c.baseInvalid && !c.tokenInvalid && c.base != "" && c.tokenID != "" && c.tokenSecret != ""
}

func (c *client) configError() error {
	if c == nil {
		return errors.New("BookStack Token ID and Secret are not configured")
	}
	if c.baseInvalid {
		return errors.New("BookStack instance URL must be a clean absolute address")
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if c.base == "" || c.tokenID == "" || c.tokenSecret == "" {
		return errors.New("BookStack Token ID and Secret are not configured")
	}
	return nil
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

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if err := c.configError(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return classifyTransportError(ctx, err)
	}
	var body *bytes.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, c.base+path, body)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, c.base+path, nil)
	}
	if err != nil {
		return errUnavailable
	}
	req.Header.Set("Authorization", "Token "+c.tokenID+":"+c.tokenSecret)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := ext.CloneNoRedirectClient(c.http)
	if httpClient.Timeout <= 0 {
		httpClient.Timeout = 20 * time.Second
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("BookStack returned an oversized response")
	}
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	switch {
	case res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated:
		if out == nil {
			return nil
		}
		if text, ok := out.(*string); ok {
			*text = string(data)
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			return errors.New("BookStack returned an empty response")
		}
		if trimmed[0] != '{' {
			return errors.New("BookStack returned invalid JSON")
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(out); err != nil {
			return errors.New("BookStack returned invalid JSON")
		}
		if _, err := dec.Token(); err != io.EOF {
			return errors.New("BookStack returned invalid JSON")
		}
		return nil
	case res.StatusCode == http.StatusNoContent:
		if out == nil {
			return nil
		}
		if text, ok := out.(*string); ok {
			*text = ""
			return nil
		}
		return errors.New("BookStack returned an empty response")
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return errRedirect
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return errToken
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return errors.New("BookStack rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("BookStack returned HTTP %d", res.StatusCode)
	}
}

func validID(id int64) error {
	if id <= 0 {
		return errors.New("book or page ID must be positive")
	}
	return nil
}

func validOffset(offset int) error {
	if offset < 0 || offset > maxPaginationOffset {
		return errors.New("offset must be between 0 and 100000")
	}
	return nil
}

func validSearchPage(pageNumber int) error {
	if pageNumber < 1 || pageNumber > maxSearchPage {
		return errors.New("search page must be between 1 and 2000")
	}
	return nil
}

func validSearchQuery(query string) error {
	if strings.TrimSpace(query) == "" || utf8.RuneCountInString(query) > maxQueryChars || strings.ContainsFunc(query, isForbiddenSingleLineRune) {
		return errors.New("search text must be nonempty and at most 200 characters")
	}
	return nil
}

func (c *client) books(ctx context.Context, offset int) (listPage[book], error) {
	if err := validOffset(offset); err != nil {
		return listPage[book]{}, err
	}
	q := url.Values{"count": {"50"}, "offset": {strconv.Itoa(offset)}, "sort": {"+name"}}
	var out listPage[book]
	err := c.do(ctx, http.MethodGet, "/api/books", q, nil, &out)
	return out, err
}

func (c *client) book(ctx context.Context, id int64) (book, error) {
	if err := validID(id); err != nil {
		return book{}, err
	}
	var out book
	if err := c.do(ctx, http.MethodGet, "/api/books/"+strconv.FormatInt(id, 10), nil, nil, &out); err != nil {
		return book{}, err
	}
	if out.ID <= 0 {
		return book{}, errors.New("BookStack returned an invalid book")
	}
	return out, nil
}

func (c *client) pages(ctx context.Context, bookID int64, offset int) (listPage[page], error) {
	if err := validID(bookID); err != nil {
		return listPage[page]{}, err
	}
	if err := validOffset(offset); err != nil {
		return listPage[page]{}, err
	}
	q := url.Values{"count": {"50"}, "offset": {strconv.Itoa(offset)}, "sort": {"+name"}, "filter[book_id]": {strconv.FormatInt(bookID, 10)}}
	var out listPage[page]
	err := c.do(ctx, http.MethodGet, "/api/pages", q, nil, &out)
	return out, err
}

// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
const maxQueryChars = 200

func (c *client) search(ctx context.Context, query string, pageNumber int) (listPage[searchResult], error) {
	if err := validSearchQuery(query); err != nil {
		return listPage[searchResult]{}, err
	}
	if err := validSearchPage(pageNumber); err != nil {
		return listPage[searchResult]{}, err
	}
	q := url.Values{"query": {query}, "page": {strconv.Itoa(pageNumber)}, "count": {"50"}}
	var out listPage[searchResult]
	err := c.do(ctx, http.MethodGet, "/api/search", q, nil, &out)
	return out, err
}

func (c *client) page(ctx context.Context, id int64) (page, error) {
	if err := validID(id); err != nil {
		return page{}, err
	}
	var out page
	if err := c.do(ctx, http.MethodGet, "/api/pages/"+strconv.FormatInt(id, 10), nil, nil, &out); err != nil {
		return page{}, err
	}
	if out.ID <= 0 {
		return page{}, errors.New("BookStack returned an invalid page")
	}
	return out, nil
}

func (c *client) markdown(ctx context.Context, id int64) (string, error) {
	if err := validID(id); err != nil {
		return "", err
	}
	out, err := c.page(ctx, id)
	if err != nil {
		return "", err
	}
	if out.Markdown != "" {
		return out.Markdown, nil
	}
	return "", errors.New("this BookStack page has no Markdown source; edit it in BookStack rather than converting HTML here")
}

func (c *client) pageText(ctx context.Context, id int64) (string, error) {
	var out string
	if err := validID(id); err != nil {
		return "", err
	}
	err := c.do(ctx, http.MethodGet, "/api/pages/"+strconv.FormatInt(id, 10)+"/export/plaintext", nil, nil, &out)
	return out, err
}

func (c *client) createPage(ctx context.Context, bookID int64, name, markdown string) (page, error) {
	if err := validID(bookID); err != nil {
		return page{}, err
	}
	var out page
	if err := c.do(ctx, http.MethodPost, "/api/pages", nil, createPagePayload{BookID: bookID, Name: name, Markdown: markdown}, &out); err != nil {
		return page{}, err
	}
	if out.ID <= 0 {
		return page{}, errors.New("BookStack returned an invalid created page")
	}
	return out, nil
}

func (c *client) updatePage(ctx context.Context, id int64, name, markdown string) (page, error) {
	if err := validID(id); err != nil {
		return page{}, err
	}
	var out page
	if err := c.do(ctx, http.MethodPut, "/api/pages/"+strconv.FormatInt(id, 10), nil, updatePagePayload{Name: name, Markdown: markdown}, &out); err != nil {
		return page{}, err
	}
	if out.ID <= 0 {
		return page{}, errors.New("BookStack returned an invalid updated page")
	}
	return out, nil
}

// pageLink is a page's permalink on the instance. A page read from the API has no address of its own, and BookStack's
// /link/{id} route redirects to the page.
func pageLink(base string, id int64) string {
	if id <= 0 {
		return ""
	}
	return safePageLink(base + "/link/" + strconv.FormatInt(id, 10))
}

func validPortString(port string) bool {
	if port == "" {
		return true
	}
	p, err := strconv.Atoi(port)
	return err == nil && p >= 1 && p <= 65535
}

func safePageLink(raw string) string {
	if raw == "" || strings.TrimSpace(raw) != raw || utf8.RuneCountInString(raw) > wire.StringMost || strings.ContainsFunc(raw, isForbiddenSingleLineRune) {
		return ""
	}
	if !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") || !validPortString(u.Port()) {
		return ""
	}
	return raw
}

func safePageLinkForBase(base, raw string) string {
	link := safePageLink(raw)
	if link == "" {
		return ""
	}
	baseLink := safePageLink(base)
	if baseLink == "" {
		return ""
	}
	baseURL, err := url.Parse(baseLink)
	if err != nil {
		return ""
	}
	linkURL, err := url.Parse(link)
	if err != nil {
		return ""
	}
	if !ext.SameOrigin(baseURL, linkURL) {
		return ""
	}
	basePath := strings.TrimRight(baseURL.Path, "/")
	if basePath != "" && linkURL.Path != basePath && !strings.HasPrefix(linkURL.Path, basePath+"/") {
		return ""
	}
	return link
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
