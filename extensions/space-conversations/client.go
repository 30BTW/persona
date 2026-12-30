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
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Track is the core's stable, headless space record. The extension never
// duplicates it in a private data file.
type Track struct {
	Slug              string   `json:"slug"`
	Kind              string   `json:"kind"`
	Title             string   `json:"title"`
	Icon              string   `json:"icon"`
	Description       string   `json:"description"`
	DefaultCategories []string `json:"default_categories"`
	Template          string   `json:"template,omitempty"`
	Archived          bool     `json:"archived"`
	Builtin           bool     `json:"builtin"`
	Revision          int64    `json:"revision"`
	Config            struct {
		Domain            string   `json:"domain,omitempty"`
		Projects          []string `json:"projects,omitempty"`
		SpacePrivacy      bool     `json:"space_privacy,omitempty"`
		Template          string   `json:"template,omitempty"`
		UserInstructions  string   `json:"user_instructions,omitempty"`
		Context           string   `json:"context,omitempty"`
		DefaultCategories []string `json:"default_categories,omitempty"`
		TagFocus          []string `json:"tag_focus,omitempty"`
		Assembly          string   `json:"assembly,omitempty"`
		Sidebar           struct {
			Group string `json:"group"`
			Icon  string `json:"icon"`
		} `json:"sidebar"`
		Dispatch json.RawMessage `json:"dispatch,omitempty"`
		Usage    json.RawMessage `json:"usage,omitempty"`
	} `json:"config"`
}

type Conversation struct {
	SessionID string `json:"session_id"`
	MachineID string `json:"machine_id"`
	Title     string `json:"title"`
	LastText  string `json:"last_text"`
	UpdatedAt string `json:"updated_at"`
	Space     string `json:"space"`
}

type SpaceMD struct {
	Revision    int64  `json:"revision,omitempty"`
	Provisional bool   `json:"provisional,omitempty"`
	Content     string `json:"content"`
	Digest      string `json:"digest"`
	State       string `json:"state"`
}

// TrackLaunchers is GET /api/v1/assistant/tracks/launchers's answer.
type TrackLaunchers struct {
	Default     TrackLauncherDefault       `json:"default"`
	Launchers   []TrackLauncher            `json:"launchers"`
	Unavailable []TrackUnavailableLauncher `json:"unavailable,omitempty"`
}

type TrackLauncherDefault struct {
	Launcher string `json:"launcher,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

type TrackLauncher struct {
	Name         string   `json:"name"`
	DisplayName  string   `json:"display_name,omitempty"`
	Agent        string   `json:"agent,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	Models       []string `json:"models,omitempty"`
}

type TrackUnavailableLauncher struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Agent       string `json:"agent,omitempty"`
	AuthStatus  string `json:"auth_status,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// StartOptions holds optional launcher, model and effort overrides for a new space conversation.
type StartOptions struct {
	Launcher string
	Model    string
	Effort   string
}

// HTTPError is a hub answer outside 2xx, with its status and refused scope kept so callers can tell an older hub apart.
type HTTPError struct {
	Status  int
	Message string
	// Scope is the permission a 403 names as missing; empty when the hub refused a route it does not know.
	Scope string
}

func (e *HTTPError) Error() string {
	if e.Status >= http.StatusInternalServerError || e.Message == "" {
		if text := http.StatusText(e.Status); text != "" {
			return fmt.Sprintf("Hub 返回 HTTP %d：%s", e.Status, text)
		}
		return fmt.Sprintf("Hub 返回 HTTP %d", e.Status)
	}
	return fmt.Sprintf("Hub 返回 HTTP %d：%s", e.Status, e.Message)
}

// notASpace reports the Hub's 404 from /tracks/{slug}/conversations when a track is hidden from
// extensions, archived, deleted, or not a space (as opposed to an older Hub without the route).
func notASpace(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusNotFound && strings.Contains(he.Message, "is not a space")
}

// spaceAccessDenied reports a Hub refusal indicating the space is inaccessible to this extension
// (hidden/deleted/archived 404 or explicit scope-refused 403).
func spaceAccessDenied(err error) bool {
	if notASpace(err) {
		return true
	}
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusForbidden && he.Scope != ""
}

// spaceMDGone reports a Hub refusal on /tracks/{slug}/space-md (404 missing/hidden/archived or 403 denied).
func spaceMDGone(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status == http.StatusForbidden)
}

// spaceMDConflict reports a Hub 409 conflict on /tracks/{slug}/space-md (stale base digest/revision or provisional doc).
func spaceMDConflict(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusConflict
}

// missingRoute reports whether err is a hub that does not have the route: the hub refuses an extension's call to a
// route it does not know with 403 and no scope, and an older assistant manager behind a newer hub answers 404 or 405.
func missingRoute(err error) bool {
	var he *HTTPError
	if !errors.As(err, &he) {
		return false
	}
	switch he.Status {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	case http.StatusForbidden:
		return he.Scope == ""
	}
	return false
}

type Client struct {
	base, token string
	http        *http.Client
}

func validateHubBaseURL(raw string) (string, bool) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return trimmed, true
}

func validateHubToken(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return trimmed, true
}

// hasValidJSONSurrogates rejects lone UTF-16 surrogate escapes (\uD800-\uDFFF)
// inside JSON string literals before encoding/json replaces them with U+FFFD.
// Escaped backslashes (e.g. \\ud800) are skipped so literal text is preserved.
func hasValidJSONSurrogates(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		if !inString {
			if raw[i] == '"' {
				inString = true
			}
			continue
		}
		if raw[i] == '"' {
			inString = false
			continue
		}
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return false
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		unit, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if unit < 0xd800 || unit > 0xdfff {
			continue
		}
		if unit >= 0xdc00 || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return !inString
}

func sanitizeHTTPErrorMessage(msg, token string) string {
	if token != "" && strings.Contains(msg, token) {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	var b strings.Builder
	b.Grow(len(msg))
	for _, r := range msg {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return clipRunes(strings.TrimSpace(b.String()), maxHTTPErrorMessageRunes)
}

func NewClient(base, token string) *Client {
	httpClient := &http.Client{
		Timeout: 30 * time.Second,
		// The Hub never legitimately redirects API calls. Following a 3xx could
		// forward the Bearer token to another listener on the same host, so hand
		// the redirect response back so call returns it as a non-2xx error.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	validBase, okBase := validateHubBaseURL(base)
	validToken, okToken := validateHubToken(token)
	if !okBase {
		validBase = ""
	}
	if !okToken {
		validToken = ""
	}
	return &Client{base: validBase, token: validToken, http: httpClient}
}

const (
	maxResponseBytes         = 2 << 20
	maxHTTPErrorMessageRunes = 512
)

type transportError struct {
	cause error
	msg   string
}

func (e *transportError) Error() string { return e.msg }
func (e *transportError) Unwrap() error { return e.cause }

func sanitizeTransportErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &transportError{cause: err, msg: "空间对话：连接 Hub 超时"}
	case errors.Is(err, context.Canceled):
		return &transportError{cause: err, msg: "空间对话：请求已取消"}
	default:
		return &transportError{cause: err, msg: "空间对话：无法连接 Hub"}
	}
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	if c == nil || c.http == nil {
		return errors.New("空间对话：Hub 尚未提供访问凭据")
	}
	base, okBase := validateHubBaseURL(c.base)
	token, okToken := validateHubToken(c.token)
	if !okBase || !okToken {
		return errors.New("空间对话：Hub 尚未提供访问凭据")
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return sanitizeTransportErr(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return sanitizeTransportErr(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return sanitizeTransportErr(err)
	}
	if len(raw) > maxResponseBytes {
		return errors.New("空间对话：Hub 返回数据过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Scope   string `json:"scope"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := ""
		if resp.StatusCode < http.StatusInternalServerError {
			msg = e.Error
			if msg == "" {
				msg = e.Message
			}
			msg = sanitizeHTTPErrorMessage(msg, token)
		}
		return &HTTPError{Status: resp.StatusCode, Message: msg, Scope: strings.TrimSpace(e.Scope)}
	}
	if out != nil && len(raw) > 0 {
		if !utf8.Valid(raw) || !hasValidJSONSurrogates(raw) {
			return errors.New("空间对话：Hub 返回了无效数据")
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("空间对话：Hub 返回了无效数据")
		}
	}
	return nil
}

func (c *Client) Tracks(ctx context.Context) ([]Track, error) {
	var out struct {
		Tracks []Track `json:"tracks"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/assistant/tracks", nil, &out); err != nil {
		return nil, err
	}
	return out.Tracks, nil
}

func filterSpaceConversations(slug string, list []Conversation) ([]Conversation, bool) {
	if len(list) == 0 {
		return list, false
	}
	slug = strings.TrimSpace(slug)
	out := make([]Conversation, 0, len(list))
	dropped := false
	for _, conv := range list {
		s := strings.TrimSpace(conv.Space)
		if s != "" && s != slug {
			dropped = true
			continue
		}
		out = append(out, conv)
	}
	return out, dropped
}

func (c *Client) Conversations(ctx context.Context, slug string) (string, []Conversation, error) {
	var out struct {
		MachineID     string         `json:"machine_id"`
		Conversations []Conversation `json:"conversations"`
	}
	err := c.call(ctx, http.MethodGet, "/api/v1/assistant?space="+url.QueryEscape(slug), nil, &out)
	filtered, _ := filterSpaceConversations(slug, out.Conversations)
	return out.MachineID, filtered, err
}

func scopedConversationsPath(slug string, limit int) string {
	path := "/api/v1/assistant/tracks/" + url.PathEscape(slug) + "/conversations"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	return path
}

// SpaceConversations lists a space's open conversations, newest first, with how many it has before limit. A hub
// without the scoped route (missingRoute) is asked through the older assistant listing, whose length is the total.
func (c *Client) SpaceConversations(ctx context.Context, slug string, limit int) (string, int, []Conversation, error) {
	var out struct {
		MachineID     string         `json:"machine_id"`
		Total         int            `json:"total"`
		Conversations []Conversation `json:"conversations"`
	}
	err := c.call(ctx, http.MethodGet, scopedConversationsPath(slug, limit), nil, &out)
	if !notASpace(err) && missingRoute(err) {
		machine, list, err := c.Conversations(ctx, slug)
		if err != nil {
			return "", 0, nil, err
		}
		sortNewestFirst(list)
		total := len(list)
		if limit > 0 && len(list) > limit {
			list = list[:limit]
		}
		return machine, total, list, nil
	}
	if err != nil {
		return "", 0, nil, err
	}
	filtered, dropped := filterSpaceConversations(slug, out.Conversations)
	sortNewestFirst(filtered)
	total := max(out.Total, len(filtered))
	if dropped {
		total = len(filtered)
	}
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return out.MachineID, total, filtered, nil
}

// Updated is when the conversation last changed; the zero time when the hub did not say or wrote it otherwise.
func (c Conversation) Updated() time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(c.UpdatedAt))
	if err != nil {
		return time.Time{}
	}
	return t
}

// sortNewestFirst orders conversations by updated_at, newest first; those without a time keep their order, last.
func sortNewestFirst(list []Conversation) {
	sort.SliceStable(list, func(i, j int) bool { return list[i].Updated().After(list[j].Updated()) })
}

func (c *Client) SpaceMD(ctx context.Context, slug string) (SpaceMD, error) {
	var out SpaceMD
	err := c.call(ctx, http.MethodGet, "/api/v1/assistant/tracks/"+url.PathEscape(slug)+"/space-md", nil, &out)
	return out, err
}

func (c *Client) PutSpaceMD(ctx context.Context, slug, content, digest string) (SpaceMD, error) {
	return c.PutSpaceMDWithRevision(ctx, slug, content, digest, 0)
}

// PutSpaceMDWithRevision writes SPACE.md with optimistic concurrency fencing. BaseRevision is sent only
// when positive (a revision read from the same Hub), preserving wire compatibility with older Hubs.
func (c *Client) PutSpaceMDWithRevision(ctx context.Context, slug, content, digest string, baseRevision int64) (SpaceMD, error) {
	var out SpaceMD
	body := map[string]any{"content": content, "base_digest": digest}
	if baseRevision > 0 {
		body["base_revision"] = baseRevision
	}
	err := c.call(ctx, http.MethodPut, "/api/v1/assistant/tracks/"+url.PathEscape(slug)+"/space-md", body, &out)
	return out, err
}

func (c *Client) Create(ctx context.Context, title, slug, description string, categories []string) (Track, error) {
	var out Track
	err := c.call(ctx, http.MethodPost, "/api/v1/assistant/tracks", map[string]any{
		"kind": "space", "slug": slug, "title": title, "description": description, "default_categories": categories,
	}, &out)
	return out, err
}

func (c *Client) Archive(ctx context.Context, track Track, archived bool) error {
	return c.call(ctx, http.MethodPut, "/api/v1/assistant/tracks/"+url.PathEscape(track.Slug), map[string]any{"revision": track.Revision, "archived": archived}, nil)
}

// TrackLaunchers reads the healthy assistant launchers available for starting a space conversation.
// Passing the space slug lets the Hub apply per-space external-adapter policy; older hubs ignore the query.
// Older hubs that do not have the route answer 403/404/405; callers treat that as no choices.
func (c *Client) TrackLaunchers(ctx context.Context, slug string) (TrackLaunchers, error) {
	var out TrackLaunchers
	path := "/api/v1/assistant/tracks/launchers"
	if s := strings.TrimSpace(slug); s != "" {
		path += "?space=" + url.QueryEscape(s)
	}
	err := c.call(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) Start(ctx context.Context, slug, prompt string, opts StartOptions) (string, string, error) {
	var out struct {
		Session Conversation `json:"session"`
	}
	body := map[string]any{"space": slug, "prompt": prompt}
	if v := strings.TrimSpace(opts.Launcher); v != "" {
		body["launcher"] = v
	}
	if v := strings.TrimSpace(opts.Model); v != "" {
		body["model"] = v
	}
	if v := strings.TrimSpace(opts.Effort); v != "" {
		body["effort"] = v
	}
	err := c.call(ctx, http.MethodPost, "/api/v1/assistant/conversations?space="+url.QueryEscape(slug), body, &out)
	return out.Session.MachineID, out.Session.SessionID, err
}
