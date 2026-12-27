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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxResponseBytes = 4 << 20
	maxURLLen        = 2048
	maxOffset        = 1000000
)

var (
	errNotConfigured = errors.New("Redmine API key is not configured")
	errInvalidToken  = errors.New("Redmine API key contains unsupported whitespace or control characters")
	errToken         = errors.New("Redmine rejected the API key; replace it in extension settings")
	errUnavailable   = errors.New("Redmine could not be reached; try again later")
	errNotFound      = errors.New("Redmine could not find that issue or project")
	errRateLimited   = errors.New("Redmine rate limit reached; try again later")

	redmineAPIKeyHeaderRe = regexp.MustCompile(`(?i)\bX-Redmine-API-Key\s*:\s*\S+`)
	apiKeyHeaderRe        = regexp.MustCompile(`(?i)\bX-API-Key\s*:\s*\S+`)
	authHeaderRe          = regexp.MustCompile(`(?i)\bAuthorization\s*:\s*\S+(?:\s+\S+)?`)
	bearerSecretRe        = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	basicSecretRe         = regexp.MustCompile(`(?i)\bBasic\s+\S+`)
	querySecretRe         = regexp.MustCompile(`(?i)([?&](?:key|api_key|token|access_token|password|secret)=)[^&\s"'<>]+`)
	urlCredentialsRe      = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@"']+(@)`)

	urlSchemePrefixes = []string{"https", "http", "wss", "ws", "socks5h", "socks5"}
)

type client struct {
	base         string
	baseURL      *url.URL
	token        string
	tokenInvalid bool
	http         *http.Client
}

type createIssuePayload struct {
	ProjectID   int64  `json:"project_id"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
}

type createIssueRequest struct {
	Issue createIssuePayload `json:"issue"`
}

func newClient(base, token string) *client {
	cleanBase := strings.TrimRight(strings.TrimSpace(base), "/")
	var parsedBase *url.URL
	if cleanBase != "" {
		if u, err := url.Parse(cleanBase); err == nil && u != nil && u.Scheme != "" && u.Host != "" && u.User == nil {
			parsedBase = u
		}
	}
	parsedToken, err := parseAPIKey(token)
	return &client{
		base:         cleanBase,
		baseURL:      parsedBase,
		token:        parsedToken,
		tokenInvalid: err != nil,
		http:         ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func (c *client) configured() bool {
	return c != nil && c.base != "" && c.baseURL != nil && c.token != "" && !c.tokenInvalid
}

// equalASCIIFold compares s against a lowercase ASCII literal strictly by byte
// offset without allocating or shifting UTF-8 byte lengths.
func equalASCIIFold(s, lowerASCII string) bool {
	if len(s) != len(lowerASCII) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

func containsASCIIFold(s, lowerASCII string) bool {
	n := len(lowerASCII)
	if n == 0 || len(s) < n {
		return false
	}
	for i := 0; i+n <= len(s); i++ {
		if equalASCIIFold(s[i:i+n], lowerASCII) {
			return true
		}
	}
	return false
}

// findURLScheme scans s by original byte offsets using ASCII-only case folding so
// Unicode characters whose lowercase form expands UTF-8 byte length (e.g. U+023A)
// can never shift slice indices out of bounds or into URL credentials.
func findURLScheme(s string) (idx, schemeLen int) {
	const sep = "://"
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], sep)
		if rel < 0 {
			return -1, 0
		}
		pos := off + rel
		bestStart := -1
		for _, p := range urlSchemePrefixes {
			if pos < len(p) {
				continue
			}
			start := pos - len(p)
			if equalASCIIFold(s[start:pos], p) && (bestStart < 0 || start < bestStart) {
				bestStart = start
			}
		}
		if bestStart >= 0 {
			return bestStart, pos + len(sep) - bestStart
		}
		off = pos + len(sep)
	}
	return -1, 0
}

func isURLStopByte(c byte) bool {
	if c <= 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '"', '\'', '<', '>', '`':
		return true
	}
	return false
}

func isTrailingURLPunct(c byte) bool {
	switch c {
	case ')', ']', ',', ';', ':':
		return true
	}
	return false
}

// scrubURLs replaces any embedded URL (http/https/ws/wss/socks5/socks5h) in s
// with its scheme and hostname only, stripping userinfo, path, query, and
// fragment strictly by original byte offsets.
func scrubURLs(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if idx, schemeLen := findURLScheme(s[i:]); idx >= 0 {
			b.WriteString(s[i : i+idx])
			start := i + idx
			end := start + schemeLen
			for end < len(s) && !isURLStopByte(s[end]) {
				end++
			}
			tok := s[start:end]
			trailStart := len(tok)
			for trailStart > schemeLen && isTrailingURLPunct(tok[trailStart-1]) {
				trailStart--
			}
			rawURL, trail := tok[:trailStart], tok[trailStart:]
			if u, err := url.Parse(rawURL); err == nil && u != nil && u.Hostname() != "" {
				b.WriteString(strings.ToLower(u.Scheme))
				b.WriteString("://")
				host := u.Hostname()
				if strings.Contains(host, ":") {
					b.WriteByte('[')
					b.WriteString(host)
					b.WriteByte(']')
				} else {
					b.WriteString(host)
				}
			} else {
				b.WriteString("[redacted-url]")
			}
			b.WriteString(trail)
			i = end
			continue
		}
		b.WriteString(s[i:])
		break
	}
	return b.String()
}

func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if userInfo := u.User.String(); userInfo != "" {
				text = strings.ReplaceAll(text, userInfo, "[REDACTED]")
			}
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	text = scrubURLs(text)
	text = urlCredentialsRe.ReplaceAllString(text, "${1}[REDACTED]${2}")
	text = redmineAPIKeyHeaderRe.ReplaceAllString(text, "X-Redmine-API-Key: [REDACTED]")
	text = apiKeyHeaderRe.ReplaceAllString(text, "X-API-Key: [REDACTED]")
	text = authHeaderRe.ReplaceAllString(text, "Authorization: [REDACTED]")
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = basicSecretRe.ReplaceAllString(text, "Basic [REDACTED]")
	text = querySecretRe.ReplaceAllString(text, "${1}[REDACTED]")
	return sanitizeInline(text)
}

func redactError(err error, token string) string {
	return redactSecrets(redactErrorDepth(err, token, 0), token)
}

func redactErrorDepth(err error, token string, depth int) string {
	if err == nil {
		return ""
	}
	if depth < 8 {
		var ue *url.Error
		if errors.As(err, &ue) {
			host := ""
			if u, perr := url.Parse(ue.URL); perr == nil && u != nil {
				host = u.Hostname()
			}
			inner := redactErrorDepth(ue.Err, token, depth+1)
			if host != "" {
				return sanitizeInline(fmt.Sprintf("%s %s: %s", ue.Op, host, inner))
			}
			return sanitizeInline(fmt.Sprintf("%s: %s", ue.Op, inner))
		}
	}
	return redactSecrets(err.Error(), token)
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactError(err, token))
}

func validAPIPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") {
		return false
	}
	if containsASCIIFold(path, "%2f") || containsASCIIFold(path, "%5c") || containsASCIIFold(path, "%2e") {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil {
		return errNotConfigured
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if !c.configured() {
		return errNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if !validAPIPath(path) {
		return errors.New("refusing to send Redmine credentials to an invalid request path")
	}
	basePrefix := strings.TrimRight(c.baseURL.Path, "/")
	target, err := url.Parse(c.base + path)
	if err != nil || target == nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil ||
		target.Fragment != "" || (basePrefix != "" && !strings.HasPrefix(target.Path, basePrefix+"/")) {
		return errors.New("refusing to send Redmine credentials outside the configured instance")
	}
	if query != nil {
		target.RawQuery = query.Encode()
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("X-Redmine-API-Key", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := ext.CloneNoRedirectClient(c.http)
	res, err := httpClient.Do(req)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Redmine returned an oversized response")
	}
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Redmine returned invalid JSON")
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(out); err != nil {
			return errors.New("Redmine returned invalid JSON")
		}
		if _, err := dec.Token(); err != io.EOF {
			return errors.New("Redmine returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errors.New("Redmine returned an empty response")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Redmine rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Redmine returned HTTP %d", res.StatusCode)
	}
}

func validOffset(offset int) error {
	if offset < 0 || offset > maxOffset {
		return errors.New("offset must be between 0 and 1000000")
	}
	return nil
}

func (c *client) issues(ctx context.Context, offset int) (issuePage, error) {
	if err := validOffset(offset); err != nil {
		return issuePage{}, err
	}
	q := url.Values{"assigned_to_id": {"me"}, "status_id": {"open"}, "limit": {"50"}, "offset": {strconv.Itoa(offset)}, "sort": {"updated_on:desc"}}
	var out issuePage
	err := c.do(ctx, http.MethodGet, "/issues.json", q, nil, &out)
	return out, err
}

func (c *client) issue(ctx context.Context, id int64) (issue, error) {
	if id <= 0 {
		return issue{}, errors.New("issue ID must be positive")
	}
	var out struct {
		Issue issue `json:"issue"`
	}
	q := url.Values{"include": {"journals"}}
	err := c.do(ctx, http.MethodGet, "/issues/"+strconv.FormatInt(id, 10)+".json", q, nil, &out)
	return out.Issue, err
}

func (c *client) projects(ctx context.Context, offset int) (projectPage, error) {
	if err := validOffset(offset); err != nil {
		return projectPage{}, err
	}
	q := url.Values{"limit": {"100"}, "offset": {strconv.Itoa(offset)}}
	var out projectPage
	err := c.do(ctx, http.MethodGet, "/projects.json", q, nil, &out)
	return out, err
}

func (c *client) project(ctx context.Context, id int64) (namedResource, error) {
	if id <= 0 {
		return namedResource{}, errors.New("project ID must be positive")
	}
	var out struct {
		Project namedResource `json:"project"`
	}
	err := c.do(ctx, http.MethodGet, "/projects/"+strconv.FormatInt(id, 10)+".json", nil, nil, &out)
	return out.Project, err
}

func (c *client) createIssue(ctx context.Context, projectID int64, subject, description string) (issue, error) {
	if projectID <= 0 {
		return issue{}, errors.New("project ID must be positive")
	}
	var out struct {
		Issue issue `json:"issue"`
	}
	body := createIssueRequest{
		Issue: createIssuePayload{
			ProjectID:   projectID,
			Subject:     subject,
			Description: description,
		},
	}
	if err := c.do(ctx, http.MethodPost, "/issues.json", nil, body, &out); err != nil {
		return issue{}, err
	}
	if out.Issue.ID <= 0 {
		return issue{}, errors.New("Redmine returned an invalid issue response")
	}
	return out.Issue, nil
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
