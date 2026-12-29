package main

import (
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// proxyEnvVars are the standard proxy variables whose credentials must never
// appear in rendered knowledge content or tool output.
var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

const redactionMarker = "[REDACTED]"

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators). ZWNJ and ZWJ stay because they are part
// of legitimate Persian, Indic and emoji text.
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x200C, r == 0x200D:
		// ZWNJ and ZWJ are part of legitimate Persian, Indic and emoji text.
		return false
	case unicode.Is(unicode.Cf, r):
		return true
	case r >= 0x180B && r <= 0x180D, r == 0x180F:
		// Mongolian free variation selectors render as nothing on their own.
		return true
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF:
		// Variation selectors render as nothing on their own.
		return true
	default:
		return false
	}
}

// cleanInlineText normalizes text for one-line display: invalid UTF-8 is
// dropped, control characters, BiDi overrides and invisible format characters
// are removed, and line breaks and tabs become spaces. Callers trim if needed.
func cleanInlineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case isLineSeparator(r) || r == '\t' || unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanMultilineText normalizes text while keeping line breaks: invalid UTF-8
// is dropped, control characters, BiDi overrides and invisible format
// characters are removed, and every line separator becomes a newline.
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
		case r == '\n' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			return '\n'
		case r == '\t':
			return '\t'
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// hasVisibleRune reports whether a cleaned value contains a rune a person can
// see, rejecting values made only of whitespace, controls or invisible formats.
func hasVisibleRune(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) && !isInvisibleFormat(r) && !unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// hasRedactionMarker reports whether s already contains the redaction marker.
func hasRedactionMarker(s string) bool {
	return strings.Contains(strings.ToUpper(s), redactionMarker)
}

// collectSecretVariants registers a secret and its URL-escaped spellings so
// redaction also covers query and path encodings of the same value.
func collectSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	add := func(v string) {
		if v == "" {
			return
		}
		dst[v] = struct{}{}
		if q := url.QueryEscape(v); q != "" {
			dst[q] = struct{}{}
		}
		if p := url.PathEscape(v); p != "" {
			dst[p] = struct{}{}
		}
	}
	add(s)
	if clean := cleanInlineText(s); clean != s && clean != "" {
		add(clean)
	}
	if clean := cleanMultilineText(s); clean != s && clean != "" {
		add(clean)
	}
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
			collectSecretVariants(dst, auth)
			if user, pass, ok := strings.Cut(auth, ":"); ok {
				collectSecretVariants(dst, user)
				collectSecretVariants(dst, pass)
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
		collectSecretVariants(dst, ui)
		if user, pass, ok := strings.Cut(ui, ":"); ok {
			collectSecretVariants(dst, user)
			collectSecretVariants(dst, pass)
		}
	}
	collectSecretVariants(dst, u.User.Username())
	if pw, ok := u.User.Password(); ok {
		collectSecretVariants(dst, pw)
	}
}

// chooseRedactionMarker picks a marker that contains none of the secrets, so
// replacing a secret never corrupts an inserted marker.
func chooseRedactionMarker(secrets []string) string {
	for _, candidate := range []string{redactionMarker, "***", "###", "~~~"} {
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
	return redactionMarker
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// percentEncodedPattern compiles a matcher for a percent-encoded secret whose
// hex digits after '%' match case-insensitively (ab%2fcd and ab%2Fcd alike).
func percentEncodedPattern(encoded string) (*regexp.Regexp, bool) {
	if !strings.Contains(encoded, "%") {
		return nil, false
	}
	var b strings.Builder
	for i := 0; i < len(encoded); {
		if encoded[i] == '%' && i+2 < len(encoded) && isHexDigit(encoded[i+1]) && isHexDigit(encoded[i+2]) {
			b.WriteString("(?i:%")
			b.WriteString(encoded[i+1 : i+3])
			b.WriteString(")")
			i += 3
			continue
		}
		r, size := utf8.DecodeRuneInString(encoded[i:])
		b.WriteString(regexp.QuoteMeta(string(r)))
		i += size
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, false
	}
	return re, true
}

type redactionSpan struct {
	start, end int
}

// collectSecretSpans finds every occurrence of the explicit known secrets in
// text, including percent-encoded spellings whose two hex digits after '%'
// match case-insensitively.
func collectSecretSpans(text string, secrets []string, spans []redactionSpan) []redactionSpan {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if strings.Contains(s, "%") {
			if re, ok := percentEncodedPattern(s); ok {
				for _, loc := range re.FindAllStringIndex(text, -1) {
					if loc[1] > loc[0] {
						spans = append(spans, redactionSpan{loc[0], loc[1]})
					}
				}
			}
		}
		for pos := 0; pos < len(text); {
			idx := strings.Index(text[pos:], s)
			if idx < 0 {
				break
			}
			start := pos + idx
			spans = append(spans, redactionSpan{start, start + len(s)})
			pos = start + len(s)
		}
	}
	return spans
}

// mergeRedactionSpans sorts collected spans and merges overlapping or
// adjacent intervals so every source is replaced in one pass.
func mergeRedactionSpans(spans []redactionSpan) []redactionSpan {
	if len(spans) == 0 {
		return nil
	}
	sorted := append([]redactionSpan(nil), spans...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		return sorted[i].end < sorted[j].end
	})
	out := make([]redactionSpan, 0, len(sorted))
	for _, sp := range sorted {
		if sp.start >= sp.end {
			continue
		}
		if len(out) > 0 && sp.start <= out[len(out)-1].end {
			if sp.end > out[len(out)-1].end {
				out[len(out)-1].end = sp.end
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

// applyRedactionSpans replaces each merged interval with marker in one pass.
func applyRedactionSpans(text, marker string, spans []redactionSpan) string {
	merged := mergeRedactionSpans(spans)
	if len(merged) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, sp := range merged {
		if sp.start < last || sp.end > len(text) {
			continue
		}
		b.WriteString(text[last:sp.start])
		b.WriteString(marker)
		last = sp.end
	}
	b.WriteString(text[last:])
	return b.String()
}

func matchAuthHeaderName(text string, i int) int {
	for _, name := range []string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"} {
		if hasASCIIFoldPrefixAt(text, i, name) {
			end := i + len(name)
			if end == len(text) || !isASCIIWordByte(text[end]) {
				return end
			}
		}
	}
	return 0
}

func skipSpacesTabs(text string, i int) int {
	for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
		i++
	}
	return i
}

func hasRedactionMarkerPrefix(text string) bool {
	return strings.HasPrefix(strings.ToUpper(text), redactionMarker)
}

// collectAuthHeaderSpans records the whole value of each auth header so
// multi-parameter schemes such as Digest, Negotiate and AWS4-HMAC-SHA256 are
// covered without depending on the scheme name. Line breaks and indentation
// before a next-line value stay outside the span.
func collectAuthHeaderSpans(text string, spans []redactionSpan) []redactionSpan {
	for i := 0; i < len(text); {
		if i == 0 || !isASCIIWordByte(text[i-1]) {
			if nameEnd := matchAuthHeaderName(text, i); nameEnd > 0 {
				k := skipSpacesTabs(text, nameEnd)
				if k < len(text) && text[k] == ':' {
					k = skipSpacesTabs(text, k+1)
					if k < len(text) && (text[k] == '\n' || text[k] == '\r') {
						nlEnd := k
						for nlEnd < len(text) && (text[nlEnd] == '\n' || text[nlEnd] == '\r' || text[nlEnd] == ' ' || text[nlEnd] == '\t') {
							nlEnd++
						}
						valEnd := nlEnd
						for valEnd < len(text) && text[valEnd] != '\n' && text[valEnd] != '\r' {
							valEnd++
						}
						if valEnd > nlEnd {
							spans = append(spans, redactionSpan{nlEnd, valEnd})
						}
						i = valEnd
						continue
					}
					if k >= len(text) || text[k] == '\n' || text[k] == '\r' {
						i = k
						continue
					}
					valStart := k
					valEnd := valStart
					for valEnd < len(text) && text[valEnd] != '\n' && text[valEnd] != '\r' {
						if strings.HasPrefix(text[valEnd:], " | ") {
							break
						}
						valEnd++
					}
					if valEnd > valStart {
						spans = append(spans, redactionSpan{valStart, valEnd})
					}
					i = valEnd
					continue
				}
			}
		}
		i++
	}
	return spans
}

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

func isBareTokenTerminator(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ',', ';', ')', ']', '"', '\'':
		return true
	default:
		return false
	}
}

// looksLikeCredentialToken reports whether one bare token has the shape of a
// credential: it carries a digit or symbol, or it is a long random string.
// Ordinary prose words such as "setup" or "instructions" stay untouched.
func looksLikeCredentialToken(token string) bool {
	if token == "" {
		return false
	}
	core := token
	if n := len(core); n > 1 {
		if trimmed := strings.TrimRight(core, ".,;:!?"); trimmed != "" {
			core = trimmed
		}
	}
	if core == "" {
		return false
	}
	hasDigit, hasSymbol, hasUpper, hasLower := false, false, false, false
	transitions := 0
	prevUpper, prevLower := false, false
	for _, r := range core {
		isUpper, isLower := false, false
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case r >= 'A' && r <= 'Z':
			hasUpper, isUpper = true, true
		case r >= 'a' && r <= 'z':
			hasLower, isLower = true, true
		case unicode.IsLetter(r):
			if unicode.IsUpper(r) {
				hasUpper, isUpper = true, true
			} else {
				hasLower, isLower = true, true
			}
		case unicode.IsSpace(r):
		default:
			hasSymbol = true
		}
		if isUpper && prevLower || isLower && prevUpper {
			transitions++
		}
		if isUpper || isLower {
			prevUpper, prevLower = isUpper, isLower
		}
	}
	if hasDigit || hasSymbol {
		return true
	}
	n := utf8.RuneCountInString(core)
	if n >= 16 {
		return true
	}
	// A short Base64-like random token mixes case repeatedly; ordinary Title
	// Case prose (Authentication, Credentials) switches case once.
	return n >= 8 && hasUpper && hasLower && transitions >= 3
}

// collectBareSchemeSpans records the single credential-shaped token that
// immediately follows a bare Bearer or Basic keyword. It never consumes the
// rest of the line or ordinary prose.
func collectBareSchemeSpans(text, scheme string, spans []redactionSpan) []redactionSpan {
	for i := 0; i < len(text); {
		if i == 0 || !isASCIIWordByte(text[i-1]) {
			if hasASCIIFoldPrefixAt(text, i, scheme) {
				j := i + len(scheme)
				k := j
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				if k > j {
					tokenStart := k
					tokenEnd := tokenStart
					candidate := ""
					if tokenStart < len(text) && (text[tokenStart] == '"' || text[tokenStart] == '\'') {
						quote := text[tokenStart]
						e := tokenStart + 1
						for e < len(text) && text[e] != quote && text[e] != '\r' && text[e] != '\n' {
							e++
						}
						candidate = text[tokenStart+1 : e]
						tokenEnd = e
						if e < len(text) && text[e] == quote {
							tokenEnd = e + 1
						}
					} else {
						e := tokenStart
						for e < len(text) && !isBareTokenTerminator(text[e]) {
							e++
						}
						candidate = text[tokenStart:e]
						tokenEnd = e
					}
					alreadyRedacted := strings.HasPrefix(strings.ToUpper(candidate), redactionMarker) ||
						strings.HasPrefix(strings.ToUpper(text[tokenStart:]), redactionMarker)
					if !alreadyRedacted && tokenEnd > tokenStart && looksLikeCredentialToken(candidate) {
						spans = append(spans, redactionSpan{tokenStart, tokenEnd})
						i = tokenEnd
						continue
					}
				}
			}
		}
		i++
	}
	return spans
}

func isURLAuthorityTerminator(b byte) bool {
	// Comma, semicolon, parentheses, brackets and apostrophes are legal
	// sub-delims in userinfo, so only URL delimiters and whitespace end the
	// authority scan. A backslash does not end it, so an obfuscated authority
	// such as https://user:pass@host\@evil still redacts to the last '@'.
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'', '<', '>':
		return true
	default:
		return false
	}
}

// collectURLUserinfoSpans records the non-empty userinfo (user:pass before
// '@') of every URL authority. Only the authority segment is inspected, so a
// plain link such as https://medium.com/@alice/post stays untouched, and an
// authority with '@' at position 0 has empty userinfo and is left alone.
func collectURLUserinfoSpans(text string, spans []redactionSpan) []redactionSpan {
	i := 0
	for i < len(text) {
		rel := strings.Index(text[i:], "://")
		if rel < 0 {
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(text) && !isURLAuthorityTerminator(text[authEnd]) {
			if text[authEnd] == ':' && strings.HasPrefix(text[authEnd:], "://") {
				// Another URL starts here without a delimiter; stop so its
				// own authority is scanned instead of being consumed.
				break
			}
			authEnd++
		}
		authority := text[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at > 0 {
			spans = append(spans, redactionSpan{authStart, authStart + at})
		}
		i = authEnd
	}
	return spans
}

// replaceAuthHeader applies the auth header value intervals to text.
func replaceAuthHeader(text, marker string) string {
	return applyRedactionSpans(text, marker, collectAuthHeaderSpans(text, nil))
}

// replaceBareScheme applies the bare Bearer/Basic credential intervals to text.
func replaceBareScheme(text, scheme, marker string) string {
	return applyRedactionSpans(text, marker, collectBareSchemeSpans(text, scheme, nil))
}

// redactURLUserinfo applies the non-empty URL userinfo intervals to text.
func redactURLUserinfo(text, marker string) string {
	return applyRedactionSpans(text, marker, collectURLUserinfoSpans(text, nil))
}

// replacePercentEncodedFoldHex replaces every spelling of a percent-encoded
// secret, matching the two hex digits after each '%' case-insensitively.
func replacePercentEncodedFoldHex(text, encoded, marker string) string {
	if re, ok := percentEncodedPattern(encoded); ok {
		return re.ReplaceAllLiteralString(text, marker)
	}
	return strings.ReplaceAll(text, encoded, marker)
}

// redactText normalizes text first, then collects every explicit known
// credential, auth header value, bare Bearer/Basic credential token and URL
// userinfo interval on that same normalized text, merges overlapping or
// adjacent intervals and replaces them once.
func redactText(text, token string, singleLine bool) string {
	if text == "" {
		return ""
	}
	if singleLine {
		text = cleanInlineText(text)
	} else {
		text = cleanMultilineText(text)
	}
	secretSet := map[string]struct{}{}
	collectSecretVariants(secretSet, token)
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
	var spans []redactionSpan
	spans = collectSecretSpans(text, secrets, spans)
	spans = collectAuthHeaderSpans(text, spans)
	spans = collectBareSchemeSpans(text, "bearer", spans)
	spans = collectBareSchemeSpans(text, "basic", spans)
	spans = collectURLUserinfoSpans(text, spans)
	return applyRedactionSpans(text, marker, spans)
}

// redactSecrets removes credentials from one-line error or status text after
// normalizing control, BiDi and invisible format characters.
func redactSecrets(text, token string) string {
	return strings.TrimSpace(redactText(text, token, true))
}

// redactMultiline removes credentials from content while keeping its line
// breaks, normalizing control, BiDi and invisible format characters first.
func redactMultiline(raw, token string) string {
	return redactText(raw, token, false)
}

// redactInline normalizes and redacts one-line display text and trims it.
func redactInline(raw, token string) string {
	return strings.TrimSpace(redactText(raw, token, true))
}

// containsCredential reports whether redacting s would change it, meaning it
// carries the API key, a proxy credential, an auth header or URL userinfo.
func containsCredential(s, token string) bool {
	clean := strings.TrimSpace(cleanInlineText(s))
	return clean != "" && redactText(clean, token, true) != clean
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
