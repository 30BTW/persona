package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Feishu AppLink opens a tab in the desktop client's left navigation (Feishu 7.5+).
// The url parameter is percent-encoded the same way as JavaScript's encodeURIComponent.
const applink = "https://applink.feishu.cn/client/web_url/open?mode=appCenter&url="

var (
	errNoHubURL = errors.New("还没有 hub 的对外地址：在这个扩展的设置里填「hub 对外地址」")
	errBadPath  = errors.New("path 要是站内相对路径（以 / 开头、不是完整 URL、不含 ..）")
)

type badBaseURLError struct {
	raw string
}

func (e *badBaseURLError) Error() string {
	return fmt.Sprintf("「%s」不是 http(s) 地址", e.raw)
}

// isUnsafeURLRune reports characters that are invisible, control, or reorder text: C0/C1 controls, DEL, line and
// paragraph separators, Unicode format characters (including BiDi controls), and variation selectors.
func isUnsafeURLRune(r rune) bool {
	return r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == 0x2028 || r == 0x2029 ||
		unicode.Is(unicode.Cf, r) || r == 0x034F || r >= 0x180B && r <= 0x180D || r == 0x180F ||
		r >= 0xFE00 && r <= 0xFE0F || r >= 0xE0100 && r <= 0xE01EF
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if isUnsafeURLRune(r) {
			return true
		}
	}
	return false
}

// sanitizeBreak splits tokens and strips characters that can hide or reorder text in an error message.
func sanitizeBreak(r rune) bool {
	return r <= 0x20 || unicode.IsSpace(r) || isUnsafeURLRune(r)
}

// compactView drops every rune sanitizeBreak marks as well as U+FFFD replacement runes (from invalid UTF-8),
// returning the remaining text and, for each byte of it, the start and end byte offsets of that byte's rune in s.
// Offsets keep redaction boundaries aligned with s even when whitespace, controls, BiDi, invisible format characters,
// or invalid UTF-8 bytes are inserted inside a scheme or delimiter.
func compactView(s string) (view string, starts, ends []int) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if sanitizeBreak(r) || r == utf8.RuneError {
			i += w
			continue
		}
		start, end := i, i+w
		b.WriteString(s[start:end])
		for k := 0; k < w; k++ {
			starts = append(starts, start)
			ends = append(ends, end)
		}
		i = end
	}
	return b.String(), starts, ends
}

// asciiLower lowercases ASCII letters only, preserving exact byte offsets with s.
func asciiLower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// firstQueryFrag returns the earliest query or fragment delimiter index in lowerView[from:] (as an offset into
// lowerView) and the visible marker ("?" or "#") to preserve in the redacted output, or (-1, "").
func firstQueryFrag(lowerView string, from int) (int, string) {
	sub := lowerView[from:]
	best := -1
	marker := ""
	consider := func(idx int, m string) {
		if idx >= 0 && (best < 0 || idx < best) {
			best = idx
			marker = m
		}
	}
	consider(strings.IndexByte(sub, '?'), "?")
	consider(strings.IndexByte(sub, '#'), "#")
	consider(strings.Index(sub, "%3f"), "?")
	consider(strings.Index(sub, "%23"), "#")
	if best < 0 {
		return -1, ""
	}
	return from + best, marker
}

func isSchemeStart(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func isSchemeChar(c byte) bool {
	return isSchemeStart(c) || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}

// schemePrefixLen is the length of a leading "scheme://" (any RFC 3986 scheme), or 0.
func schemePrefixLen(s string) int {
	if len(s) == 0 || !isSchemeStart(s[0]) {
		return 0
	}
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case isSchemeChar(c):
		case c == ':':
			if i+2 < len(s) && s[i+1] == '/' && s[i+2] == '/' {
				return i + 3
			}
			return 0
		default:
			return 0
		}
	}
	return 0
}

// redactSecrets removes credentials and query/fragment payloads from an invalid address before it is shown.
// Passwords may contain '@', '%40', '%2540', spaces, slashes, backslashes, '?' or '#'; splitting first, stopping at
// the first scheme delimiter, or redacting the query before the userinfo would leak parts of them. Delimiter and
// scheme scans run on the compact view, so break characters or invalid UTF-8 inserted inside them cannot hide a
// delimiter, and encoded query/fragment markers ('%3f', '%23') are handled alongside literal '?' and '#'.
func redactSecrets(s string) string {
	view, starts, ends := compactView(s)
	lower := asciiLower(view)
	q, qMark := firstQueryFrag(lower, 0)
	uEnd := 0
	if at := strings.LastIndexByte(lower, '@'); at >= 0 {
		uEnd = at + 1
	}
	if idx := strings.LastIndex(lower, "%40"); idx >= 0 && idx+3 > uEnd {
		uEnd = idx + 3
	}
	if idx := strings.LastIndex(lower, "%2540"); idx >= 0 && idx+5 > uEnd {
		uEnd = idx + 5
	}
	if uEnd > 0 {
		prefix := ""
		if n := schemePrefixLen(view); n > 0 && n <= uEnd {
			prefix = s[:ends[n-1]]
		}
		if q >= 0 && q < uEnd {
			return prefix + "[REDACTED]"
		}
		restStart := ends[uEnd-1]
		if rq, rMark := firstQueryFrag(lower, uEnd); rq >= 0 {
			return prefix + "[REDACTED]@" + s[restStart:starts[rq]] + rMark + "[REDACTED]"
		}
		return prefix + "[REDACTED]@" + s[restStart:]
	}
	if q >= 0 {
		return s[:starts[q]] + qMark + "[REDACTED]"
	}
	return s
}

func sanitizeBadBase(raw string) string {
	s := redactSecrets(strings.ToValidUTF8(raw, "\uFFFD"))
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if sanitizeBreak(r) {
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return clip(strings.Join(tokens, " "), 80)
}

// validHost keeps the normalized authority to a valid ASCII host: DNS-style labels (letters, digits, '-', '_',
// '.', with no empty label except a trailing root dot) or a bracketed IPv6 literal without a zone.
func validHost(u *url.URL) bool {
	host := u.Hostname()
	if host == "" {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return false
		}
	}
	return true
}

func validOptionalHostPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func validBasePath(u *url.URL) bool {
	if u.Path == "" {
		return true
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg == ".." {
			return false
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil || unesc == ".." || strings.ContainsAny(unesc, "/\\") || hasControlChar(unesc) || !utf8.ValidString(unesc) {
			return false
		}
	}
	return true
}

// normalizeBase is the hub address without its trailing slash, or why it cannot be one. A path already in the
// address (a hub behind a prefix) is kept; only a trailing slash is dropped so the path below joins cleanly.
func normalizeBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errNoHubURL
	}
	if hasControlChar(raw) || strings.ContainsAny(raw, " \t\\") || !utf8.ValidString(raw) {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	if !validOptionalHostPort(u) || !validHost(u) || !validBasePath(u) {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

// validPath says whether p is a same-site relative path: it starts with one /, is not a full or scheme-relative URL,
// and has no .. segment. Query and hash are kept as they are (a .. there is not a path step), but their percent
// escapes must still decode to valid UTF-8 without control characters.
func validPath(p string) bool {
	if !utf8.ValidString(p) || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "://") ||
		strings.Contains(p, "\\") || hasControlChar(p) {
		return false
	}
	pathPart, rest := p, ""
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		pathPart, rest = p[:i], p[i:]
	}
	for _, seg := range strings.Split(pathPart, "/") {
		if seg == ".." {
			return false
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil || unesc == ".." || strings.ContainsAny(unesc, "/\\") || hasControlChar(unesc) || !utf8.ValidString(unesc) {
			return false
		}
	}
	for _, seg := range strings.Split(rest, "/") {
		unesc, err := url.PathUnescape(seg)
		if err != nil || hasControlChar(unesc) || !utf8.ValidString(unesc) {
			return false
		}
	}
	return true
}

// buildLink is the Feishu applink for path (a same-site relative path) on the hub's address; target is the page it
// opens.
func (a *app) buildLink(path string) (link, target string, err error) {
	hubURL, _, _ := a.snapshot()
	return buildLinkFor(hubURL, path)
}

func buildLinkFor(hubURL, path string) (link, target string, err error) {
	base, err := normalizeBase(hubURL)
	if err != nil {
		return "", "", err
	}
	if path == "" {
		path = "/"
	}
	if !validPath(path) {
		return "", "", errBadPath
	}
	target = base + path
	return applink + uriComponent(target), target, nil
}

// uriComponent percent-encodes s the way JavaScript's encodeURIComponent does: everything but A-Z a-z 0-9 - _ . ! ~
// * ' ( ) becomes %XX, each byte of UTF-8 on its own. The applink's url parameter wants exactly this.
func uriComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if c := s[i]; uriSafe(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

func uriSafe(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')'
}

// clip cuts s to at most n characters, on a rune boundary.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	return string(r[:n-1]) + "…"
}
