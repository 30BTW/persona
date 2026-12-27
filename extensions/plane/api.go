package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxResponseBytes = 4 << 20
	maxURLLen        = 2048
)

var (
	errNotConfigured = errors.New("Plane API key is not configured")
	errInvalidToken  = errors.New("Plane API key contains unsupported whitespace or control characters")
	errToken         = errors.New("Plane rejected the API key; replace it in extension settings")
	errUnavailable   = errors.New("Plane could not be reached; try again later")
	errNotFound      = errors.New("Plane could not find that project or work item")
	errRateLimited   = errors.New("Plane rate limit reached; try again later")

	bearerSecretRe   = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	basicSecretRe    = regexp.MustCompile(`(?i)\bBasic\s+\S+`)
	apiKeyHeaderRe   = regexp.MustCompile(`(?i)\bX-API-Key\s*:\s*\S+`)
	urlCredentialsRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@"']+(@)`)
)

type client struct {
	base         string
	baseURL      *url.URL
	token        string
	tokenInvalid bool
	http         *http.Client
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

func redactSecrets(text, token string) string {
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
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	text = apiKeyHeaderRe.ReplaceAllString(text, "X-API-Key: [REDACTED]")
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = basicSecretRe.ReplaceAllString(text, "Basic [REDACTED]")
	text = urlCredentialsRe.ReplaceAllString(text, "${1}[REDACTED]${2}")
	return text
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), token))
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	return c.doRequest(ctx, method, path, query, in, out, false)
}

func (c *client) doRequest(ctx context.Context, method, path string, query url.Values, in, out any, allowEmpty bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil {
		return errNotConfigured
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if c.token == "" || c.base == "" || c.baseURL == nil {
		return errNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") {
		return errors.New("refusing to send Plane credentials to an invalid request path")
	}
	basePrefix := strings.TrimRight(c.baseURL.Path, "/")
	target, err := url.Parse(c.base + path)
	if err != nil || target == nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil ||
		target.Fragment != "" || (basePrefix != "" && !strings.HasPrefix(target.Path, basePrefix+"/")) {
		return errors.New("refusing to send Plane credentials outside the configured instance")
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
	req.Header.Set("X-API-Key", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("Plane returned an oversized response")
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
		if len(trimmed) == 0 {
			if allowEmpty {
				return nil
			}
			return errors.New("Plane returned invalid JSON")
		}
		if bytes.Equal(trimmed, []byte("null")) {
			return errors.New("Plane returned invalid JSON")
		}
		if err := json.Unmarshal(trimmed, out); err != nil {
			return errors.New("Plane returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil && !allowEmpty {
			return errors.New("Plane returned an empty response")
		}
		if out != nil && len(bytes.TrimSpace(data)) > 0 {
			return errors.New("Plane returned invalid JSON")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Plane rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Plane returned HTTP %d", res.StatusCode)
	}
}

var slugPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
var cursorPattern = regexp.MustCompile(`^[1-9][0-9]{0,2}:[0-9]{1,8}:[01]$`)

func validSlug(value string) error {
	if !slugPattern.MatchString(value) {
		return errors.New("workspace slug must contain only letters, numbers, underscores and hyphens")
	}
	return nil
}

func validID(value string) error {
	if len(value) == 0 || len(value) > 128 || !utf8.ValidString(value) || value == "." || value == ".." ||
		strings.TrimSpace(value) != value || strings.ContainsAny(value, "/\\?#%") {
		return errors.New("project or work item ID is invalid")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return errors.New("project or work item ID is invalid")
		}
	}
	return nil
}

func validCursor(value string) error {
	if value != "" && !cursorPattern.MatchString(value) {
		return errors.New("invalid Plane pagination cursor; use the returned next_cursor")
	}
	return nil
}

func (c *client) projectPath(workspace, project string) string {
	return "/workspaces/" + url.PathEscape(workspace) + "/projects/" + url.PathEscape(project)
}

func (c *client) itemPath(workspace, project, id string) string {
	return c.projectPath(workspace, project) + "/work-items/" + url.PathEscape(id) + "/"
}

func (c *client) projects(ctx context.Context, workspace, cursor string) (page[project], error) {
	if err := validSlug(workspace); err != nil {
		return page[project]{}, err
	}
	if err := validCursor(cursor); err != nil {
		return page[project]{}, err
	}
	q := url.Values{"per_page": {"100"}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var out page[project]
	err := c.do(ctx, http.MethodGet, "/workspaces/"+url.PathEscape(workspace)+"/projects/", q, nil, &out)
	return out, err
}

func (c *client) workItems(ctx context.Context, workspace, project, cursor string) (page[workItem], error) {
	if err := validSlug(workspace); err != nil {
		return page[workItem]{}, err
	}
	if err := validID(project); err != nil {
		return page[workItem]{}, err
	}
	if err := validCursor(cursor); err != nil {
		return page[workItem]{}, err
	}
	q := url.Values{"per_page": {"50"}, "expand": {"state"}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var out page[workItem]
	err := c.do(ctx, http.MethodGet, c.projectPath(workspace, project)+"/work-items/", q, nil, &out)
	return out, err
}

func (c *client) workItem(ctx context.Context, workspace, project, id string) (workItem, error) {
	var out workItem
	if err := validSlug(workspace); err != nil {
		return out, err
	}
	if err := validID(project); err != nil {
		return out, err
	}
	if err := validID(id); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, c.itemPath(workspace, project, id), url.Values{"expand": {"state"}}, nil, &out)
	return out, err
}

func (c *client) states(ctx context.Context, workspace, project string) ([]workflowState, error) {
	if err := validSlug(workspace); err != nil {
		return nil, err
	}
	if err := validID(project); err != nil {
		return nil, err
	}
	var out []workflowState
	seen := map[string]bool{"": true}
	const maxStatePages = 20
	for cursor, pages := "", 0; ; pages++ {
		if pages >= maxStatePages {
			return nil, errors.New("Plane returned too many state pages")
		}
		if err := validCursor(cursor); err != nil {
			return nil, err
		}
		q := url.Values{"per_page": {"100"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page page[workflowState]
		if err := c.do(ctx, http.MethodGet, c.projectPath(workspace, project)+"/states/", q, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		if !page.NextPageResults {
			return out, nil
		}
		if page.NextCursor == "" || seen[page.NextCursor] {
			return nil, errors.New("Plane returned a stuck state pagination cursor")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
}

func (c *client) create(ctx context.Context, workspace, project string, body any) (workItem, error) {
	var out workItem
	if err := validSlug(workspace); err != nil {
		return out, err
	}
	if err := validID(project); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodPost, c.projectPath(workspace, project)+"/work-items/", nil, body, &out)
	return out, err
}

func (c *client) update(ctx context.Context, workspace, project, id string, body any) (workItem, error) {
	var out workItem
	if err := validSlug(workspace); err != nil {
		return out, err
	}
	if err := validID(project); err != nil {
		return out, err
	}
	if err := validID(id); err != nil {
		return out, err
	}
	if err := c.doRequest(ctx, http.MethodPatch, c.itemPath(workspace, project, id), nil, body, &out, true); err != nil {
		return out, err
	}
	if out.ID == "" {
		out.ID = id
	}
	if out.Project == "" {
		out.Project = project
	}
	switch patch := body.(type) {
	case updateWorkItemBody:
		if out.Priority == "" {
			out.Priority = patch.Priority
		}
		if out.State.ID == "" {
			out.State.ID = patch.State
		}
	case *updateWorkItemBody:
		if patch != nil {
			if out.Priority == "" {
				out.Priority = patch.Priority
			}
			if out.State.ID == "" {
				out.State.ID = patch.State
			}
		}
	}
	return out, nil
}

func httpsLink(raw string) bool {
	if !strings.HasPrefix(raw, "https://") || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost || len(raw) > maxURLLen {
		return false
	}
	if strings.ContainsRune(raw, '\\') {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Opaque != "" || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return false
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return false
		}
	}
	return wire.CheckHTTPS(raw, "link") == nil
}

func (c *client) itemURL(item workItem) string {
	if !httpsLink(item.WebURL) {
		return ""
	}
	return item.WebURL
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
