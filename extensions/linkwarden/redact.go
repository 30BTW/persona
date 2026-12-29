package main

import (
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// proxyEnvVars are the standard proxy variables whose credentials must never
	// appear in rendered bookmark content or tool output.
	proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

	// authHeaderNextLineRe matches an auth header whose value sits on the next
	// line, so the line break can be kept while the value is replaced.
	authHeaderNextLineRe = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key|X-Auth-Token)([ \t]*:[ \t]*)(?:(?:Bearer|Basic|Token|Digest)[ \t]*)?(\r?\n[ \t]*)([^\r\n]+)`)
	// authHeaderRe matches an auth header and the rest of its line, covering
	// any scheme (including Negotiate and Digest with parameters).
	authHeaderRe     = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key|X-Auth-Token)[ \t]*:[ \t]*([^\r\n]+)`)
	bearerNextLineRe = regexp.MustCompile(`(?i)\b(Bearer|Basic)[ \t]*(\r?\n[ \t]*)([^\r\n]+)`)
	bearerSecretRe   = regexp.MustCompile(`(?i)\bBearer[ \t]+(?:"[^"\r\n]*"?|'[^'\r\n]*'?|\[REDACTED\]|[^\s;,)"'\]]+)`)
	basicSecretRe    = regexp.MustCompile(`(?i)\bBasic[ \t]+(?:"[^"\r\n]*"?|'[^'\r\n]*'?|\[REDACTED\]|[^\s;,)"'\]]+)`)
)

// asciiLowerByte lowercases an ASCII letter without touching multi-byte runes,
// so offsets always refer to the original byte slice.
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
	// Comma, semicolon, parentheses, brackets and apostrophes are legal
	// sub-delims in userinfo, so only URL delimiters and whitespace end the
	// authority scan.
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"':
		return true
	default:
		return false
	}
}

// redactURLUserinfo removes userinfo (user:pass@) from every URL authority in
// the message while preserving the host and port. Scanning is byte-wise so a
// Unicode case expansion cannot shift offsets into the original string.
func redactURLUserinfo(s string) string {
	return redactURLUserinfoWith(s, "[REDACTED]")
}

func redactURLUserinfoWith(s, marker string) string {
	return replaceRedactRanges(s, urlUserinfoRanges(s), marker)
}

type redactRange struct {
	start, end int
}

// urlUserinfoRanges returns the byte ranges of URL userinfo components.
func urlUserinfoRanges(s string) []redactRange {
	var out []redactRange
	for i := 0; i < len(s); {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(s) && !isURLAuthorityTerminator(s[authEnd]) {
			authEnd++
		}
		authority := s[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at > 0 {
			out = append(out, redactRange{authStart, authStart + at})
		}
		i = authEnd
	}
	return out
}

// mergeRedactRanges sorts ranges and merges overlapping or touching ones.
func mergeRedactRanges(ranges []redactRange) []redactRange {
	if len(ranges) == 0 {
		return nil
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].start != ranges[j].start {
			return ranges[i].start < ranges[j].start
		}
		return ranges[i].end < ranges[j].end
	})
	out := ranges[:1]
	for _, r := range ranges[1:] {
		last := &out[len(out)-1]
		if r.start <= last.end {
			if r.end > last.end {
				last.end = r.end
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// replaceRedactRanges replaces each merged byte range in text with marker in
// one pass, preserving everything outside the ranges.
func replaceRedactRanges(text string, ranges []redactRange, marker string) string {
	ranges = mergeRedactRanges(ranges)
	if len(ranges) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, r := range ranges {
		if r.start < last || r.start >= r.end || r.end > len(text) {
			continue
		}
		b.WriteString(text[last:r.start])
		b.WriteString(marker)
		last = r.end
	}
	b.WriteString(text[last:])
	return b.String()
}

func skipHeaderValueEnd(s string, start int) int {
	for j := start; j < len(s); j++ {
		switch s[j] {
		case '\r', '\n', '"', '\'', ',', ';', ')':
			return j
		}
	}
	return len(s)
}

// redactNetworkError removes the API secret, auth header values, Bearer/Basic
// credentials and URL userinfo from transport errors. Like redactSecrets it
// collects ranges against the original message, merges overlaps and replaces
// once, so short or keyword secrets cannot break syntax detection.
func redactNetworkError(message, secret string) string {
	secrets := []string{}
	add := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range secrets {
			if existing == v {
				return
			}
		}
		secrets = append(secrets, v)
	}
	add(secret)
	if secret != "" {
		add(url.QueryEscape(secret))
		add(url.PathEscape(secret))
	}
	marker := chooseRedactionMarker(secrets)
	var ranges []redactRange
	for _, v := range secrets {
		ranges = append(ranges, secretMatchRanges(message, v)...)
	}
	ranges = append(ranges, authHeaderRanges(message)...)
	ranges = append(ranges, bearerNextLineRanges(message)...)
	ranges = append(ranges, bearerSecretRanges(message)...)
	ranges = append(ranges, basicSecretRanges(message)...)
	ranges = append(ranges, urlUserinfoRanges(message)...)
	return replaceRedactRanges(message, ranges, marker)
}

// addSecretVariants registers a secret and its URL-escaped spellings so
// redaction also covers query and path encodings of the same value.
func addSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	dst[s] = struct{}{}
	if q := url.QueryEscape(s); q != "" {
		dst[q] = struct{}{}
	}
	if p := url.PathEscape(s); p != "" {
		dst[p] = struct{}{}
	}
}

// normalizePercentHex uppercases the two hex digits of every percent escape so
// encoded spellings such as ab%2fcd and ab%2Fcd compare equal without changing
// the byte length of the text.
func normalizePercentHex(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			b.WriteByte('%')
			b.WriteByte(asciiUpperHex(s[i+1]))
			b.WriteByte(asciiUpperHex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func asciiUpperHex(b byte) byte {
	if b >= 'a' && b <= 'f' {
		return b - ('a' - 'A')
	}
	return b
}

// secretMatchRanges finds every byte range of secret in text, matching
// percent-encoded spellings case-insensitively while keeping byte offsets
// aligned.
func secretMatchRanges(text, secret string) []redactRange {
	if text == "" || secret == "" {
		return nil
	}
	var out []redactRange
	scan := func(haystack, needle string) {
		for pos := 0; pos <= len(haystack)-len(needle); {
			rel := strings.Index(haystack[pos:], needle)
			if rel < 0 {
				break
			}
			start := pos + rel
			end := start + len(needle)
			out = append(out, redactRange{start, end})
			pos = end
		}
	}
	if !strings.Contains(secret, "%") {
		scan(text, secret)
		return out
	}
	normSecret := normalizePercentHex(secret)
	normText := normalizePercentHex(text)
	if len(normSecret) != len(secret) || len(normText) != len(text) {
		scan(text, secret)
		return out
	}
	scan(normText, normSecret)
	return out
}

// replaceSecretPercentInsensitive replaces secret in text with marker while
// matching percent-encoded spellings case-insensitively.
func replaceSecretPercentInsensitive(text, secret, marker string) string {
	return replaceRedactRanges(text, secretMatchRanges(text, secret), marker)
}

// collectProxyURLSecrets records the credentials embedded in a proxy URL,
// including the raw authority text and each user/password part.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	// Go's net/http accepts scheme-less proxy values such as user:pass@host:port,
	// so collect the raw authority even when url.Parse would see an opaque URL.
	rest := raw
	if idx := strings.Index(rest, "://"); idx >= 0 {
		rest = rest[idx+3:]
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		if auth := rest[:at]; auth != "" {
			dst[auth] = struct{}{}
			if user, pass, ok := strings.Cut(auth, ":"); ok {
				if user != "" {
					dst[user] = struct{}{}
					addSecretVariants(dst, user)
				}
				if pass != "" {
					dst[pass] = struct{}{}
					addSecretVariants(dst, pass)
				}
			}
		}
	}
	parse := raw
	if !strings.Contains(raw, "://") {
		parse = "http://" + raw
	}
	u, err := url.Parse(parse)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if ui := u.User.String(); ui != "" {
		dst[ui] = struct{}{}
		if user, pass, ok := strings.Cut(ui, ":"); ok {
			if user != "" {
				dst[user] = struct{}{}
			}
			if pass != "" {
				dst[pass] = struct{}{}
			}
		}
	}
	addSecretVariants(dst, u.User.Username())
	if pw, ok := u.User.Password(); ok {
		addSecretVariants(dst, pw)
	}
}

// addRegexGroupRanges appends the byte ranges of group in every match of re.
func addRegexGroupRanges(text string, re *regexp.Regexp, group int) []redactRange {
	var out []redactRange
	for _, idx := range re.FindAllStringSubmatchIndex(text, -1) {
		if 2*group+1 >= len(idx) {
			continue
		}
		start, end := idx[2*group], idx[2*group+1]
		if start >= 0 && end > start {
			out = append(out, redactRange{start, end})
		}
	}
	return out
}

func authHeaderRanges(text string) []redactRange {
	out := addRegexGroupRanges(text, authHeaderNextLineRe, 4)
	out = append(out, addRegexGroupRanges(text, authHeaderRe, 2)...)
	return out
}

func bearerNextLineRanges(text string) []redactRange {
	return addRegexGroupRanges(text, bearerNextLineRe, 3)
}

func bearerSecretRanges(text string) []redactRange {
	var out []redactRange
	for _, idx := range bearerSecretRe.FindAllStringIndex(text, -1) {
		start, end := idx[0], idx[1]
		if end-start <= len("Bearer") {
			continue
		}
		i := start + len("Bearer")
		for i < end && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i < end {
			out = append(out, redactRange{i, end})
		}
	}
	return out
}

func basicSecretRanges(text string) []redactRange {
	var out []redactRange
	for _, idx := range basicSecretRe.FindAllStringIndex(text, -1) {
		start, end := idx[0], idx[1]
		if end-start <= len("Basic") {
			continue
		}
		i := start + len("Basic")
		for i < end && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		if i < end {
			out = append(out, redactRange{i, end})
		}
	}
	return out
}

// replaceAuthHeader replaces auth header value ranges with marker.
func replaceAuthHeader(text, marker string) string {
	return replaceRedactRanges(text, authHeaderRanges(text), marker)
}

// replaceBearer replaces Bearer/Basic credential ranges with marker.
func replaceBearer(text, marker string) string {
	ranges := append(bearerNextLineRanges(text), bearerSecretRanges(text)...)
	return replaceRedactRanges(text, ranges, marker)
}

// replaceBasic replaces same-line Basic credential ranges with marker.
func replaceBasic(text, marker string) string {
	return replaceRedactRanges(text, basicSecretRanges(text), marker)
}

// chooseRedactionMarker picks a marker that contains none of the secrets, so
// replacing a secret never corrupts an inserted marker and short keys cannot
// hide inside it.
func chooseRedactionMarker(secrets []string) string {
	for _, candidate := range []string{"[REDACTED]", "***", "###", "~~~"} {
		ok := true
		for _, s := range secrets {
			if s != "" && strings.Contains(candidate, s) {
				ok = false
				break
			}
		}
		if ok {
			return candidate
		}
	}
	return "[REDACTED]"
}

// redactSecrets removes the configured API key, proxy credentials, auth
// headers and URL userinfo from bookmark text. Unlike redactNetworkError it
// keeps line breaks and other characters intact so multiline notes and
// highlights stay readable.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(secretSet, os.Getenv(key))
	}
	secrets := make([]string, 0, len(secretSet))
	for s := range secretSet {
		secrets = append(secrets, s)
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i]) != len(secrets[j]) {
			return len(secrets[i]) > len(secrets[j])
		}
		return secrets[i] < secrets[j]
	})
	marker := chooseRedactionMarker(secrets)
	// Collect every redaction range against the original text, then merge
	// overlaps and replace once. This keeps syntax detection intact for short
	// or keyword secrets and lets a secret containing , ; " or ) cover the
	// whole credential instead of leaving a suffix behind.
	var ranges []redactRange
	for _, s := range secrets {
		ranges = append(ranges, secretMatchRanges(text, s)...)
	}
	ranges = append(ranges, authHeaderRanges(text)...)
	ranges = append(ranges, bearerNextLineRanges(text)...)
	ranges = append(ranges, bearerSecretRanges(text)...)
	ranges = append(ranges, basicSecretRanges(text)...)
	ranges = append(ranges, urlUserinfoRanges(text)...)
	return replaceRedactRanges(text, ranges, marker)
}

// isInvisibleFormat reports BiDi overrides and characters that render as
// nothing on their own. ZWNJ and ZWJ stay because legitimate Persian, Indic and
// emoji text uses them.
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x00AD, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	default:
		return false
	}
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func hasUnsafeInlineChar(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r)
}

func hasAnyFormatChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters and turns line breaks and tabs into spaces so the value
// stays on one line.
func cleanInlineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case isLineSeparator(r) || r == '\t':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanMultilineText removes control characters, BiDi overrides and invisible
// format characters while keeping line breaks for blockquoted Markdown export.
func cleanMultilineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			return '\n'
		case r == '\t':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

func redactInline(raw, token string) string {
	return strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
}

func redactMultiline(raw, token string) string {
	return redactSecrets(cleanMultilineText(raw), token)
}

func validPortString(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// safeHTTPSURL returns a normalized https URL without credentials, control or
// BiDi characters, or a URL whose text changes under redaction (meaning it
// carries the API key or another credential). Anything else fails closed.
func safeHTTPSURL(raw, token string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) || strings.Contains(trimmed, `\`) {
		return "", false
	}
	if redactSecrets(trimmed, token) != trimmed {
		return "", false
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	if port := u.Port(); port != "" && !validPortString(port) {
		return "", false
	}
	if strings.ToLower(u.Scheme) != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "." || host == ".." || strings.Contains(host, "%") {
		return "", false
	}
	u.Scheme = "https"
	out := u.String()
	if !strings.HasPrefix(out, "https://") {
		return "", false
	}
	return out, true
}

// clipRunesBytes clips s to at most maxRunes runes and maxBytes UTF-8 bytes.
func clipRunesBytes(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = utf8.RuneLen(utf8.RuneError)
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// clipOutput bounds text to both maxRunes characters and maxBytes UTF-8 bytes,
// appending an ellipsis when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, limitRunes, limitBytes) + ellipsis
}
