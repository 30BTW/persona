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
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	errToken       = errors.New("Mealie rejected the API token; replace it in extension settings")
	errUnavailable = errors.New("Mealie could not be reached; try again later")
	errNotFound    = errors.New("Mealie could not find that recipe")
	errRateLimited = errors.New("Mealie rate limit reached; try again later")
	errURLInvalid  = errors.New("invalid URL")
)

type inputError string

func (e inputError) Error() string { return string(e) }

type client struct {
	base, token  string
	groceryScope string
	http         *http.Client
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func validToken(token string) error {
	if token == "" || len(token) > 1024 || !utf8.ValidString(token) ||
		strings.ContainsFunc(token, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) {
		return errors.New("Mealie API token is invalid; enter it again in extension settings")
	}
	return nil
}

func hasControlOrBiDi(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

// validateURLText rejects control characters, whitespace, backslashes and
// bidirectional marks before a URL is parsed.
func validateURLText(raw string, maxLen int) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLen || !utf8.ValidString(trimmed) ||
		strings.ContainsRune(trimmed, '\\') ||
		strings.ContainsFunc(trimmed, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) {
		return "", errURLInvalid
	}
	return trimmed, nil
}

func newClient(base, token string) *client {
	base = strings.TrimRight(base, "/")
	if base != "" && !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	return &client{base: base, token: strings.TrimSpace(token), groceryScope: rand.Text(), http: &http.Client{
		Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do performs a JSON request. Read endpoints (write=false) must return a
// non-empty JSON body: empty, whitespace, null and 204 fail closed. Write
// endpoints may answer 200/201/204 with an empty body.
func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any, write bool) error {
	if c.token == "" {
		return errors.New("Mealie API token is not configured")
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
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		closeResponseBody(res)
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), c.token))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		return errUnavailable
	}
	if len(data) > 4<<20 {
		return errors.New("Mealie returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if !write {
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return errors.New("Mealie returned an empty JSON response")
			}
		} else if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Mealie returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if !write && out != nil {
			return errors.New("Mealie returned no content for a JSON request")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Mealie rejected the operation; check the URL, fields and permissions")
	default:
		return fmt.Errorf("Mealie returned HTTP %d", res.StatusCode)
	}
}

// maxQueryChars is the longest search query: the client, the page clip, the tool schema and the page state check use it.
const maxQueryChars = 200

func (c *client) recipes(ctx context.Context, query string, page int) (recipePage, error) {
	if page < 1 || page > 100000 {
		return recipePage{}, inputError("invalid page number")
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "perPage": {"30"}, "orderBy": {"date_updated"}, "orderDirection": {"desc"}}
	if query = strings.TrimSpace(query); query != "" {
		if len([]rune(query)) > maxQueryChars || hasControlOrBiDi(query) {
			return recipePage{}, inputError("search query must be at most 200 characters")
		}
		q.Set("search", query)
	}
	var out recipePage
	err := c.do(ctx, http.MethodGet, "/recipes", q, nil, &out, false)
	return out, err
}

func (c *client) recipe(ctx context.Context, slug string) (recipe, error) {
	if !validRecipeSlug(slug) {
		return recipe{}, inputError("invalid Mealie recipe slug")
	}
	var out recipe
	err := c.do(ctx, http.MethodGet, "/recipes/"+slug, nil, nil, &out, false)
	return out, err
}

func (c *client) importRecipe(ctx context.Context, rawURL string) (string, error) {
	var slug string
	if err := c.do(ctx, http.MethodPost, "/recipes/create/url", nil, map[string]string{"url": rawURL}, &slug, true); err != nil {
		return "", err
	}
	if !validRecipeSlug(slug) {
		return "", errors.New("Mealie returned an invalid imported recipe slug")
	}
	return slug, nil
}

var nonPublicIPv4Prefixes = []netip.Prefix{
	netip.PrefixFrom(netip.AddrFrom4([4]byte{0, 0, 0, 0}), 8),
	netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10),
	netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 0, 0, 0}), 24),
	netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 18, 0, 0}), 15),
	netip.PrefixFrom(netip.AddrFrom4([4]byte{240, 0, 0, 0}), 4),
}

var nat64WellKnownPrefix = netip.PrefixFrom(
	netip.AddrFrom16([16]byte{0x00, 0x64, 0xff, 0x9b}),
	96,
)

func isNonPublicAddr(addr netip.Addr) bool {
	addr = addr.WithZone("").Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() ||
		addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		for _, p := range nonPublicIPv4Prefixes {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}
	if nat64WellKnownPrefix.Contains(addr) {
		raw := addr.As16()
		embedded := netip.AddrFrom4([4]byte{raw[12], raw[13], raw[14], raw[15]})
		return isNonPublicAddr(embedded)
	}
	return false
}

func isNumericIPv4LikeHost(host string) bool {
	if host == "" {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		if _, err := strconv.ParseUint(part, 0, 64); err != nil {
			return false
		}
	}
	return true
}

func publicImportURL(raw string) (string, error) {
	trimmed, err := validateURLText(raw, 2048)
	if err != nil {
		return "", errors.New("import URL must be a clean public HTTP(S) address of at most 2048 characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil {
		return "", errors.New("import URL must be a clean public HTTP(S) address of at most 2048 characters")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("import URL must use HTTP or HTTPS")
	}
	hostname := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if hostname == "" || strings.Contains(hostname, "%") {
		return "", errors.New("import URL must not target a local or private IP address")
	}
	if addr, err := netip.ParseAddr(hostname); err == nil {
		if isNonPublicAddr(addr) {
			return "", errors.New("import URL must not target a local or private IP address")
		}
		return u.String(), nil
	}
	if isNumericIPv4LikeHost(hostname) {
		return "", errors.New("import URL must not target a local or private IP address")
	}
	if !strings.Contains(hostname, ".") ||
		hostname == "localhost" ||
		strings.HasSuffix(hostname, ".localhost") ||
		strings.HasSuffix(hostname, ".local") ||
		strings.HasSuffix(hostname, ".internal") ||
		strings.HasSuffix(hostname, ".home.arpa") ||
		strings.HasSuffix(hostname, ".localdomain") {
		return "", errors.New("import URL must not target a local or private hostname")
	}
	return u.String(), nil
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}

func closeResponseBody(res *http.Response) {
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
}

// --- credential redaction ---------------------------------------------------

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func asciiWordAt(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	for j := range word {
		a, b := s[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isSecretStop(b byte) bool {
	switch b {
	case '\n', '\r', '"', '\'', ')', ']', '<', '>':
		return true
	default:
		return false
	}
}

// redactHeaderValue scans the original error bytes for an authorization
// keyword and replaces its whole credential span. Spaces inside a header
// value (for example "Bearer token" or "Basic user:pass") are part of the
// value, so scanning only stops at line or structural delimiters. It never
// lowercases the whole string, which keeps multibyte rune offsets valid.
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
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j && k < len(text) {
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

func isURLAuthorityEnd(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}

// redactURLUserInfo strips any userinfo in an http(s) authority, using the
// last '@' so passwords containing '@' are handled correctly.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			stop := start
			for stop < len(text) && !isURLAuthorityEnd(text[stop]) {
				stop++
			}
			if at := strings.LastIndexByte(text[start:stop], '@'); at >= 0 {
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

func redactSecrets(message, token string) string {
	message = redactURLUserInfo(message)
	if token != "" {
		message = strings.ReplaceAll(message, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
	}
	for _, keyword := range []string{"authorization", "proxy-authorization", "x-api-key", "bearer", "basic", "token"} {
		message = redactHeaderValue(message, keyword)
	}
	return message
}
