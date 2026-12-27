package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxDAVResponseBytes  = 1 << 20
	maxQueryChars        = 100
	maxUsernameBytes     = 128
	maxPasswordBytes     = 4096
	maxSearchToolResults = 50
	// maxTextFileBytes bounds a text note both by the server-declared size and by the bytes actually read.
	maxTextFileBytes = 100000
)

var (
	errToken             = errors.New("Nextcloud rejected the username or app password; replace them in extension settings")
	errUnavailable       = errors.New("Nextcloud could not be reached; try again later")
	errNotFound          = errors.New("Nextcloud could not find that file")
	errRateLimited       = errors.New("Nextcloud rate limit reached; try again later")
	errServer            = errors.New("Nextcloud returned an unexpected response")
	errOversizedResponse = errors.New("Nextcloud returned an oversized response")

	basicSecretRe    = regexp.MustCompile(`(?i)\bBasic\s+\S+`)
	bearerSecretRe   = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	urlCredentialsRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@"']+(@)`)
)

type client struct {
	base, username, password, locale string
	http                             *http.Client
}

func newClient(base, username, password string) *client {
	return &client{
		base:     strings.TrimRight(strings.TrimSpace(base), "/"),
		username: username,
		password: password,
		http:     ext.NewSafeHTTPClient(20 * time.Second),
	}
}

func validPassword(password string) bool {
	if password == "" || len(password) > maxPasswordBytes || !utf8.ValidString(password) {
		return false
	}
	if password != strings.TrimSpace(password) {
		return false
	}
	for _, r := range password {
		if hasUnsafeInlineChar(r) {
			return false
		}
	}
	return true
}

func redactSecrets(text, username, password string) string {
	if password != "" {
		text = strings.ReplaceAll(text, password, "[REDACTED]")
		if username != "" {
			encoded := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
			text = strings.ReplaceAll(text, encoded, "[REDACTED]")
		}
	}
	text = basicSecretRe.ReplaceAllString(text, "Basic [REDACTED]")
	text = bearerSecretRe.ReplaceAllString(text, "Bearer [REDACTED]")
	text = urlCredentialsRe.ReplaceAllString(text, "${1}[REDACTED]${2}")
	return sanitizeSingleLine(text)
}

func sanitizeTransportError(ctx context.Context, err error, username, password string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), username, password))
}

func (c *client) do(ctx context.Context, method, path, contentType string, body io.Reader, maxBytes int64, out any) (http.Header, error) {
	return c.send(ctx, method, path, contentType, body, maxBytes, out, false)
}

func (c *client) send(ctx context.Context, method, path, contentType string, body io.Reader, maxBytes int64, out any, listChildren bool) (http.Header, error) {
	if c == nil || c.base == "" || c.username == "" || c.password == "" {
		return nil, errors.New("Nextcloud instance URL, username and app password are required")
	}
	if !validUsername(c.username) || !validPassword(c.password) {
		return nil, errToken
	}
	if ctx == nil {
		ctx = context.Background()
	}
	httpClient := c.http
	if httpClient == nil {
		httpClient = ext.NewSafeHTTPClient(20 * time.Second)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, sanitizeTransportError(ctx, err, c.username, c.password)
	}
	req.SetBasicAuth(c.username, c.password)
	req.Header.Set("Accept", "application/xml, text/plain, text/markdown, text/plain; charset=utf-8")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == "PROPFIND" {
		if listChildren {
			req.Header.Set("Depth", "1")
		} else {
			req.Header.Set("Depth", "0")
		}
	}
	if method == http.MethodPut {
		req.Header.Set("If-None-Match", "*")
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, sanitizeTransportError(ctx, err, c.username, c.password)
	}
	defer res.Body.Close()
	if maxBytes <= 0 {
		maxBytes = maxDAVResponseBytes
	}
	data, err := ext.ReadBounded(res.Body, maxBytes)
	if errors.Is(err, ext.ErrResponseTooLarge) {
		return nil, errOversizedResponse
	}
	if err != nil {
		return nil, sanitizeTransportError(ctx, err, c.username, c.password)
	}
	switch {
	case res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated || res.StatusCode == http.StatusMultiStatus || res.StatusCode == http.StatusNoContent:
		if listChildren && res.StatusCode != http.StatusMultiStatus {
			return nil, errFolderListing
		}
		if out != nil {
			switch target := out.(type) {
			case *multistatus:
				parsed, err := decodeMultistatus(data)
				if err != nil {
					return nil, fmt.Errorf("%w: %v", errServer, err)
				}
				*target = parsed
			case *[]byte:
				*target = data
			default:
				return nil, errors.New("unsupported Nextcloud response target")
			}
		}
		return res.Header, nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return nil, fmt.Errorf("%w: Nextcloud unexpectedly redirected the request (HTTP %d)", errServer, res.StatusCode)
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return nil, errToken
	case res.StatusCode == http.StatusNotFound:
		return nil, errNotFound
	case res.StatusCode == http.StatusPreconditionFailed || res.StatusCode == http.StatusConflict:
		return nil, errors.New("a file already exists at this path; choose a new note name")
	case res.StatusCode == http.StatusTooManyRequests:
		return nil, errRateLimited
	case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity:
		return nil, errors.New("Nextcloud rejected the operation; check the path, file type and permissions")
	default:
		return nil, fmt.Errorf("%w: Nextcloud returned HTTP %d", errServer, res.StatusCode)
	}
}

// webroot is the decoded path of the instance address, empty when Nextcloud answers at the host root.
func (c *client) webroot() string {
	u, err := url.Parse(c.base)
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

// validUsername checks the account name before it is used as a WebDAV path segment or Basic Auth user ID.
// It rejects path traversal ("." and ".."), colon (RFC 7617 Basic Auth separator), separators that change
// URL path/query/fragment structure, encoded traversal, control characters, BiDi overrides, and invalid UTF-8.
// Ordinary names such as alice.smith or user@example.com pass.
func validUsername(username string) bool {
	if username == "" || len(username) > maxUsernameBytes || !utf8.ValidString(username) {
		return false
	}
	if username == "." || username == ".." {
		return false
	}
	if username != strings.TrimSpace(username) {
		return false
	}
	for _, r := range username {
		if hasUnsafeInlineChar(r) {
			return false
		}
	}
	if strings.ContainsAny(username, `:/\?#%`) {
		return false
	}
	// Percent signs are rejected above; these explicit sequences keep the intent clear and stay
	// defense-in-depth if the separator rule is ever relaxed.
	lower := strings.ToLower(username)
	if strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return false
	}
	return true
}

func validQuery(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("filename search must be valid UTF-8")
	}
	for _, r := range raw {
		if r == '%' || hasUnsafeInlineChar(r) {
			return "", errors.New("filename search must be at most 100 characters without wildcards")
		}
	}
	query := strings.TrimSpace(raw)
	if query == "" || len([]rune(query)) > maxQueryChars {
		return "", errors.New("filename search must be at most 100 characters without wildcards")
	}
	return query, nil
}

func hasRawHrefSmuggling(rawHref string) bool {
	if rawHref == "" || strings.ContainsAny(rawHref, `?#\`) {
		return true
	}
	lower := strings.ToLower(rawHref)
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00")
}

func (c *client) search(ctx context.Context, username, query string) ([]fileEntry, error) {
	if !validUsername(username) {
		return nil, errors.New("invalid Nextcloud username")
	}
	cleanQuery, err := validQuery(query)
	if err != nil {
		return nil, err
	}
	scope := "/files/" + url.PathEscape(username)
	body := searchXML(scope, cleanQuery)
	var out multistatus
	_, err = c.do(ctx, "SEARCH", "/remote.php/dav/", "text/xml; charset=utf-8", bytes.NewReader(body), maxDAVResponseBytes, &out)
	if err != nil {
		return nil, err
	}
	prefix := "/remote.php/dav/files/" + username + "/"
	webroot := c.webroot()
	var files []fileEntry
	for _, item := range out.Responses {
		if item.IsCollection || hasRawHrefSmuggling(item.Href) {
			continue
		}
		// WebDAV hrefs are percent-encoded; keep the decoded path so it can be passed back to file().
		href, err := url.PathUnescape(item.Href)
		if err != nil {
			continue
		}
		// An instance installed in a subfolder writes its web root in front of every href. Strip it only
		// on a segment boundary so "/nc" never rewrites an unrelated "/nc2/..." href, and reject hrefs
		// outside the configured web root.
		if webroot != "" {
			if !strings.HasPrefix(href, webroot+"/") {
				continue
			}
			href = strings.TrimPrefix(href, webroot)
		}
		if !strings.HasPrefix(href, prefix) {
			continue
		}
		if validRemotePath(strings.TrimPrefix(href, prefix)) {
			item.Href = href
			files = append(files, item)
		}
	}
	return files, nil
}

func (c *client) file(ctx context.Context, username, remotePath string) (fileEntry, []byte, error) {
	if !validUsername(username) || !validRemotePath(remotePath) {
		return fileEntry{}, nil, errors.New("invalid Nextcloud file path")
	}
	userSegment := url.PathEscape(username)
	escaped := escapePath(remotePath)
	var metadata multistatus
	propfind := `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><d:displayname/><d:getcontenttype/><d:getcontentlength/><d:getlastmodified/><d:getetag/><oc:fileid/><d:resourcetype/></d:prop></d:propfind>`
	if _, err := c.do(ctx, "PROPFIND", "/remote.php/dav/files/"+userSegment+"/"+escaped, "application/xml; charset=utf-8", strings.NewReader(propfind), maxDAVResponseBytes, &metadata); err != nil {
		return fileEntry{}, nil, err
	}
	if len(metadata.Responses) == 0 || metadata.Responses[0].IsCollection {
		return fileEntry{}, nil, errors.New("Nextcloud did not return the requested file")
	}
	item := metadata.Responses[0]
	if item.ContentLength < 0 || item.ContentLength > maxTextFileBytes {
		return item, nil, errors.New("text file is too large to read in Persona; open it in Nextcloud instead")
	}
	if !isTextType(item.ContentType) {
		return item, nil, errors.New("only plain text and Markdown files can be read in Persona")
	}
	var text []byte
	hdr, err := c.do(ctx, http.MethodGet, "/remote.php/dav/files/"+userSegment+"/"+escaped, "", nil, maxTextFileBytes, &text)
	if errors.Is(err, errOversizedResponse) {
		return item, nil, errors.New("text file is too large to read in Persona; open it in Nextcloud instead")
	}
	if err != nil {
		return item, nil, err
	}
	if ct := hdr.Get("Content-Type"); ct != "" && !isTextType(ct) {
		return item, nil, errors.New("only plain text and Markdown files can be read in Persona")
	}
	// ContentLength is only server-declared metadata; re-check the bytes actually received so an
	// omitted or forged small length cannot bypass the read limit.
	if len(text) > maxTextFileBytes {
		return item, nil, errors.New("text file is too large to read in Persona; open it in Nextcloud instead")
	}
	return item, text, nil
}

func (c *client) createNote(ctx context.Context, username, remotePath string, text []byte) error {
	if !validUsername(username) || !validRemotePath(remotePath) {
		return errors.New("invalid Nextcloud note path")
	}
	_, err := c.do(ctx, http.MethodPut, "/remote.php/dav/files/"+url.PathEscape(username)+"/"+escapePath(remotePath), "text/markdown; charset=utf-8", bytes.NewReader(text), maxDAVResponseBytes, nil)
	return err
}

func validRemotePath(remotePath string) bool {
	if remotePath == "" || len(remotePath) > 500 || !utf8.ValidString(remotePath) || strings.HasPrefix(remotePath, "/") || strings.ContainsAny(remotePath, `\?#`) {
		return false
	}
	for _, r := range remotePath {
		if hasUnsafeInlineChar(r) {
			return false
		}
	}
	lower := strings.ToLower(remotePath)
	if strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return false
	}
	for _, part := range strings.Split(remotePath, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

func escapePath(remotePath string) string {
	parts := strings.Split(remotePath, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func isTextType(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return contentType == "text/plain" || contentType == "text/markdown" || contentType == "text/x-markdown" || contentType == "application/json" || contentType == "text/csv"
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
