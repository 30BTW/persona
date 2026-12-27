package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	defaultAPIBase   = "https://app.asana.com/api/1.0"
	maxResponseBytes = 4 << 20
	maxTokenBytes    = 1024
	maxGIDBytes      = 40
	maxOffsetBytes   = 2048
)

var (
	errToken        = errors.New("Asana rejected the personal access token; replace it in extension settings")
	errInvalidToken = errors.New("Asana personal access token contains unsupported whitespace or control characters")
	errUnavailable  = errors.New("Asana could not be reached; try again later")
	errNotFound     = errors.New("Asana could not find that workspace, project or task")
	errRateLimited  = errors.New("Asana rate limit reached; try again later")
	errRedirect     = errors.New("Asana redirected the request; redirects are not allowed")
)

type client struct {
	base, token               string
	baseInvalid, tokenInvalid bool
	http                      *http.Client
}

func validateToken(value string) error {
	if len(value) == 0 || len(value) > maxTokenBytes {
		return errInvalidToken
	}
	for _, r := range value {
		if unicode.IsSpace(r) || isForbiddenSingleLineRune(r) || r < 0x21 || r > 0x7e {
			return errInvalidToken
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func validateBaseURL(raw string) (string, error) {
	if strings.ContainsFunc(raw, isForbiddenSingleLineRune) {
		return "", errors.New("Asana API base URL is invalid")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("Asana API base URL is invalid")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("Asana API base URL is invalid")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", errors.New("Asana API base URL must use HTTPS")
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func newClient(base, token string) *client {
	token = strings.TrimSpace(token)
	c := &client{
		token: token,
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
	if strings.TrimSpace(base) != "" {
		cleanBase, err := validateBaseURL(base)
		if err != nil {
			c.baseInvalid = true
		} else {
			c.base = cleanBase
		}
	}
	if token != "" && validateToken(token) != nil {
		c.tokenInvalid = true
	}
	return c
}

func (c *client) configured() bool {
	return c != nil && !c.baseInvalid && !c.tokenInvalid && c.base != "" && c.token != ""
}

func (c *client) configError() error {
	if c == nil {
		return errors.New("Asana personal access token is not configured")
	}
	if c.baseInvalid {
		return errors.New("Asana API base URL is invalid")
	}
	if c.tokenInvalid {
		return errInvalidToken
	}
	if c.base == "" || c.token == "" {
		return errors.New("Asana personal access token is not configured")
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

func isURLAuthorityTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'', ')', '>', ']', ',', ';':
		return true
	default:
		return false
	}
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
		for authEnd < len(s) && !isURLAuthorityTerminator(s[authEnd]) {
			authEnd++
		}
		authority := s[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		b.WriteString(s[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func skipHeaderValueEnd(s string, start int) int {
	j := start
	for j < len(s) {
		switch s[j] {
		case '\r', '\n', '"', '\'', ',', ';', ')':
			return j
		}
		j++
	}
	return j
}

func skipTokenValueEnd(s string, start int) int {
	j := start
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	if j < len(s) && (s[j] == '"' || s[j] == '\'') {
		quote := s[j]
		j++
		for j < len(s) && s[j] != quote {
			j++
		}
		if j < len(s) {
			j++
		}
		return j
	}
	for j < len(s) {
		switch s[j] {
		case ' ', '\t', '\r', '\n', '"', '\'', ',', ';', ')', '>', ']', '&', '#':
			return j
		}
		j++
	}
	return j
}

// redactSensitiveText removes explicit token occurrences, URL/proxy userinfo,
// and authorization/credential values using raw byte-offset ASCII folding so
// multi-byte UTF-8 case expansions (such as U+023A) never shift slice offsets.
func redactSensitiveText(msg, token string) string {
	s := msg
	if token != "" {
		s = strings.ReplaceAll(s, token, "[REDACTED]")
		if qe := url.QueryEscape(token); qe != "" && qe != token {
			s = strings.ReplaceAll(s, qe, "[REDACTED]")
		}
		if pe := url.PathEscape(token); pe != "" && pe != token {
			s = strings.ReplaceAll(s, pe, "[REDACTED]")
		}
	}
	s = redactURLUserinfo(s)

	type headerRule struct {
		prefix  string
		display string
	}
	headerRules := [...]headerRule{
		{prefix: "proxy-authorization:", display: "Proxy-Authorization: [REDACTED]"},
		{prefix: "authorization:", display: "Authorization: [REDACTED]"},
	}
	schemeRules := [...]headerRule{
		{prefix: "bearer ", display: "Bearer [REDACTED]"},
		{prefix: "bearer\t", display: "Bearer [REDACTED]"},
		{prefix: "basic ", display: "Basic [REDACTED]"},
		{prefix: "basic\t", display: "Basic [REDACTED]"},
	}
	kvPrefixes := [...]string{
		"access_token=",
		"token=",
		"password=",
		"passwd=",
		"secret=",
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		wordBoundary := i == 0 || !isASCIIWordByte(s[i-1])
		matched := false
		if wordBoundary {
			for _, rule := range headerRules {
				if hasASCIIFoldPrefixAt(s, i, rule.prefix) {
					b.WriteString(rule.display)
					i = skipHeaderValueEnd(s, i+len(rule.prefix))
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		if wordBoundary {
			for _, rule := range schemeRules {
				if hasASCIIFoldPrefixAt(s, i, rule.prefix) {
					b.WriteString(rule.display)
					i = skipTokenValueEnd(s, i+len(rule.prefix))
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		if wordBoundary {
			for _, prefix := range kvPrefixes {
				if hasASCIIFoldPrefixAt(s, i, prefix) {
					b.WriteString(s[i : i+len(prefix)])
					b.WriteString("[REDACTED]")
					i = skipTokenValueEnd(s, i+len(prefix))
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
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
		return errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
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
		return errors.New("Asana returned an oversized response")
	}
	if err != nil {
		return classifyTransportError(ctx, err)
	}
	switch {
	case res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			return errors.New("Asana returned an empty response")
		}
		if trimmed[0] != '{' {
			return errors.New("Asana returned invalid JSON")
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(out); err != nil {
			return errors.New("Asana returned invalid JSON")
		}
		if _, err := dec.Token(); err != io.EOF {
			return errors.New("Asana returned invalid JSON")
		}
		return nil
	case res.StatusCode == http.StatusNoContent:
		if out == nil {
			return nil
		}
		return errors.New("Asana returned an empty response")
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return errRedirect
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return errToken
	case res.StatusCode == http.StatusNotFound:
		return errNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return errors.New("Asana rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("Asana returned HTTP %d", res.StatusCode)
	}
}

func validGID(value string) error {
	if len(value) == 0 || len(value) > maxGIDBytes {
		return errors.New("workspace, project or task GID is invalid")
	}
	for i := range len(value) {
		b := value[i]
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_') {
			return errors.New("workspace, project or task GID is invalid")
		}
	}
	return nil
}

func validOffset(value string) error {
	if len(value) > maxOffsetBytes || strings.TrimSpace(value) != value || strings.ContainsFunc(value, isForbiddenSingleLineRune) {
		return errors.New("invalid Asana pagination offset")
	}
	return nil
}

func pagination(offset, fields string) (url.Values, error) {
	if err := validOffset(offset); err != nil {
		return nil, err
	}
	q := url.Values{"limit": {"100"}}
	if offset != "" {
		q.Set("offset", offset)
	}
	if fields != "" {
		q.Set("opt_fields", fields)
	}
	return q, nil
}

func (c *client) workspaces(ctx context.Context, offset string) (page[workspace], error) {
	q, err := pagination(offset, "name,is_organization")
	if err != nil {
		return page[workspace]{}, err
	}
	var out page[workspace]
	err = c.do(ctx, http.MethodGet, "/workspaces", q, nil, &out)
	return out, err
}

func (c *client) projects(ctx context.Context, workspaceGID, offset string) (page[resource], error) {
	if err := validGID(workspaceGID); err != nil {
		return page[resource]{}, err
	}
	q, err := pagination(offset, "name,resource_type,archived")
	if err != nil {
		return page[resource]{}, err
	}
	q.Set("workspace", workspaceGID)
	q.Set("archived", "false")
	var out page[resource]
	err = c.do(ctx, http.MethodGet, "/projects", q, nil, &out)
	return out, err
}

func (c *client) project(ctx context.Context, gid string) (project, error) {
	if err := validGID(gid); err != nil {
		return project{}, err
	}
	var out struct {
		Data project `json:"data"`
	}
	q := url.Values{"opt_fields": {"name,archived,workspace.name"}}
	err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(gid), q, nil, &out)
	return out.Data, err
}

func (c *client) tasks(ctx context.Context, workspaceGID, offset string) (page[task], error) {
	if err := validGID(workspaceGID); err != nil {
		return page[task]{}, err
	}
	q, err := pagination(offset, "name,notes,completed,completed_at,due_on,due_at,start_on,permalink_url,resource_subtype,assignee.name,projects.name")
	if err != nil {
		return page[task]{}, err
	}
	q.Set("workspace", workspaceGID)
	q.Set("assignee", "me")
	q.Set("completed_since", "now")
	var out page[task]
	err = c.do(ctx, http.MethodGet, "/tasks", q, nil, &out)
	return out, err
}

func (c *client) task(ctx context.Context, gid string) (task, error) {
	var out struct {
		Data task `json:"data"`
	}
	if err := validGID(gid); err != nil {
		return task{}, err
	}
	q := url.Values{"opt_fields": {"name,notes,completed,completed_at,due_on,due_at,start_on,permalink_url,resource_subtype,assignee.name,projects.name,workspace.name"}}
	err := c.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(gid), q, nil, &out)
	return out.Data, err
}

func (c *client) createTask(ctx context.Context, workspaceGID, projectGID, name, notes, dueOn string) (task, error) {
	if err := validGID(workspaceGID); err != nil {
		return task{}, err
	}
	if projectGID != "" {
		if err := validGID(projectGID); err != nil {
			return task{}, err
		}
	}
	body := createTaskBody{
		Workspace: workspaceGID,
		Assignee:  "me",
		Name:      name,
		Notes:     notes,
		DueOn:     dueOn,
	}
	if projectGID != "" {
		body.Projects = []string{projectGID}
	}
	var out struct {
		Data task `json:"data"`
	}
	err := c.do(ctx, http.MethodPost, "/tasks", nil, createTaskRequest{Data: body}, &out)
	return out.Data, err
}

func (c *client) completeTask(ctx context.Context, gid string) (task, error) {
	if err := validGID(gid); err != nil {
		return task{}, err
	}
	var out struct {
		Data task `json:"data"`
	}
	err := c.do(ctx, http.MethodPut, "/tasks/"+url.PathEscape(gid), nil, completeTaskRequest{Data: completeTaskBody{Completed: true}}, &out)
	return out.Data, err
}

func safeTaskLink(raw string) string {
	if raw == "" || len(raw) > wire.StringMost || strings.TrimSpace(raw) != raw || strings.ContainsFunc(raw, isForbiddenSingleLineRune) {
		return ""
	}
	if !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "app.asana.com") || u.User != nil {
		return ""
	}
	if port := u.Port(); port != "" && port != "443" {
		return ""
	}
	return raw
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
