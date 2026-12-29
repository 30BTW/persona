package main

import (
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// isBiDiControl reports whether r is a Unicode bidirectional override,
// isolate or mark that can visually reorder text.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators). ZWNJ and ZWJ stay because they are part
// of legitimate Persian, Indic and emoji text.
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

// hasAnyFormatChar reports whether s contains any Unicode format character,
// including joiners. URLs never carry format characters, so they fail closed.
func hasAnyFormatChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// hasUnsafeRune rejects whitespace, control and BiDi formatting characters in
// identifiers and URLs.
func hasUnsafeRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
	})
}

// tagHasVisibleRune reports whether a cleaned tag contains a rune a person can
// see, rejecting tags made only of whitespace, controls or invisible formats.
func tagHasVisibleRune(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) && !isInvisibleFormat(r) && !unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters, turning line breaks and tabs into spaces so a value stays
// on one line.
func cleanInlineText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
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
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\u2028' || r == '\u2029':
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

// asciiWordAt reports whether word starts at i using ASCII case folding only.
// It compares the original bytes instead of lowercasing the string, which would
// change byte offsets for Unicode runes whose fold changes length.
func asciiWordAt(text string, i int, word string) bool {
	if i+len(word) > len(text) {
		return false
	}
	for j := range len(word) {
		a, b := text[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']' || b == ';' || b == ','
}

// quotedValueEnd returns the index just past a quoted value starting at start.
// Backslash escapes are skipped; an unterminated quote ends at the line break
// or the end of text so a partial secret is still redacted.
func quotedValueEnd(text string, start int) int {
	quote := text[start]
	for i := start + 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			if i+1 < len(text) && text[i+1] != '\r' && text[i+1] != '\n' {
				i++
			}
		case quote:
			return i + 1
		case '\r', '\n':
			return i
		}
	}
	return len(text)
}

// asciiLowerString lowercases ASCII letters only. Every byte maps to one byte,
// so byte offsets in the lowered copy match the original string.
func asciiLowerString(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// replaceFoldWithLower replaces every ASCII case-insensitive occurrence of
// lowerSecret in text using the pre-lowered copy lowerText (same byte offsets).
func replaceFoldWithLower(text, lowerText, lowerSecret, replacement string) (string, bool) {
	if lowerSecret == "" || !strings.Contains(lowerText, lowerSecret) {
		return text, false
	}
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for {
		idx := strings.Index(lowerText[pos:], lowerSecret)
		if idx < 0 {
			b.WriteString(text[pos:])
			break
		}
		b.WriteString(text[pos : pos+idx])
		b.WriteString(replacement)
		pos += idx + len(lowerSecret)
	}
	return b.String(), true
}

// redactHeaderValue removes the value following a credential header or auth
// scheme keyword while preserving the keyword, optional scheme token, and
// original UTF-8 byte offsets. Line breaks are kept so multi-line notes stay
// multi-line after redaction.
func redactHeaderValue(text, keyword string, header bool) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			sawColon := false
			if k < len(text) && text[k] == ':' {
				sawColon = true
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j && (!header || sawColon) {
				secretStart := k
				if header && (keyword == "authorization" || keyword == "proxy-authorization") {
					// Preserve a single auth scheme token (Bearer/Basic/Token/...) followed by whitespace.
					schemeEnd := k
					for schemeEnd < len(text) && isASCIILetter(text[schemeEnd]) {
						schemeEnd++
					}
					if schemeEnd > k && schemeEnd < len(text) && (text[schemeEnd] == ' ' || text[schemeEnd] == '\t') {
						afterWS := schemeEnd + 1
						for afterWS < len(text) && (text[afterWS] == ' ' || text[afterWS] == '\t') {
							afterWS++
						}
						if afterWS < len(text) && text[afterWS] != '\r' && text[afterWS] != '\n' && text[afterWS] != ';' && text[afterWS] != ',' {
							secretStart = afterWS
						}
					}
				}
				if strings.HasPrefix(text[secretStart:], "[REDACTED]") {
					b.WriteString(text[i : secretStart+len("[REDACTED]")])
					i = secretStart + len("[REDACTED]")
					continue
				}
				if secretStart < len(text) && (text[secretStart] == '"' || text[secretStart] == '\'') {
					end := quotedValueEnd(text, secretStart)
					b.WriteString(text[i:secretStart])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
				end := secretStart
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > secretStart {
					b.WriteString(text[i:secretStart])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactURLUserInfo replaces the userinfo span between scheme:// and the last
// '@' before the path, so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' &&
				text[sep] != '\\' && text[sep] != '\n' && text[sep] != '\r' &&
				text[sep] != ')' && text[sep] != ']' {
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("[REDACTED]@")
				i = start + at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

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

func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	parsed := raw
	if !strings.Contains(parsed, "://") {
		parsed = "http://" + parsed
	}
	u, err := url.Parse(parsed)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if idx := strings.Index(parsed, "://"); idx >= 0 {
		rest := parsed[idx+3:]
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			rest = rest[:end]
		}
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			if rawAuthUI := rest[:at]; rawAuthUI != "" {
				dst[rawAuthUI] = struct{}{}
				if uPart, pPart, ok := strings.Cut(rawAuthUI, ":"); ok {
					if uPart != "" {
						dst[uPart] = struct{}{}
					}
					if pPart != "" {
						dst[pPart] = struct{}{}
					}
				}
			}
		}
	}
	if rawUI := u.User.String(); rawUI != "" {
		dst[rawUI] = struct{}{}
		if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
			if uPart != "" {
				dst[uPart] = struct{}{}
			}
			if pPart != "" {
				dst[pPart] = struct{}{}
			}
		}
	}
	addSecretVariants(dst, u.User.Username())
	if pass, ok := u.User.Password(); ok {
		addSecretVariants(dst, pass)
	}
}

// redactSecrets removes the configured token, proxy credentials, common
// authorization header values and URL userinfo from text before it is shown.
// Newlines are preserved so multi-line notes and highlights keep their shape.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	// Redact the whole userinfo span before any value replacement inserts
	// brackets that would truncate the authority scan.
	text = redactURLUserInfo(text)
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		collectProxyURLSecrets(secretSet, os.Getenv(envKey))
	}
	if len(secretSet) > 0 {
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
		lowerText := asciiLowerString(text)
		for _, s := range secrets {
			lowerSecret := asciiLowerString(s)
			if replaced, changed := replaceFoldWithLower(text, lowerText, lowerSecret, "[REDACTED]"); changed {
				text = replaced
				lowerText = asciiLowerString(text)
			}
		}
	}
	text = redactHeaderValue(text, "proxy-authorization", true)
	text = redactHeaderValue(text, "authorization", true)
	text = redactHeaderValue(text, "x-api-key", true)
	text = redactHeaderValue(text, "bearer", false)
	text = redactHeaderValue(text, "basic", false)
	text = redactKeyValueSecrets(text)
	return text
}

// redactKeyValueSecrets hides the value of common credential key=value pairs
// such as access_token=... while keeping the key and any line breaks.
func redactKeyValueSecrets(text string) string {
	prefixes := [...]string{"access_token=", "token=", "password=", "passwd=", "secret="}
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		matched := false
		if !prevWord {
			for _, prefix := range prefixes {
				if asciiWordAt(text, i, prefix) {
					end := i + len(prefix)
					if end < len(text) && (text[end] == '"' || text[end] == '\'') {
						b.WriteString(text[i:end])
						b.WriteString("[REDACTED]")
						i = quotedValueEnd(text, end)
						matched = true
						break
					}
					if strings.HasPrefix(text[end:], "[REDACTED]") {
						b.WriteString(text[i : end+len("[REDACTED]")])
						i = end + len("[REDACTED]")
						matched = true
						break
					}
					valueEnd := end
					for valueEnd < len(text) && !isSecretStop(text[valueEnd]) {
						valueEnd++
					}
					if valueEnd > end {
						b.WriteString(text[i:end])
						b.WriteString("[REDACTED]")
						i = valueEnd
						matched = true
						break
					}
				}
			}
		}
		if matched {
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// safeDisplayLink returns a safe HTTPS link that carries no configured secret
// or credential pattern; any such URL is cleared entirely.
func safeDisplayLink(raw, token string) string {
	link := safeHTTPSLink(raw)
	if link == "" || redactSecrets(link, token) != link {
		return ""
	}
	return link
}

// safeHTTPSLink returns a normalized https URL without credentials or unsafe
// runes, or "" when the URL cannot be shown. Credential-bearing URLs are
// cleared entirely rather than displayed in redacted form.
func safeHTTPSLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) || hasUnsafeRune(raw) || hasAnyFormatChar(raw) || strings.ContainsAny(raw, "\\") {
		return ""
	}
	if len(raw) < len("https://") || !strings.EqualFold(raw[:len("https://")], "https://") {
		return ""
	}
	raw = "https://" + raw[len("https://"):]
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if strings.Trim(u.Hostname(), ".") == "" {
		return ""
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	return raw
}
