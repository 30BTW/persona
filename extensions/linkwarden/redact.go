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
			b.WriteString(marker)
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
	for j := start; j < len(s); j++ {
		switch s[j] {
		case '\r', '\n', '"', '\'', ',', ';', ')':
			return j
		}
	}
	return len(s)
}

// redactNetworkError removes the API secret and proxy userinfo from transport
// errors. Prefix matching is byte-wise and ASCII-folded, so Unicode case
// expansion cannot shift offsets into the original message.
func redactNetworkError(message, secret string) string {
	if secret != "" {
		message = replaceSecretPercentInsensitive(message, secret, "[REDACTED]")
		if escaped := url.QueryEscape(secret); escaped != "" && escaped != secret {
			message = replaceSecretPercentInsensitive(message, escaped, "[REDACTED]")
		}
		if escaped := url.PathEscape(secret); escaped != "" && escaped != secret {
			message = replaceSecretPercentInsensitive(message, escaped, "[REDACTED]")
		}
	}
	message = redactURLUserinfo(message)

	headers := []string{"proxy-authorization:", "authorization:"}
	var b strings.Builder
	b.Grow(len(message))
	for i := 0; i < len(message); {
		wordBoundary := i == 0 || !isASCIIWordByte(message[i-1])
		matched := false
		if wordBoundary {
			for _, prefix := range headers {
				if hasASCIIFoldPrefixAt(message, i, prefix) {
					b.WriteString(message[i : i+len(prefix)])
					b.WriteString(" [REDACTED]")
					i = skipHeaderValueEnd(message, i+len(prefix))
					matched = true
					break
				}
			}
		}
		if !matched {
			b.WriteByte(message[i])
			i++
		}
	}
	return b.String()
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

// replaceSecretPercentInsensitive replaces secret in text with marker while
// matching percent-encoded spellings case-insensitively. Positions stay aligned
// because normalization preserves byte length.
func replaceSecretPercentInsensitive(text, secret, marker string) string {
	if text == "" || secret == "" {
		return text
	}
	if !strings.Contains(secret, "%") {
		return strings.ReplaceAll(text, secret, marker)
	}
	normSecret := normalizePercentHex(secret)
	normText := normalizePercentHex(text)
	if len(normSecret) != len(secret) || len(normText) != len(text) {
		return strings.ReplaceAll(text, secret, marker)
	}
	var b strings.Builder
	last := 0
	for pos := 0; pos <= len(normText)-len(normSecret); {
		rel := strings.Index(normText[pos:], normSecret)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(normSecret)
		b.WriteString(text[last:start])
		b.WriteString(marker)
		last = end
		pos = end
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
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

// replaceAuthHeader replaces auth header values with marker, covering any
// scheme and digest parameters while preserving line breaks.
func replaceAuthHeader(text, marker string) string {
	text = authHeaderNextLineRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := authHeaderNextLineRe.FindStringSubmatch(m)
		if len(sub) < 5 {
			return m
		}
		value := sub[4]
		return m[:len(m)-len(value)] + marker
	})
	return authHeaderRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := authHeaderRe.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		return sub[1] + ": " + marker
	})
}

// replaceBearer replaces Bearer/Basic credentials with marker, preserving the
// separator and any line break before the credential.
func replaceBearer(text, marker string) string {
	text = bearerNextLineRe.ReplaceAllStringFunc(text, func(m string) string {
		sub := bearerNextLineRe.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		value := sub[3]
		return m[:len(m)-len(value)] + marker
	})
	return bearerSecretRe.ReplaceAllStringFunc(text, func(m string) string {
		const scheme = "Bearer"
		if len(m) <= len(scheme) {
			return m
		}
		rest := m[len(scheme):]
		i := 0
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		return m[:len(scheme)+i] + marker
	})
}

// replaceBasic replaces same-line Basic credentials with marker.
func replaceBasic(text, marker string) string {
	return basicSecretRe.ReplaceAllStringFunc(text, func(m string) string {
		const scheme = "Basic"
		if len(m) <= len(scheme) {
			return m
		}
		rest := m[len(scheme):]
		i := 0
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		return m[:len(scheme)+i] + marker
	})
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
	// Replace configured tokens and proxy credentials first so a secret that
	// contains commas, semicolons, quotes or parentheses is removed whole
	// before the generic Bearer/Basic rules can match a prefix of it.
	for _, s := range secrets {
		text = replaceSecretPercentInsensitive(text, s, marker)
	}
	text = replaceAuthHeader(text, marker)
	text = replaceBearer(text, marker)
	text = replaceBasic(text, marker)
	text = redactURLUserinfoWith(text, marker)
	return text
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
