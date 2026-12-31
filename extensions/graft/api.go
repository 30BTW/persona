package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	errToken         = errors.New("Graft rejected the access token; replace it in extension settings")
	errReadOnly      = errors.New("this Graft repository is in shadow_read_only mode; write actions are disabled")
	errForbidden     = errors.New("Graft denied permission for this operation")
	errUnavailable   = errors.New("Graft could not be reached; try again later")
	errNotFound      = errors.New("Graft could not find that pull request or repository")
	errRateLimited   = errors.New("Graft rate limit reached; try again later")
	errRejected      = errors.New("Graft rejected the operation; check the fields and permissions")
	errLocalInput    = errors.New("invalid Graft input")
	errNotConfigured = errors.New("Graft access token is not configured")

	authHeaderSecretRe = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization)\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\r\n;)\]]+)`)
	bearerSecretRe     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s"'` + "`" + `,;)\]]+`)
	pctEscapeRe        = regexp.MustCompile(`%[0-9A-F]{2}`)
)

const userAgent = "persona-extension-graft/0.1"

func validToken(token string) bool {
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func scrubURLUserinfo(text string) string {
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
		end := strings.IndexAny(rest, "/?# \t\r\n\"<>")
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

func lowerPercentHex(s string) string {
	return pctEscapeRe.ReplaceAllStringFunc(s, strings.ToLower)
}

func appendSecretVariants(dst []string, raw string) []string {
	if raw == "" {
		return dst
	}
	dst = append(dst, raw)
	if qe := url.QueryEscape(raw); qe != "" && qe != raw {
		dst = append(dst, qe)
		if lq := lowerPercentHex(qe); lq != qe {
			dst = append(dst, lq)
		}
	}
	if pe := url.PathEscape(raw); pe != "" && pe != raw {
		dst = append(dst, pe)
		if lp := lowerPercentHex(pe); lp != pe {
			dst = append(dst, lp)
		}
	}
	return dst
}

func ambientProxySecrets() []string {
	var secrets []string
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.User == nil {
			continue
		}
		if full := u.User.String(); full != "" {
			secrets = append(secrets, full)
		}
		if pw, ok := u.User.Password(); ok && pw != "" {
			secrets = appendSecretVariants(secrets, pw)
		}
		if user := u.User.Username(); user != "" {
			secrets = append(secrets, user+":")
			if qe := url.QueryEscape(user); qe != "" && qe != user {
				secrets = append(secrets, qe+":")
			}
			if pe := url.PathEscape(user); pe != "" && pe != user {
				secrets = append(secrets, pe+":")
			}
		}
	}
	return secrets
}

func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	text = scrubURLUserinfo(text)
	var targets []string
	if token != "" {
		targets = appendSecretVariants(targets, token)
	}
	targets = append(targets, ambientProxySecrets()...)
	if len(targets) > 0 {
		slices.SortFunc(targets, func(a, b string) int {
			if d := cmp.Compare(len(b), len(a)); d != 0 {
				return d
			}
			return cmp.Compare(a, b)
		})
		targets = slices.Compact(targets)
		for _, target := range targets {
			if target != "" {
				text = strings.ReplaceAll(text, target, "[redacted]")
			}
		}
	}
	text = authHeaderSecretRe.ReplaceAllString(text, "${1}: [redacted]")
	text = bearerSecretRe.ReplaceAllString(text, "${1} [redacted]")
	return strings.Join(strings.Fields(text), " ")
}

func trimJSONSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\n' || b[start] == '\r') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\n' || b[end-1] == '\r') {
		end--
	}
	return b[start:end]
}

func decodeSingleJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, clipText(redactSecrets(err.Error(), token), 300))
}

type client struct {
	base, token string
	http        *http.Client
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(token),
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if c.token == "" {
		return errNotConfigured
	}
	if !validToken(c.token) {
		return errToken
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
		return sanitizeTransportError(ctx, err, c.token)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return sanitizeTransportError(ctx, err, c.token)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	if err != nil {
		return sanitizeTransportError(ctx, err, c.token)
	}
	if len(data) > 4<<20 {
		return errors.New("Graft returned an oversized response")
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil {
			return nil
		}
		trimmed := trimJSONSpace(data)
		if len(trimmed) == 0 {
			return errors.New("Graft returned an empty response")
		}
		switch out.(type) {
		case *json.RawMessage:
		case *[]comment:
			if trimmed[0] != '[' && !bytes.Equal(trimmed, []byte("null")) {
				return errors.New("Graft returned invalid JSON")
			}
		default:
			if trimmed[0] != '{' {
				return errors.New("Graft returned invalid JSON")
			}
		}
		if err := decodeSingleJSON(data, out); err != nil {
			return errors.New("Graft returned invalid JSON")
		}
		return nil
	case http.StatusNoContent:
		if out != nil {
			return errors.New("Graft returned an empty response")
		}
		return nil
	case http.StatusUnauthorized:
		return errToken
	case http.StatusForbidden:
		if strings.Contains(strings.ToLower(string(data)), "shadow_read_only") {
			return errReadOnly
		}
		return errForbidden
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		return errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return errRejected
	default:
		return fmt.Errorf("Graft returned HTTP %d", res.StatusCode)
	}
}

func validRepo(owner, repo string) error {
	for _, value := range []string{owner, repo} {
		if len(value) == 0 || len(value) > 128 || !utf8.ValidString(value) || value == "." || value == ".." ||
			strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n/?#\\") {
			return fmt.Errorf("%w: owner and repository must be single path segments", errLocalInput)
		}
		for _, r := range value {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: owner and repository must be single path segments", errLocalInput)
			}
		}
	}
	return nil
}

func personaRepoPath(owner, repo string) string {
	return "/api/v1/persona/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func repoPath(owner, repo string) string {
	return "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func (c *client) pullRequests(ctx context.Context, owner, repo, state string) ([]pullRequest, error) {
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	if state == "" {
		state = "open"
	}
	switch state {
	case "open", "closed", "merged", "all":
	default:
		return nil, fmt.Errorf("%w: state must be open, closed, merged, or all", errLocalInput)
	}
	q := url.Values{"state": {state}}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls", q, nil, &raw); err != nil {
		return nil, err
	}
	trimmed := trimJSONSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []pullRequest
		if err := decodeSingleJSON(raw, &list); err != nil {
			return nil, errors.New("Graft returned invalid pull request list JSON")
		}
		return list, nil
	}
	if trimmed[0] == '{' {
		var obj map[string]json.RawMessage
		if err := decodeSingleJSON(raw, &obj); err != nil {
			return nil, errors.New("Graft returned invalid pull request list JSON")
		}
		pullsRaw, ok := obj["pulls"]
		if !ok {
			return nil, errors.New("Graft returned invalid pull request list JSON")
		}
		pullsTrimmed := trimJSONSpace(pullsRaw)
		if len(pullsTrimmed) == 0 || bytes.Equal(pullsTrimmed, []byte("null")) {
			return nil, nil
		}
		if pullsTrimmed[0] != '[' {
			return nil, errors.New("Graft returned invalid pull request list JSON")
		}
		var list []pullRequest
		if err := decodeSingleJSON(pullsRaw, &list); err != nil {
			return nil, errors.New("Graft returned invalid pull request list JSON")
		}
		return list, nil
	}
	return nil, errors.New("Graft returned invalid pull request list JSON")
}

func (c *client) pullRequest(ctx context.Context, owner, repo string, id int64) (pullRequest, error) {
	var out pullRequest
	if id <= 0 {
		return out, fmt.Errorf("%w: pull request number must be positive", errLocalInput)
	}
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10), nil, nil, &out)
	return out, err
}

func (c *client) comments(ctx context.Context, owner, repo string, id int64) ([]comment, error) {
	if id <= 0 {
		return nil, fmt.Errorf("%w: pull request number must be positive", errLocalInput)
	}
	if err := validRepo(owner, repo); err != nil {
		return nil, err
	}
	var out []comment
	err := c.do(ctx, http.MethodGet, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10)+"/comments", nil, nil, &out)
	return out, err
}

func (c *client) comment(ctx context.Context, owner, repo string, id int64, body string) (comment, error) {
	if id <= 0 {
		return comment{}, fmt.Errorf("%w: pull request number must be positive", errLocalInput)
	}
	if err := validRepo(owner, repo); err != nil {
		return comment{}, err
	}
	var out comment
	err := c.do(ctx, http.MethodPost, personaRepoPath(owner, repo)+"/pulls/"+strconv.FormatInt(id, 10)+"/comments", nil, map[string]string{"body": body}, &out)
	return out, err
}

func (c *client) radar(ctx context.Context, owner, repo string) (radarReport, error) {
	var out radarReport
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/radar", nil, nil, &out)
	return out, err
}

func (c *client) train(ctx context.Context, owner, repo string) (trainReport, error) {
	var out trainReport
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/train", nil, nil, &out)
	return out, err
}

func (c *client) shadowReport(ctx context.Context, owner, repo string) (shadowReport, error) {
	var out shadowReport
	if err := validRepo(owner, repo); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, repoPath(owner, repo)+"/shadow/report", nil, nil, &out)
	return out, err
}

func safePRLink(raw string) string {
	if raw == "" || strings.TrimSpace(raw) != raw || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
	}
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

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}
