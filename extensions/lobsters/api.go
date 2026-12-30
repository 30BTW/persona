package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	siteBase               = "https://lobste.rs"
	maxResponseBytes       = 4 << 20
	maxArgsBytes           = 64 << 10
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxToolOutputRunes     = 90000
)

var (
	errUnavailable = errors.New("Lobsters could not be reached; try again later")
	errNotFound    = errors.New("Lobsters could not find that story")
	errInvalid     = errors.New("invalid argument")
)

type client struct {
	base  string
	http  *http.Client
	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	data []byte
	at   time.Time
}

func newClient(base string) *client {
	return &client{base: strings.TrimRight(base, "/"), http: &http.Client{
		Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, cache: map[string]cached{}}
}

func isContextCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

func isContextDeadlineExceeded(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func (c *client) get(ctx context.Context, path string, fresh time.Duration) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if isContextCanceled(ctx, nil) {
		return nil, context.Canceled
	}
	if isContextDeadlineExceeded(ctx, nil) {
		return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	c.mu.Lock()
	old, ok := c.cache[path]
	c.mu.Unlock()
	if ok && fresh > 0 && time.Since(old.at) < fresh {
		return old.data, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error()))
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		if isContextDeadlineExceeded(ctx, err) {
			if ok {
				return old.data, fmt.Errorf("cached Lobsters data is stale: %w: %w", errUnavailable, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: %w", errUnavailable)
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, redactNetworkError(err.Error()))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		if isContextDeadlineExceeded(ctx, err) {
			if ok {
				return old.data, fmt.Errorf("cached Lobsters data is stale: %w: %w", errUnavailable, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: %w", errUnavailable)
		}
		return nil, errUnavailable
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("Lobsters returned an oversized response")
	}
	if res.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if res.StatusCode != http.StatusOK {
		if ok {
			return old.data, fmt.Errorf("cached Lobsters data is stale: HTTP %d", res.StatusCode)
		}
		return nil, fmt.Errorf("Lobsters returned HTTP %d", res.StatusCode)
	}
	if !json.Valid(data) {
		return nil, errors.New("Lobsters returned invalid JSON")
	}
	c.mu.Lock()
	c.cache[path] = cached{data: data, at: time.Now()}
	if len(c.cache) > 64 {
		var oldest string
		var at time.Time
		for path, entry := range c.cache {
			if oldest == "" || entry.at.Before(at) {
				oldest, at = path, entry.at
			}
		}
		delete(c.cache, oldest)
	}
	c.mu.Unlock()
	return data, nil
}

func (c *client) stories(ctx context.Context, newest bool) ([]story, error) {
	path := "/hottest.json"
	if newest {
		path = "/newest.json"
	}
	data, err := c.get(ctx, path, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	var out []story
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, errors.New("Lobsters returned an unexpected story list")
	}
	return out, nil
}

func (c *client) story(ctx context.Context, id string) (story, error) {
	if err := validID(id); err != nil {
		return story{}, err
	}
	data, err := c.get(ctx, "/s/"+id+".json", 5*time.Minute)
	if err != nil {
		return story{}, err
	}
	var out story
	if err := json.Unmarshal(data, &out); err != nil {
		return story{}, errors.New("Lobsters returned an unexpected story")
	}
	return out, nil
}

func validID(id string) error {
	if len(id) == 0 || len(id) > 32 {
		return fmt.Errorf("%w: invalid Lobsters story ID", errInvalid)
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return fmt.Errorf("%w: invalid Lobsters story ID", errInvalid)
		}
	}
	return nil
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return text
}

func decodeSingleObject(raw json.RawMessage, maxBytes int, out any, disallowUnknown bool) error {
	if len(raw) > maxBytes {
		return fmt.Errorf("%w: payload too large", errInvalid)
	}
	trimmed := bytes.TrimSpace(raw)
	if !utf8.Valid(trimmed) {
		return fmt.Errorf("%w: invalid UTF-8", errInvalid)
	}
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("%w: JSON object required", errInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%w: trailing JSON value", errInvalid)
	}
	return nil
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasASCIIFoldPrefixAt(s string, pos int, lowerPrefix string) bool {
	if pos < 0 || pos+len(lowerPrefix) > len(s) {
		return false
	}
	for i := range len(lowerPrefix) {
		if asciiLowerByte(s[pos+i]) != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isURLHardTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n':
		return true
	default:
		return false
	}
}

func isWrapperPunctuation(b byte) bool {
	switch b {
	case '"', '\'', ')', ']', '>', ',', ';', ':', '.', '!':
		return true
	default:
		return false
	}
}

func isSchemeByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '+' || b == '-' || b == '.'
}

func isValidPortDigits(s string) bool {
	if len(s) == 0 || len(s) > 5 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isBracketedIPv6Host(s string) bool {
	if len(s) < 3 || s[0] != '[' {
		return false
	}
	end := strings.IndexByte(s, ']')
	if end <= 1 {
		return false
	}
	inner := s[1:end]
	addr, zone, hasZone := strings.Cut(inner, "%")
	if hasZone {
		if zone == "" {
			return false
		}
		for i := range len(zone) {
			c := zone[i]
			if c == ':' || c == '@' || c == ' ' || c == '\t' {
				return false
			}
		}
	}
	hasColon := false
	for i := range len(addr) {
		c := addr[i]
		if c == ':' {
			hasColon = true
			continue
		}
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '.' {
			continue
		}
		return false
	}
	if !hasColon {
		return false
	}
	rest := s[end+1:]
	if rest == "" {
		return true
	}
	return rest[0] == ':' && isValidPortDigits(rest[1:])
}

// trimTrailingScheme keeps a glued next URL's scheme intact (for example
// ",http://" immediately following a host:port) so authority scanning does not
// consume the next URL's "scheme://".
func trimTrailingScheme(s string, authStart, authEnd int) int {
	if authEnd+2 > len(s) || s[authEnd] != '/' || s[authEnd+1] != '/' {
		return authEnd
	}
	if authEnd <= authStart || s[authEnd-1] != ':' {
		return authEnd
	}
	k := authEnd - 1
	for k > authStart && isSchemeByte(s[k-1]) {
		k--
	}
	if k < authEnd-1 && k > authStart && !isSchemeByte(s[k-1]) && s[k-1] != ':' {
		return k
	}
	return authEnd
}

// hasAmbiguousUserinfo reports whether an authority without '@' looks like
// unescaped/truncated userinfo (non-IPv6 with ':' followed by a non-port).
func hasAmbiguousUserinfo(authority string) bool {
	trimmed := authority
	for {
		if len(trimmed) == 0 || trimmed == "[REDACTED]" || isBracketedIPv6Host(trimmed) {
			return false
		}
		last := trimmed[len(trimmed)-1]
		if !isWrapperPunctuation(last) {
			break
		}
		// Keep a structural closing ']' that pairs with a leading '['.
		if last == ']' && trimmed[0] == '[' && strings.Count(trimmed, "]") == 1 {
			break
		}
		trimmed = trimmed[:len(trimmed)-1]
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon < 0 {
		return false
	}
	return !isValidPortDigits(trimmed[colon+1:])
}

func precedingBackslashes(s string, pos int) int {
	n := 0
	for pos-1-n >= 0 && s[pos-1-n] == '\\' {
		n++
	}
	return n
}

func hasEscapedClosingQuote(s string, pos int, quote byte, quoteBS int) bool {
	if quote == 0 || quoteBS <= 0 || pos >= len(s) {
		return false
	}
	if pos > 0 && s[pos-1] == '\\' {
		return false
	}
	if pos+quoteBS >= len(s) || s[pos+quoteBS] != quote {
		return false
	}
	for k := range quoteBS {
		if s[pos+k] != '\\' {
			return false
		}
	}
	return true
}

func startsAuthHeaderAt(s string, pos int) bool {
	if _, _, ok := matchAuthHeader(s, pos); ok {
		return true
	}
	// Also stop before an opening quote or backslash-escaped quote that begins
	// an Authorization / Proxy-Authorization header marker.
	if pos > 0 && s[pos-1] == '\\' {
		return false
	}
	k := pos
	for k < len(s) && s[k] == '\\' {
		k++
	}
	if k < len(s) && (s[k] == '"' || s[k] == '\'') {
		_, _, ok := matchAuthHeader(s, k+1)
		return ok
	}
	return false
}

func findAuthHeaderInRange(s string, start, end int) int {
	for j := start; j < end; j++ {
		if startsAuthHeaderAt(s, j) {
			return j
		}
	}
	return -1
}

func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			b.WriteString(s[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(s) && !isURLHardTerminator(s[authEnd]) {
			authEnd++
		}
		authEnd = trimTrailingScheme(s, authStart, authEnd)

		hdrPos := findAuthHeaderInRange(s, authStart, authEnd)
		atAfterHdr := false
		if hdrPos >= 0 {
			atAfterHdr = strings.IndexByte(s[hdrPos:authEnd], '@') >= 0
			authEnd = hdrPos
		}

		authority := s[authStart:authEnd]
		if len(authority) > 0 && atAfterHdr {
			// When '@' also appears after an intervening auth header marker
			// inside the URL span (e.g. "http://user:p@frag,Authorization:c@host/"),
			// an earlier '@' inside authority may be part of the password rather
			// than the host delimiter. Fail closed over the entire authority and
			// leave the trailing wrapper/header intact for the header pass.
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			trail := authEnd
			for trail > authStart && isWrapperPunctuation(s[trail-1]) {
				if s[trail-1] == ']' && s[authStart] == '[' && strings.Count(s[authStart:trail], "]") == 1 {
					break
				}
				trail--
			}
			i = trail
			continue
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		if len(authority) > 0 && hasAmbiguousUserinfo(authority) {
			// Fail closed on ambiguous userinfo: if '@' appears later on the
			// same line before '/', '?', '#', or an intervening auth header
			// marker, redact up to that '@'; otherwise redact the ambiguous
			// authority up to trailing wrappers (leaving any following auth
			// header marker intact for the header pass).
			lineAt := -1
			if hdrPos < 0 {
				for j := authEnd; j < len(s); j++ {
					if startsAuthHeaderAt(s, j) {
						break
					}
					switch s[j] {
					case '\r', '\n', '/', '?', '#':
						j = len(s)
					case '@':
						lineAt = j
					}
				}
			}
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			if lineAt >= 0 {
				i = lineAt
				continue
			}
			trail := authEnd
			for trail > authStart && isWrapperPunctuation(s[trail-1]) {
				if s[trail-1] == ']' && s[authStart] == '[' && strings.Count(s[authStart:trail], "]") == 1 {
					break
				}
				trail--
			}
			i = trail
			continue
		}
		b.WriteString(s[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func matchAuthHeader(s string, pos int) (prefixEnd int, outerQuote byte, ok bool) {
	if pos > 0 && isASCIIWordByte(s[pos-1]) {
		return 0, 0, false
	}
	for _, name := range []string{"proxy-authorization", "authorization"} {
		if !hasASCIIFoldPrefixAt(s, pos, name) {
			continue
		}
		k := pos + len(name)
		var q byte
		var quoteBS int
		if pos > 0 && (s[pos-1] == '"' || s[pos-1] == '\'') {
			q = s[pos-1]
			quoteBS = precedingBackslashes(s, pos-1)
		}
		keyQuoted := false
		if q != 0 {
			if quoteBS%2 == 0 {
				if k < len(s) && s[k] == q {
					k++
					keyQuoted = true
				}
			} else if hasEscapedClosingQuote(s, k, q, quoteBS) {
				k += quoteBS + 1
				keyQuoted = true
			}
		}
		for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
			k++
		}
		if k < len(s) && s[k] == ':' {
			if keyQuoted || quoteBS%2 != 0 {
				return k + 1, 0, true
			}
			return k + 1, q, true
		}
	}
	return 0, 0, false
}

func canOpenHeaderQuote(s string, pos, start int) bool {
	if pos <= start {
		return true
	}
	switch s[pos-1] {
	case ' ', '\t', '=', ',', ';', ':', '(', '[', '{':
		return true
	default:
		return false
	}
}

func isHTTPHeaderNameByte(b byte) bool {
	if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '-', '_', '.', '!', '#', '$', '%', '&', '*', '+', '^', '`', '|', '~':
		return true
	default:
		return false
	}
}

// scanHTTPHeaderNameColon scans an RFC 9110 HTTP header field name starting at
// pos (beginning with an ASCII letter or '_') and returns the index of the
// terminating ':', or -1 if s[pos:] does not begin with a valid header name.
func scanHTTPHeaderNameColon(s string, pos int) int {
	if pos >= len(s) {
		return -1
	}
	c := s[pos]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
		return -1
	}
	k := pos + 1
	for k < len(s) && isHTTPHeaderNameByte(s[k]) {
		k++
	}
	if k >= len(s) || s[k] != ':' {
		return -1
	}
	return k
}

func normalizeAuthFieldName(name string) (string, bool) {
	if len(name) == 0 || len(name) > 24 {
		return "", false
	}
	var buf [24]byte
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		} else if c == '-' {
			c = '_'
		}
		buf[i] = c
	}
	return string(buf[:len(name)]), true
}

// isColonCredentialFieldName reports whether name (ASCII case-insensitive with
// '-' normalized to '_') is a credential or auth-secret key that can appear in
// colon-delimited auth continuations (e.g. `user: secret`, `password: ...`,
// `response: <hash>`).
func isColonCredentialFieldName(name string) bool {
	norm, ok := normalizeAuthFieldName(name)
	if !ok {
		return false
	}
	switch norm {
	case "user", "username", "pass", "password", "passwd", "passphrase", "pass_phrase", "pwd",
		"secret", "token", "auth_token", "access_token", "refresh_token", "id_token",
		"api_key", "apikey", "client_secret", "credential", "credentials",
		"bearer", "basic", "digest", "signature",
		"nonce", "cnonce", "response",
		"oauth_token", "oauth_signature", "oauth_consumer_key", "oauth_nonce":
		return true
	default:
		return false
	}
}

// isEqualsAuthParamFieldName reports whether name is a credential or RFC 7616
// Digest/OAuth `key=value` auth-parameter name.
func isEqualsAuthParamFieldName(name string) bool {
	if isColonCredentialFieldName(name) {
		return true
	}
	norm, ok := normalizeAuthFieldName(name)
	if !ok {
		return false
	}
	switch norm {
	case "realm", "opaque", "qop", "nc", "algorithm", "userhash", "uri":
		return true
	default:
		return false
	}
}

// isHTTPStatusDiagnosticValue reports whether s[pos:] starts with an HTTP
// status diagnostic such as "503 Service Unavailable", "401 Unauthorized", or
// "HTTP/1.1 503 Service Unavailable" (optional horizontal whitespace, optional
// HTTP/<version> prefix, a 3-digit status code 100-599, followed by whitespace
// or end-of-line).
func isHTTPStatusDiagnosticValue(s string, pos int) bool {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	if pos+6 <= len(s) && strings.EqualFold(s[pos:pos+5], "http/") && s[pos+5] >= '0' && s[pos+5] <= '9' {
		p := pos + 6
		for p < len(s) && ((s[p] >= '0' && s[p] <= '9') || s[p] == '.') {
			p++
		}
		if p < len(s) && (s[p] == ' ' || s[p] == '\t') {
			pos = p
			for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
				pos++
			}
		}
	}
	if pos+3 > len(s) {
		return false
	}
	c0, c1, c2 := s[pos], s[pos+1], s[pos+2]
	if c0 < '1' || c0 > '5' || c1 < '0' || c1 > '9' || c2 < '0' || c2 > '9' {
		return false
	}
	end := pos + 3
	return end == len(s) || s[end] == ' ' || s[end] == '\t' || s[end] == '\r' || s[end] == '\n'
}

// isResponseStatusDiagnosticLine reports whether s[pos:] begins a standalone
// HTTP response status diagnostic line using either ':' or '=' (for example
// "Response: 503 Service Unavailable", "Response: HTTP/1.1 503 ...", or
// "response=503 Service Unavailable").
func isResponseStatusDiagnosticLine(s string, pos int) bool {
	const name = "response"
	if pos+len(name)+1 > len(s) || !strings.EqualFold(s[pos:pos+len(name)], name) {
		return false
	}
	m := pos + len(name)
	for m < len(s) && (s[m] == ' ' || s[m] == '\t') {
		m++
	}
	return m < len(s) && (s[m] == ':' || s[m] == '=') && isHTTPStatusDiagnosticValue(s, m+1)
}

// isColonCredentialHeader reports whether s[pos:nameEnd] followed by ':' at
// colonIdx is a colon-delimited credential field (excluding HTTP status
// diagnostics like "Response: 503 Service Unavailable").
func isColonCredentialHeader(s string, pos, nameEnd, colonIdx int) bool {
	name := s[pos:nameEnd]
	if !isColonCredentialFieldName(name) {
		return false
	}
	if strings.EqualFold(name, "response") && isHTTPStatusDiagnosticValue(s, colonIdx+1) {
		return false
	}
	return true
}

// authParamContinuationDelim reports whether s[pos:] begins a non-obs-fold
// auth-parameter continuation line such as `response="second_secret"`,
// `cnonce=abc`, `,response="second_secret"`, `user: secret`, or `user:"secret"`,
// returning its assignment delimiter ('=' or ':'), or 0 if it does not.
func authParamContinuationDelim(s string, pos int) byte {
	if pos >= len(s) || startsAuthHeaderAt(s, pos) {
		return 0
	}
	if s[pos] == ',' || s[pos] == ';' {
		pos++
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		if pos >= len(s) || startsAuthHeaderAt(s, pos) {
			return 0
		}
	}
	c := s[pos]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
		return 0
	}
	k := pos + 1
	for k < len(s) && isHTTPHeaderNameByte(s[k]) {
		k++
	}
	m := k
	for m < len(s) && (s[m] == ' ' || s[m] == '\t') {
		m++
	}
	if m >= len(s) {
		return 0
	}
	if s[m] == '=' {
		if isEqualsAuthParamFieldName(s[pos:k]) && !(strings.EqualFold(s[pos:k], "response") && isHTTPStatusDiagnosticValue(s, m+1)) {
			return '='
		}
		return 0
	}
	if s[m] == ':' {
		if isColonCredentialHeader(s, pos, k, m) {
			return ':'
		}
		return 0
	}
	return 0
}

// lineHasBalancedQuotes reports whether the single line starting at pos
// contains a positive even number of unescaped openQuote bytes (ignoring
// word-flanked apostrophes when openQuote is '\”), as in
// `response="first_secret"` or `user:"first_secret"`.
func lineHasBalancedQuotes(s string, pos int, openQuote byte) bool {
	if openQuote == 0 {
		return false
	}
	quotes := 0
	escaped := false
	for j := pos; j < len(s) && s[j] != '\r' && s[j] != '\n'; j++ {
		if escaped {
			escaped = false
			continue
		}
		if s[j] == '\\' {
			escaped = true
			continue
		}
		if s[j] == openQuote {
			if openQuote == '\'' && j > pos && j+1 < len(s) && isASCIIWordByte(s[j-1]) && isASCIIWordByte(s[j+1]) {
				continue
			}
			quotes++
		}
	}
	return quotes > 0 && quotes%2 == 0
}

// hasSpacedHTTPHeaderPrefix reports whether s[pos:] begins an independent
// non-auth-parameter header line whose colon is followed by whitespace or
// end-of-line (e.g. "Host: example.com", "X_Request_ID: abc123", or "Empty:").
func hasSpacedHTTPHeaderPrefix(s string, pos int) bool {
	k := scanHTTPHeaderNameColon(s, pos)
	if k < 0 || isColonCredentialHeader(s, pos, k, k) {
		return false
	}
	return k+1 == len(s) || s[k+1] == ' ' || s[k+1] == '\t' || s[k+1] == '\r' || s[k+1] == '\n'
}

// hasUnmatchedClosingQuoteAhead scans line-by-line from pos (stopping before a
// blank line, auth header, or spaced HTTP header) to detect whether openQuote
// has an unmatched closing quote on the current line or a subsequent
// continuation line (for example "user:secret_tok_99\n\""). Embedded word
// apostrophes (e.g. "don't") are ignored when openQuote is '\”.
func hasUnmatchedClosingQuoteAhead(s string, pos int, openQuote byte) bool {
	for lineStart := pos; lineStart < len(s); {
		if s[lineStart] == '\r' || s[lineStart] == '\n' {
			return false
		}
		if startsAuthHeaderAt(s, lineStart) || hasSpacedHTTPHeaderPrefix(s, lineStart) || isResponseStatusDiagnosticLine(s, lineStart) {
			return false
		}
		quotes := 0
		escaped := false
		j := lineStart
		for ; j < len(s) && s[j] != '\r' && s[j] != '\n'; j++ {
			if escaped {
				escaped = false
				continue
			}
			if s[j] == '\\' {
				escaped = true
				continue
			}
			if s[j] == openQuote {
				if openQuote == '\'' && j > lineStart && j+1 < len(s) && isASCIIWordByte(s[j-1]) && isASCIIWordByte(s[j+1]) {
					continue
				}
				quotes++
			}
		}
		if (lineStart == pos && quotes > 0) || quotes%2 != 0 {
			return true
		}
		if j >= len(s) {
			return false
		}
		if s[j] == '\r' && j+1 < len(s) && s[j+1] == '\n' {
			j += 2
		} else {
			j++
		}
		lineStart = j
	}
	return false
}

// looksLikeHTTPHeaderLine reports whether s[pos:] begins an independent HTTP
// header or labeled diagnostic line (such as "X-Keep: ok", "X_Request_ID: abc",
// compact "Host:example.com", or a quoted auth header marker) rather than a
// continuation of an unclosed quoted auth value.
func looksLikeHTTPHeaderLine(s string, pos int, openQuote byte) bool {
	if pos >= len(s) {
		return false
	}
	if startsAuthHeaderAt(s, pos) {
		return true
	}
	k := scanHTTPHeaderNameColon(s, pos)
	if k < 0 {
		return false
	}
	if openQuote != 0 && isColonCredentialHeader(s, pos, k, k) {
		return false
	}
	if k+1 == len(s) || s[k+1] == ' ' || s[k+1] == '\t' || s[k+1] == '\r' || s[k+1] == '\n' {
		return true
	}
	// Reject URL schemes such as "https://..." inside a multiline quoted value.
	if strings.HasPrefix(s[k:], "://") {
		return false
	}
	// For compact token:value lines with zero whitespace after ':', keep
	// redacting if openQuote is closed on this line or a following continuation
	// line (e.g. "user:secret_tok_99\n\"").
	if openQuote != 0 && hasUnmatchedClosingQuoteAhead(s, pos, openQuote) {
		return false
	}
	return true
}

// skipHeaderValueEnd consumes an HTTP header value fail-closed through quoted
// strings, comma/semicolon-separated parameters (e.g. Digest auth), RFC 7230
// obs-fold continuation lines, and malformed unclosed multiline quoted auth
// continuations while stopping before blank lines or independent HTTP headers.
// When the entire header was wrapped in outerQuote, consumption stops before
// the matching unescaped closing quote so following independent lines remain
// intact.
func skipHeaderValueEnd(s string, start int, outerQuote byte) int {
	if outerQuote != 0 {
		escaped := false
		for j := start; j < len(s); j++ {
			c := s[j]
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == outerQuote {
				return j
			}
		}
		return len(s)
	}
	var quote byte
	escaped := false
	var continuedDelim byte
	for j := start; j < len(s); j++ {
		c := s[j]
		if c == '\r' || c == '\n' {
			next := j + 1
			if c == '\r' && next < len(s) && s[next] == '\n' {
				next++
			}
			if next < len(s) && (s[next] == ' ' || s[next] == '\t') {
				continuedDelim = 0
				j = next
				escaped = false
				continue
			}
			if next < len(s) && s[next] != '\r' && s[next] != '\n' {
				if isResponseStatusDiagnosticLine(s, next) {
					return j
				}
				if quote != 0 && !looksLikeHTTPHeaderLine(s, next, quote) {
					delim := authParamContinuationDelim(s, next)
					if delim != 0 && lineHasBalancedQuotes(s, next, quote) {
						continuedDelim = delim
					} else {
						continuedDelim = 0
					}
					j = next - 1
					escaped = false
					continue
				}
				if continuedDelim != 0 && authParamContinuationDelim(s, next) == continuedDelim {
					j = next - 1
					escaped = false
					continue
				}
			}
			return j
		}
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\\' && j+1 < len(s) {
			j++
			continue
		}
		if (c == '"' || c == '\'') && canOpenHeaderQuote(s, j, start) {
			quote = c
		}
	}
	return len(s)
}

// redactNetworkError strips URL userinfo and Authorization/Proxy-Authorization
// header values from transport errors using byte-wise ASCII folding.
func redactNetworkError(message string) string {
	message = redactURLUserinfo(message)
	var b strings.Builder
	b.Grow(len(message))
	for i := 0; i < len(message); {
		if prefixEnd, outerQuote, ok := matchAuthHeader(message, i); ok {
			b.WriteString(message[i:prefixEnd])
			b.WriteString(" [REDACTED]")
			i = skipHeaderValueEnd(message, prefixEnd, outerQuote)
			continue
		}
		b.WriteByte(message[i])
		i++
	}
	return b.String()
}
