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
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errToken       = errors.New("GoodLinks rejected the API token; replace it in extension settings")
	errUnavailable = errors.New("GoodLinks local API could not be reached; check GoodLinks is running and the API is enabled")
	errNotFound    = errors.New("GoodLinks could not find that link or highlight")
	errRateLimited = errors.New("GoodLinks rate limit reached; try again later")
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

// do performs a request. emptyOK marks calls whose success body may be empty
// or 204: write acknowledgements (update) and plain-text reads (content).
// JSON object reads pass false so an empty, whitespace or literal null body is
// rejected instead of being decoded into a zero-value page.
func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any, emptyOK bool) error {
	if c.token == "" {
		return errors.New("GoodLinks API token is not configured")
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
		return transportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		return transportError(ctx, err, c.token)
	}
	if len(data) > 4<<20 {
		return errors.New("GoodLinks returned an oversized response")
	}
	trimmed := bytes.TrimSpace(data)
	_, isText := out.(*string)
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if isText {
			if len(trimmed) == 0 {
				*out.(*string) = ""
				return nil
			}
			*out.(*string) = string(data)
			return nil
		}
		if out == nil {
			// A write that does not consume a response body.
			return nil
		}
		if emptyOK {
			// Write acknowledgement: an empty or null body is a valid no-content ack.
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return nil
			}
		} else {
			// JSON read object: fail closed on empty or literal null bodies.
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return errors.New("GoodLinks returned an empty response")
			}
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("GoodLinks returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out == nil || emptyOK || isText {
			return nil
		}
		return errors.New("GoodLinks returned no content for a JSON response")
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("GoodLinks rejected the operation; check the link and fields")
	default:
		return fmt.Errorf("GoodLinks returned HTTP %d", res.StatusCode)
	}
}

// transportError preserves context cancellation as the sentinel so callers
// can skip recording a canceled read; other transport failures keep the
// redacted underlying detail.
func transportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), token))
}

func validLinkID(value string) error {
	if len(value) == 0 || len(value) > 256 || !utf8.ValidString(value) || hasUnsafeRune(value) {
		return errors.New("link ID must be a single safe path segment")
	}
	if value == "." || value == ".." || strings.ContainsAny(value, "/\\?#") {
		return errors.New("link ID must be a single path segment")
	}
	return nil
}

func validToken(token string) error {
	if token == "" || !utf8.ValidString(token) || hasUnsafeRune(token) {
		return errors.New("GoodLinks API token contains unsupported characters")
	}
	return nil
}

// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
const maxQueryChars = 200

func (c *client) links(ctx context.Context, view, query string, offset int) (linkPage, error) {
	return c.linksLimit(ctx, view, query, offset, 50)
}

func (c *client) linksLimit(ctx context.Context, view, query string, offset, limit int) (linkPage, error) {
	if view != "unread" && view != "starred" && view != "search" {
		return linkPage{}, errors.New("view must be unread, starred or search")
	}
	if offset < 0 || limit <= 0 || len([]rune(query)) > maxQueryChars || strings.ContainsRune(query, 0) {
		return linkPage{}, errors.New("invalid search or offset")
	}
	var path string
	q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if view == "search" {
		if strings.TrimSpace(query) == "" {
			return linkPage{}, errors.New("search text is required")
		}
		path = "/api/v1/links"
		q.Set("search", query)
	} else {
		path = "/api/v1/lists/" + view
	}
	var out linkPage
	err := c.do(ctx, http.MethodGet, path, q, nil, &out, false)
	return out, err
}

func (c *client) link(ctx context.Context, id string) (link, error) {
	var out link
	if err := validLinkID(id); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/links/"+url.PathEscape(id), nil, nil, &out, false)
	return out, err
}

func (c *client) content(ctx context.Context, id string) (string, error) {
	if err := validLinkID(id); err != nil {
		return "", err
	}
	var out string
	q := url.Values{"format": {"plaintext"}, "autoDownload": {"false"}}
	err := c.do(ctx, http.MethodGet, "/api/v1/links/"+url.PathEscape(id)+"/content", q, nil, &out, true)
	return out, err
}

func (c *client) highlights(ctx context.Context, linkID string, offset int) (highlightPage, error) {
	if err := validLinkID(linkID); err != nil {
		return highlightPage{}, err
	}
	if offset < 0 {
		return highlightPage{}, errors.New("offset must not be negative")
	}
	q := url.Values{"linkID": {linkID}, "limit": {"50"}, "offset": {strconv.Itoa(offset)}, "sort": {"newest"}}
	var out highlightPage
	err := c.do(ctx, http.MethodGet, "/api/v1/highlights", q, nil, &out, false)
	return out, err
}

func (c *client) update(ctx context.Context, id string, body map[string]any) (link, error) {
	if err := validLinkID(id); err != nil {
		return link{}, err
	}
	var out link
	err := c.do(ctx, http.MethodPatch, "/api/v1/links/"+url.PathEscape(id), nil, body, &out, true)
	return out, err
}

func safeArticleLink(raw string) string {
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

// asciiWordAt reports whether word starts at i using ASCII case folding only.
// It compares the original bytes instead of lowercasing the string, which would
// change byte offsets for Unicode runes whose fold changes length.
func asciiWordAt(text string, i int, word string) bool {
	if i+len(word) > len(text) {
		return false
	}
	for j := range word {
		a, b := text[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']'
}

// redactHeaderValue removes the value following a credential keyword such as
// Bearer or Authorization while preserving the keyword and original bytes.
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j {
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > k {
					b.WriteString(text[i:k])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactURLUserInfo replaces the userinfo span between scheme:// and the last
// '@' before the path, so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' &&
				text[sep] != '\\' && text[sep] != '\n' && text[sep] != '\r' &&
				text[sep] != ')' && text[sep] != ']' {
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("[REDACTED]@")
				i = start + at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactSecrets removes the configured token, proxy credentials and common
// authorization header values from an error message before it is shown.
func redactSecrets(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	// Redact the whole userinfo span before any value replacement inserts
	// brackets that would truncate the authority scan.
	text = redactURLUserInfo(text)
	text = redactHeaderValue(text, "x-api-key")
	text = redactHeaderValue(text, "authorization")
	text = redactHeaderValue(text, "bearer")
	text = redactHeaderValue(text, "basic")
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	return text
}
