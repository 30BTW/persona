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
)

const maxResponseBody = 4 << 20

var (
	errToken       = errors.New("ClickUp rejected the personal API key; replace it in extension settings")
	errBadToken    = errors.New("ClickUp personal API key contains unsupported whitespace or control characters")
	errNoToken     = errors.New("ClickUp personal API key is not configured")
	errUnavailable = errors.New("ClickUp could not be reached; try again later")
	errNotFound    = errors.New("ClickUp could not find that task, list or workspace")
	errRateLimited = errors.New("ClickUp rate limit reached; try again later")
	errRedirect    = errors.New("ClickUp redirected the request; redirects are not allowed")
)

type client struct {
	base, token string
	http        *http.Client
	err         error
}

type createTaskPayload struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Assignees   []int64 `json:"assignees"`
}

func newClient(base, token string) *client {
	c := &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http:  ext.NewSafeHTTPClient(20 * time.Second),
	}
	if c.token != "" && validAPIToken(c.token) != nil {
		c.err = errBadToken
	}
	return c
}

func validAPIToken(token string) error {
	if !utf8.ValidString(token) || len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) >= 0 {
		return errBadToken
	}
	return nil
}

func (c *client) redact(text string) string {
	text = redactURLUserinfo(text)
	if c != nil && c.token != "" {
		text = strings.ReplaceAll(text, c.token, "[redacted]")
	}
	return text
}

// redactURLUserinfo scans the original bytes, so mixed-case schemes and
// multibyte runes cannot shift a replacement offset or expose userinfo.
func redactURLUserinfo(text string) string {
	if !strings.Contains(text, "://") || !strings.Contains(text, "@") {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			out.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(text[i:authStart])
		rest := text[authStart:]
		end := strings.IndexAny(rest, "/?# \t\r\n\"'<>()")
		if end < 0 {
			end = len(rest)
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[redacted]@")
			out.WriteString(authority[at+1:])
		} else {
			out.WriteString(authority)
		}
		i = authStart + end
	}
	return out.String()
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c == nil || c.token == "" {
		return errNoToken
	}
	if c.err != nil {
		return c.err
	}
	if c.http == nil {
		return errUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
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
		return errors.New("invalid ClickUp request")
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, ctxErr)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %s", errUnavailable, clipText(c.redact(err.Error()), 300))
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return errRedirect
	}
	data, err := ext.ReadBounded(res.Body, maxResponseBody)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return errors.New("ClickUp returned an oversized response")
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%w: %w", errUnavailable, ctxErr)
		}
		if errors.Is(err, context.Canceled) {
			return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return errUnavailable
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("ClickUp returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("ClickUp rejected the operation; check the fields and permissions")
	default:
		return fmt.Errorf("ClickUp returned HTTP %d", res.StatusCode)
	}
}

func validID(value string) error {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > 100 || value == "." || value == ".." || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\\/?#") {
		return errors.New("task, list or workspace ID must be a single path segment")
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r) {
			return errors.New("task, list or workspace ID must be a single path segment")
		}
	}
	return nil
}

func (c *client) user(ctx context.Context) (user, error) {
	var out struct {
		User user `json:"user"`
	}
	err := c.do(ctx, http.MethodGet, "/user", nil, nil, &out)
	return out.User, err
}

func (c *client) teams(ctx context.Context) ([]team, error) {
	var out teamPage
	err := c.do(ctx, http.MethodGet, "/team", nil, nil, &out)
	return out.Teams, err
}

func (c *client) spaces(ctx context.Context, teamID string) ([]struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}, error) {
	if err := validID(teamID); err != nil {
		return nil, err
	}
	var out struct {
		Spaces []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"spaces"`
	}
	err := c.do(ctx, http.MethodGet, "/team/"+url.PathEscape(teamID)+"/space", nil, nil, &out)
	return out.Spaces, err
}

func (c *client) lists(ctx context.Context, spaceID string) ([]taskList, error) {
	if err := validID(spaceID); err != nil {
		return nil, err
	}
	var out listPage
	err := c.do(ctx, http.MethodGet, "/space/"+url.PathEscape(spaceID)+"/list", nil, nil, &out)
	return out.Lists, err
}

func (c *client) tasks(ctx context.Context, teamID string, userID int64, page int) (taskPage, error) {
	if err := validID(teamID); err != nil {
		return taskPage{}, err
	}
	if userID <= 0 || page < 0 {
		return taskPage{}, errors.New("invalid user or page")
	}
	q := url.Values{"assignees[]": {strconv.FormatInt(userID, 10)}, "page": {strconv.Itoa(page)}, "order_by": {"updated"}, "reverse": {"true"}, "subtasks": {"true"}}
	var out taskPage
	err := c.do(ctx, http.MethodGet, "/team/"+url.PathEscape(teamID)+"/task", q, nil, &out)
	return out, err
}

func (c *client) task(ctx context.Context, id string) (task, error) {
	if err := validID(id); err != nil {
		return task{}, err
	}
	var out task
	err := c.do(ctx, http.MethodGet, "/task/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

func (c *client) list(ctx context.Context, id string) (taskList, error) {
	if err := validID(id); err != nil {
		return taskList{}, err
	}
	var out taskList
	err := c.do(ctx, http.MethodGet, "/list/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

func (c *client) createTask(ctx context.Context, listID string, userID int64, name, description string) (task, error) {
	if err := validID(listID); err != nil {
		return task{}, err
	}
	var out task
	payload := createTaskPayload{Name: name, Description: description, Assignees: []int64{userID}}
	err := c.do(ctx, http.MethodPost, "/list/"+url.PathEscape(listID)+"/task", nil, payload, &out)
	return out, err
}

func (c *client) updateStatus(ctx context.Context, taskID, status string) (task, error) {
	if err := validID(taskID); err != nil {
		return task{}, err
	}
	var out task
	err := c.do(ctx, http.MethodPut, "/task/"+url.PathEscape(taskID), nil, map[string]string{"status": status}, &out)
	return out, err
}

func safeTaskLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() != "app.clickup.com" || u.User != nil {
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
