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

var (
	errToken       = errors.New("Kimai rejected the API token; replace it in extension settings")
	errUnavailable = errors.New("Kimai could not be reached; try again later")
	errNotFound    = errors.New("Kimai could not find that timesheet")
	errRateLimited = errors.New("Kimai rate limit reached; try again later")
	errEmptyJSON   = errors.New("Kimai returned an empty response")
)

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base != "" && !strings.HasSuffix(base, "/api") {
		base += "/api"
	}
	return &client{base: base, token: strings.TrimSpace(token), http: &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// validToken allows an empty token (unconfigured) and otherwise rejects invalid
// UTF-8, internal whitespace, control characters and BiDi formatting marks.
func validToken(token string) error {
	if token == "" {
		return nil
	}
	if len(token) > 256 || !utf8.ValidString(token) || hasUnsafeRune(token) {
		return errors.New("Kimai API token contains unsupported characters")
	}
	return nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !utf8.ValidString(trimmed) {
		return "", errors.New("Kimai instance URL must be a clean absolute address")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("Kimai instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return "", errors.New("Kimai instance URL contains unsupported characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("Kimai instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return "", errors.New("Kimai instance URL has an invalid port")
		}
	}
	host := strings.ToLower(u.Hostname())
	loopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", errors.New("Kimai requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// transportError preserves context cancellation as the returned chain so
// callers can skip recording it; other transport failures keep the redacted
// underlying detail.
func transportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), token))
}

// do performs a request. acceptEmpty marks write acknowledgements that may
// return an empty body or 204. JSON reads pass false and fail closed on an
// empty, whitespace or literal-null body.
func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any, acceptEmpty bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.token == "" {
		return errors.New("Kimai API token is not configured")
	}
	if err := ctx.Err(); err != nil {
		return transportError(ctx, err, c.token)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") {
		return errors.New("invalid Kimai request path")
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
		return transportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	} else {
		httpClient = ext.CloneNoRedirectClient(httpClient)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		// CheckRedirect failures can return both a response and an error; close
		// its body so the connection is not leaked.
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return transportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		return transportError(ctx, err, c.token)
	}
	if len(data) > 4<<20 {
		return errors.New("Kimai returned an oversized response")
	}
	trimmed := bytes.TrimSpace(data)
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			if acceptEmpty {
				return nil
			}
			return errEmptyJSON
		}
		if err := json.Unmarshal(data, out); err != nil {
			return errors.New("Kimai returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if acceptEmpty || out == nil {
			return nil
		}
		return errEmptyJSON
	case http.StatusUnauthorized, http.StatusForbidden:
		return errToken
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errors.New("Kimai rejected the operation; check timestamps, fields and permissions")
	default:
		return fmt.Errorf("Kimai returned HTTP %d", res.StatusCode)
	}
}

func (c *client) timesheets(ctx context.Context, view string, page int) ([]timesheet, error) {
	if page < 1 || page > 100000 {
		return nil, errors.New("invalid page number")
	}
	path := "/timesheets"
	q := url.Values{"size": {"30"}, "full": {"true"}, "orderBy": {"begin"}, "order": {"DESC"}}
	switch view {
	case "recent":
		path = "/timesheets/recent"
		q.Set("size", "30")
	case "active":
		path = "/timesheets/active"
	case "timesheets":
		q.Set("page", strconv.Itoa(page))
	default:
		return nil, errors.New("invalid timesheet view")
	}
	var out []timesheet
	err := c.do(ctx, http.MethodGet, path, q, nil, &out, false)
	return out, err
}

func (c *client) projects(ctx context.Context) ([]namedResource, error) {
	var out []namedResource
	err := c.do(ctx, http.MethodGet, "/projects", url.Values{"visible": {"1"}, "ignoreDates": {"1"}}, nil, &out, false)
	return out, err
}

func (c *client) activities(ctx context.Context, projectID int64) ([]namedResource, error) {
	if projectID <= 0 {
		return nil, errors.New("project ID must be positive")
	}
	var out []namedResource
	err := c.do(ctx, http.MethodGet, "/activities", url.Values{"visible": {"1"}, "project": {strconv.FormatInt(projectID, 10)}}, nil, &out, false)
	return out, err
}

// localTimes writes RFC 3339 timestamps (end may be empty) as Kimai takes the begin and end of a timesheet: the HTML5
// local date and time (2006-01-02T15:04:05, no offset) in the timezone of the Kimai user, which GET /users/me gives.
func (c *client) localTimes(ctx context.Context, begin, end string) (string, string, error) {
	var me struct {
		Timezone string `json:"timezone"`
	}
	if err := c.do(ctx, http.MethodGet, "/users/me", nil, nil, &me, false); err != nil {
		return "", "", err
	}
	if me.Timezone == "" {
		return "", "", errors.New("Kimai did not return the timezone of the current user")
	}
	loc, err := time.LoadLocation(me.Timezone)
	if err != nil {
		return "", "", errors.New("Kimai returned a timezone that is not known here: " + me.Timezone)
	}
	local := func(stamp string) (string, error) {
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			return "", errors.New("time must be an RFC3339 timestamp with a timezone")
		}
		return at.In(loc).Format("2006-01-02T15:04:05"), nil
	}
	beginLocal, err := local(begin)
	if err != nil {
		return "", "", err
	}
	if end == "" {
		return beginLocal, "", nil
	}
	endLocal, err := local(end)
	return beginLocal, endLocal, err
}

// createTimesheet creates an entry; begin and end come from localTimes.
func (c *client) createTimesheet(ctx context.Context, projectID, activityID int64, begin, end, description string) (timesheet, error) {
	if projectID <= 0 || activityID <= 0 {
		return timesheet{}, errors.New("discovered project and activity IDs are required")
	}
	body := map[string]any{"project": projectID, "activity": activityID, "begin": begin, "description": description}
	if end != "" {
		body["end"] = end
	}
	var out timesheet
	err := c.do(ctx, http.MethodPost, "/timesheets", url.Values{"full": {"true"}}, body, &out, true)
	if err != nil {
		return timesheet{}, err
	}
	// An empty or 204 acknowledgement decodes to ID 0 and is a valid write.
	// A negative id is an invalid response and must not be reported as success.
	if out.ID < 0 {
		return timesheet{}, errors.New("Kimai returned an invalid timesheet ID")
	}
	return out, nil
}

func (c *client) stopTimesheet(ctx context.Context, id int64) (timesheet, error) {
	if id <= 0 {
		return timesheet{}, errors.New("timesheet ID must be positive")
	}
	var out timesheet
	err := c.do(ctx, http.MethodPatch, "/timesheets/"+strconv.FormatInt(id, 10)+"/stop", nil, nil, &out, true)
	return out, err
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
