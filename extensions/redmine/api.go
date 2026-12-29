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
