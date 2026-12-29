package main

import (
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	authHeaderValuePattern = `(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s;,)"'\]]+(?:\s+[^\s;,)"'\]]+)*)`
	bareAuthTokenPattern   = `[A-Za-z0-9+/=_\-~%]+(?:\.[A-Za-z0-9+/=_\-~%]+)*`
)

var (
	authHeaderRe   = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key)\s*:\s*(?:(?:Bearer|Basic|Token|Digest)\s+)?` + authHeaderValuePattern)
	bareBearerRe   = regexp.MustCompile(`(?i)\bBearer[ \t]+(` + bareAuthTokenPattern + `)`)
	bareBasicRe    = regexp.MustCompile(`(?i)\bBasic[ \t]+(` + bareAuthTokenPattern + `)`)
	notionSecretRe = regexp.MustCompile(`\b(?:ntn|secret)_(?:[ \t]*[A-Za-z0-9_-]){4,128}`)
	proxyEnvVars   = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
)

// looksLikeAuthCredential reports whether token immediately after a bare
// Bearer or Basic scheme looks like a credential rather than an English word:
// a token with digits or symbols at least six characters long, a base64-like
// mixed-case token at least twelve characters long, or a long random string.
func looksLikeAuthCredential(token string) bool {
	runes := []rune(token)
	n := len(runes)
	if n == 0 {
		return false
	}
	digits, strongSymbol, upper, lower := 0, 0, 0, 0
	for _, r := range runes {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'A' && r <= 'Z':
			upper++
		case r >= 'a' && r <= 'z':
			lower++
		case r == '+' || r == '/' || r == '=' || r == '%':
			strongSymbol++
		}
	}
	if digits > 0 || strongSymbol > 0 {
		return n >= 6
	}
	if n >= 12 && upper >= 2 && lower >= 2 {
		return true
	}
	return n >= 20
}

// redactBareAuth replaces a bare Bearer or Basic credential token without
// touching ordinary prose such as "Basic setup instructions" or "bearer of
// news". Authorization, Proxy-Authorization and X-API-Key headers are handled
// earlier by authHeaderRe, which redacts the whole header value.
func redactBareAuth(text string) string {
	for _, re := range []*regexp.Regexp{bareBearerRe, bareBasicRe} {
		text = re.ReplaceAllStringFunc(text, func(match string) string {
			sub := re.FindStringSubmatch(match)
			if len(sub) < 2 || !looksLikeAuthCredential(sub[1]) {
				return match
			}
			return strings.TrimSuffix(match, sub[1]) + "[REDACTED]"
		})
	}
	return text
}

// isInvisibleFormat reports whether r is a BiDi override or a Unicode format
// character that renders as nothing on its own (zero-width space, BOM, word
// joiner, soft hyphen, joiners and invisible math operators). Such characters
// can split a credential into pieces that look different before normalization,
// so cleaning removes all of them before any secret matching runs.
func isInvisibleFormat(r rune) bool {
	if isBiDiControl(r) {
		return true
	}
	switch {
	case unicode.Is(unicode.Cf, r):
		return true
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5,
		r == 0x180E, r == 0x200B, r == 0x2060, r == 0x2800, r == 0x3164,
		r == 0xFEFF, r == 0xFFA0:
		return true
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	case r >= 0xE0100 && r <= 0xE01EF:
		return true
	default:
		return false
	}
}

// hasAnyFormatChar reports whether s contains a BiDi override or any Unicode
// format character. URLs never carry format characters, so they fail closed.
func hasAnyFormatChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters, turning line breaks and tabs into spaces so a value stays
// on one line.
func cleanInlineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanMultilineText removes control characters, BiDi overrides and invisible
// format characters while keeping line breaks for block and Markdown text.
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

func addSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	candidates := []string{s}
	if cleaned := cleanInlineText(s); cleaned != "" && cleaned != s {
		candidates = append(candidates, cleaned)
	}
	for _, c := range candidates {
		dst[c] = struct{}{}
		if q := url.QueryEscape(c); q != "" {
			dst[q] = struct{}{}
		}
		if p := url.PathEscape(c); p != "" {
			dst[p] = struct{}{}
		}
		if f := fullPercentEncode(c); f != "" {
			dst[f] = struct{}{}
		}
	}
}

// fullPercentEncode percent-encodes every byte of s with uppercase hex digits.
// The matcher compares percent-escape hex digits case-insensitively, so any
// lowercase or mixed-case encoding of the same bytes still matches.
func fullPercentEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	// Extract raw authority userinfo even when url.Parse rejects the value (for
	// example a schemeless proxy or one carrying a control byte). Go's proxy
	// errors embed the raw value, so it must be redacted too.
	rest := raw
	if idx := strings.Index(raw, "://"); idx >= 0 {
		rest = raw[idx+3:]
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at > 0 {
		rawAuthUI := rest[:at]
		if rawAuthUI != "" {
			addSecretVariants(dst, rawAuthUI)
			// Bare user/password parts shorter than four runes are not added:
			// replacing a single letter everywhere would corrupt unrelated
			// output while adding little protection. The full userinfo pair
			// is always redacted.
			if uPart, pPart, ok := strings.Cut(rawAuthUI, ":"); ok {
				if utf8.RuneCountInString(uPart) >= 4 {
					addSecretVariants(dst, uPart)
				}
				if utf8.RuneCountInString(pPart) >= 4 {
					addSecretVariants(dst, pPart)
				}
			}
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if rawUI := u.User.String(); rawUI != "" {
		addSecretVariants(dst, rawUI)
		if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
			if utf8.RuneCountInString(uPart) >= 4 {
				addSecretVariants(dst, uPart)
			}
			if utf8.RuneCountInString(pPart) >= 4 {
				addSecretVariants(dst, pPart)
			}
		}
	}
	if uName := u.User.Username(); utf8.RuneCountInString(uName) >= 4 {
		addSecretVariants(dst, uName)
	}
	if pw, ok := u.User.Password(); ok && utf8.RuneCountInString(pw) >= 4 {
		addSecretVariants(dst, pw)
	}
}

func redactURLUserinfo(text string) string {
	hardDelim := func(c byte) bool {
		return c == '/' || c == '?' || c == '#' || c == '"' || c == ']' || c == '>' || c == '<'
	}
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		authStart := i + idx + 3
		end := authStart
		for end < len(text) {
			c := text[end]
			if hardDelim(c) {
				break
			}
			if c <= 0x20 {
				// Whitespace inside an authority (for example a newline or tab
				// that normalization turned into a space) belongs to it only
				// when an '@' follows before the next hard delimiter.
				hasAt := false
				for look := end; look < len(text); look++ {
					if hardDelim(text[look]) {
						break
					}
					if text[look] == '@' {
						hasAt = true
						break
					}
				}
				if !hasAt {
					break
				}
			}
			end++
		}
		authority := text[authStart:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(text[i:authStart])
			b.WriteString("[REDACTED]@")
			b.WriteString(authority[at+1:])
		} else {
			b.WriteString(text[i:end])
		}
		i = end
	}
	return b.String()
}

// replaceSecretOutsideMarkers applies replaceSecretAcrossSeparators to the
// parts of text outside existing [REDACTED] markers so a short secret can never
// rewrite the marker itself.
func replaceSecretOutsideMarkers(text, secret string) string {
	if !strings.Contains(text, "[REDACTED]") {
		return replaceSecretAcrossSeparators(text, secret)
	}
	parts := strings.Split(text, "[REDACTED]")
	for i := range parts {
		parts[i] = replaceSecretAcrossSeparators(parts[i], secret)
	}
	return strings.Join(parts, "[REDACTED]")
}

// replaceSecretAcrossSeparators replaces every occurrence of secret in text
// with [REDACTED], tolerating whitespace, control and format characters
// inserted between the secret's characters. Longer secrets must match every
// rune in order, so removable characters cannot split a credential into pieces
// that survive matching and later rejoin.
func isASCIIHexRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

func equalHexRune(a, b rune) bool {
	if a == b {
		return true
	}
	if !isASCIIHexRune(a) || !isASCIIHexRune(b) {
		return false
	}
	if a >= 'A' && a <= 'F' {
		a += 'a' - 'A'
	}
	if b >= 'A' && b <= 'F' {
		b += 'a' - 'A'
	}
	return a == b
}

// secretPercentEscapePos reports whether secret position k is one of the two
// hex digits of a %XX escape, which must match case-insensitively.
func secretPercentEscapePos(secretRunes []rune, k int) bool {
	if k >= 1 && secretRunes[k-1] == '%' && isASCIIHexRune(secretRunes[k]) {
		return true
	}
	return k >= 2 && secretRunes[k-2] == '%' && isASCIIHexRune(secretRunes[k-1]) && isASCIIHexRune(secretRunes[k])
}

func replaceSecretAcrossSeparators(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	secretRunes := []rune(secret)
	if len(secretRunes) < 4 {
		return strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	textRunes := []rune(text)
	var b strings.Builder
	b.Grow(len(text))
	changed := false
	for i := 0; i < len(textRunes); {
		if textRunes[i] == secretRunes[0] {
			j, k := i+1, 1
			for j < len(textRunes) && k < len(secretRunes) {
				r := textRunes[j]
				want := secretRunes[k]
				matched := r == want
				if !matched && secretPercentEscapePos(secretRunes, k) {
					matched = equalHexRune(r, want)
				}
				if matched {
					k++
					j++
					continue
				}
				if unicode.IsSpace(r) || unicode.IsControl(r) || isInvisibleFormat(r) {
					j++
					continue
				}
				break
			}
			if k == len(secretRunes) {
				b.WriteString("[REDACTED]")
				i = j
				changed = true
				continue
			}
		}
		b.WriteRune(textRunes[i])
		i++
	}
	if !changed {
		return text
	}
	return b.String()
}

// redactSecretPatterns replaces the integration secret, proxy credentials, auth
// headers and URL userinfo with [REDACTED] while preserving line breaks. Text
// is normalized first by its callers so removable characters cannot split a
// credential and rejoin after matching.
func redactSecretPatterns(text, token string) string {
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(secretSet, os.Getenv(key))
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
		for _, s := range secrets {
			text = replaceSecretOutsideMarkers(text, s)
		}
	}
	text = authHeaderRe.ReplaceAllString(text, "${1}: [REDACTED]")
	text = redactBareAuth(text)
	text = notionSecretRe.ReplaceAllString(text, "[REDACTED]")
	text = redactURLUserinfo(text)
	text = strings.ReplaceAll(text, "[REDACTED]]", "[REDACTED]")
	return text
}

// redactSecrets normalizes text to a single clean line and then redacts secrets.
func redactSecrets(text, token string) string {
	return redactSecretPatterns(cleanInlineText(text), token)
}

// redactSecretsMultiline normalizes multiline text (keeping line breaks) and
// then redacts secrets.
func redactSecretsMultiline(text, token string) string {
	return redactSecretPatterns(cleanMultilineText(text), token)
}

// safeNotionURL normalizes raw and returns it only when it is an https Notion
// URL without credentials, format characters or secret material. URLs carrying
// credentials or a configured secret fail closed so callers omit them.
func safeNotionURL(raw, token string) (string, bool) {
	if raw == "" || !utf8.ValidString(raw) {
		return "", false
	}
	cleaned := strings.TrimSpace(cleanInlineText(raw))
	if cleaned == "" || hasAnyFormatChar(cleaned) || strings.Contains(cleaned, `\`) {
		return "", false
	}
	for _, r := range cleaned {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return "", false
		}
	}
	if redactSecretPatterns(cleaned, token) != cleaned {
		return "", false
	}
	u, err := url.Parse(cleaned)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil || u.Port() != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return "", false
	}
	if host != "notion.so" && !strings.HasSuffix(host, ".notion.so") && !strings.HasSuffix(host, ".notion.site") {
		return "", false
	}
	if decodedURLUnsafe(u, token) {
		return "", false
	}
	u.Scheme = "https"
	u.Host = host
	out := u.String()
	if !strings.HasPrefix(out, "https://") || utf8.RuneCountInString(out) > wire.StringMost || wire.CheckHTTPS(out, "link") != nil {
		return "", false
	}
	if redactSecretPatterns(out, token) != out {
		return "", false
	}
	return out, true
}

// decodedURLUnsafe reports whether the decoded path, query or fragment of u
// carries format/control characters, whitespace, a backslash or secret
// material that percent-encoding hid from the literal checks.
func decodedURLUnsafe(u *url.URL, token string) bool {
	parts := []string{u.Path, u.Fragment}
	if q, err := url.PathUnescape(u.RawQuery); err == nil {
		parts = append(parts, q)
	} else {
		parts = append(parts, u.RawQuery)
	}
	for _, part := range parts {
		if part == "" {
			continue
		}
		if strings.Contains(part, `\`) || hasAnyFormatChar(part) {
			return true
		}
		for _, r := range part {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return true
			}
		}
		if redactSecretPatterns(part, token) != part {
			return true
		}
	}
	return false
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
