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

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

type redactRange struct {
	start, end int
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func isVariationSelector(r rune) bool {
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF)
}

// isInvisibleFormat reports characters that render as nothing or as a
// formatting control: BiDi overrides, zero-width space, BOM, soft hyphen,
// word joiner, invisible math operators, variation selectors and every
// Unicode format character. Removing them before redaction stops a secret
// from being split with invisible runes to evade detection.
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x00AD, r == 0x034F, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	case isVariationSelector(r):
		return true
	default:
		return unicode.Is(unicode.Cf, r)
	}
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func hasUnsafeInlineChar(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r)
}

// normalizeMultilineText cleans a text before redaction while preserving line
// breaks, so multiline notes and highlights stay readable. Control characters,
// BiDi overrides, invisible format characters and variation selectors are
// removed; CRLF, lone CR and Unicode line separators become LF and tabs become
// spaces.
func normalizeMultilineText(s string) string {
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

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters and turns line breaks and tabs into spaces so a value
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

func redactInline(raw, token string) string {
	return strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
}

func redactMultiline(raw, token string) string {
	return redactSecrets(cleanMultilineText(raw), token)
}

func cleanMultilineText(s string) string {
	return normalizeMultilineText(s)
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiFoldPrefixAt(s string, pos int, lowerPrefix string) bool {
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

func isHeaderBoundaryByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isURLAuthorityTerminator(b byte) bool {
	// Comma, semicolon, parentheses, brackets and apostrophes are legal
	// sub-delims in userinfo, so only URL delimiters and whitespace end the
	// authority scan. Never look for @ past /, ? or #.
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"':
		return true
	default:
		return false
	}
}

// urlUserinfoRanges returns the byte ranges of non-empty URL authority
// userinfo (user:pass before @). An @ in a path such as
// https://medium.com/@alice/post is never inside the authority scan.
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
		if authEnd == i {
			i++
		} else {
			i = authEnd
		}
	}
	return out
}

func mergeRedactRanges(ranges []redactRange) []redactRange {
	if len(ranges) == 0 {
		return nil
	}
	valid := ranges[:0]
	for _, r := range ranges {
		if r.start >= r.end {
			continue
		}
		valid = append(valid, r)
	}
	if len(valid) == 0 {
		return nil
	}
	ranges = valid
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

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func asciiUpperHex(b byte) byte {
	if b >= 'a' && b <= 'f' {
		return b - ('a' - 'A')
	}
	return b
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

func isSecretWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func shortSecretMatchRanges(text, secret string) []redactRange {
	var out []redactRange
	for pos := 0; pos <= len(text)-len(secret); {
		rel := strings.Index(text[pos:], secret)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(secret)
		prevOK, nextOK := true, true
		if start > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:start]); isSecretWordRune(r) {
				prevOK = false
			}
		}
		if end < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[end:]); isSecretWordRune(r) {
				nextOK = false
			}
		}
		if prevOK && nextOK {
			out = append(out, redactRange{start, end})
			pos = end
		} else {
			pos = start + 1
		}
	}
	return out
}

func isSecretSeparatorRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || isInvisibleFormat(r)
}

func longSecretMatchRanges(text, secret string) []redactRange {
	secretRunes := []rune(secret)
	if len(secretRunes) == 0 {
		return nil
	}
	var out []redactRange
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if size == 0 {
			break
		}
		if isSecretSeparatorRune(r) {
			i += size
			continue
		}
		if end, ok := matchLongSecretAt(text, i, secretRunes); ok {
			out = append(out, redactRange{i, end})
			i = end
			continue
		}
		i += size
	}
	return out
}

// matchLongSecretAt matches secretRunes starting at text[start], skipping
// whitespace and invisible format characters in the text between matched
// runes. Separator runes that belong to the secret itself must match
// literally, so a secret containing an invisible character never matches the
// shorter normalized word. It returns the byte offset just past the last
// matched rune.
func matchLongSecretAt(text string, start int, secretRunes []rune) (int, bool) {
	t := start
	for _, want := range secretRunes {
		if !isSecretSeparatorRune(want) {
			for t < len(text) {
				r, size := utf8.DecodeRuneInString(text[t:])
				if size == 0 {
					return 0, false
				}
				if isSecretSeparatorRune(r) {
					t += size
					continue
				}
				break
			}
		}
		if t >= len(text) {
			return 0, false
		}
		r, size := utf8.DecodeRuneInString(text[t:])
		if size == 0 || r != want {
			return 0, false
		}
		t += size
	}
	if t <= start {
		return 0, false
	}
	return t, true
}

// secretMatchRanges finds every byte range of secret in text, matching
// percent-encoded spellings case-insensitively while keeping byte offsets
// aligned. Short secrets (fewer than 4 runes) require word boundaries so "A"
// does not replace letters inside ordinary words; longer secrets also match
// across whitespace and invisible format characters so a split credential is
// still redacted as one range.
func secretMatchRanges(text, secret string) []redactRange {
	if text == "" || secret == "" {
		return nil
	}
	normText := normalizePercentHex(text)
	normSecret := normalizePercentHex(secret)
	if len(normText) != len(text) || len(normSecret) != len(secret) {
		return nil
	}
	if utf8.RuneCountInString(normSecret) < 4 {
		return shortSecretMatchRanges(normText, normSecret)
	}
	return longSecretMatchRanges(normText, normSecret)
}

func addSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	add := func(v string) {
		if v != "" {
			dst[v] = struct{}{}
		}
	}
	add(s)
	if norm := normalizeMultilineText(s); norm != "" {
		add(norm)
	}
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	if norm := normalizeMultilineText(s); norm != "" && norm != s {
		add(url.QueryEscape(norm))
		add(url.PathEscape(norm))
	}
}

// addBoundedSecretVariants registers proxy credentials only when each raw,
// normalized or escaped spelling is at least 5 bytes, so a short password
// split with invisible characters (for example "pa<ZWSP>ss") never registers
// the common word "pass" and redacts ordinary prose or paths.
func addBoundedSecretVariants(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	add := func(v string) {
		if len(v) >= 5 {
			dst[v] = struct{}{}
		}
	}
	add(s)
	norm := normalizeMultilineText(s)
	add(norm)
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	if norm != "" && norm != s {
		add(url.QueryEscape(norm))
		add(url.PathEscape(norm))
	}
}

func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	rest := raw
	if idx := strings.Index(rest, "://"); idx >= 0 {
		rest = rest[idx+3:]
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		if auth := rest[:at]; auth != "" {
			addBoundedSecretVariants(dst, auth)
			if user, pass, ok := strings.Cut(auth, ":"); ok {
				addBoundedSecretVariants(dst, user)
				addBoundedSecretVariants(dst, pass)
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
		addBoundedSecretVariants(dst, ui)
		if user, pass, ok := strings.Cut(ui, ":"); ok {
			addBoundedSecretVariants(dst, user)
			addBoundedSecretVariants(dst, pass)
		}
	}
	addBoundedSecretVariants(dst, u.User.Username())
	if pw, ok := u.User.Password(); ok {
		addBoundedSecretVariants(dst, pw)
	}
}

func collectKnownSecrets(token string) []string {
	set := map[string]struct{}{}
	addSecretVariants(set, token)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(set, os.Getenv(key))
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// chooseRedactionMarker picks a marker containing none of the secrets, so a
// short or keyword secret such as "A", "Bearer" or "http" cannot appear in the
// inserted marker and hide inside it.
func chooseRedactionMarker(secrets []string) string {
	for _, candidate := range []string{"[REDACTED]", "***", "###", "~~~", "___"} {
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
	// No candidate survived: pick a rune absent from every secret and repeat
	// it, so no non-empty secret can be a substring of the marker.
	for r := rune(0x2588); r <= 0x25FF; r++ {
		used := false
		for _, s := range secrets {
			if s != "" && strings.ContainsRune(s, r) {
				used = true
				break
			}
		}
		if !used {
			return strings.Repeat(string(r), 3)
		}
	}
	for _, r := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789" {
		used := false
		for _, s := range secrets {
			if s != "" && strings.ContainsRune(s, r) {
				used = true
				break
			}
		}
		if !used {
			return strings.Repeat(string(r), 3)
		}
	}
	return "[REDACTED]"
}

func headerLineEnd(text string, from int) int {
	for from < len(text) && text[from] != '\n' {
		from++
	}
	return from
}

func trimRightHorizontal(s string) int {
	end := len(s)
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return end
}

func isAuthSchemeWord(word string) bool {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "token", "bearer", "basic", "digest", "negotiate":
		return true
	}
	return false
}

func isSchemeOnlyValue(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, " \t") {
		return false
	}
	return isAuthSchemeWord(value)
}

func isMultiParamScheme(value string) bool {
	value = strings.TrimSpace(value)
	if i := strings.IndexAny(value, " \t"); i >= 0 {
		value = value[:i]
	}
	switch strings.ToLower(value) {
	case "digest", "negotiate":
		return true
	}
	return false
}

// looksLikeHeaderParamLine reports whether a continuation line starts with a
// header parameter assignment such as realm="example" or nonce=abc.
func looksLikeHeaderParamLine(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '=' {
			return i > 0
		}
		if r == ' ' || r == '\t' || r == ',' || r == ';' {
			return false
		}
		if !(r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return false
		}
	}
	return false
}

// consumeIndentedContinuation covers folded continuation lines of an auth
// header. Indented lines always belong to the header value; unindented lines
// are only consumed when they look like header parameter assignments and the
// scheme allows parameters (Digest and Negotiate commonly wrap parameters).
func consumeIndentedContinuation(text string, lineEnd int, allowParam bool) ([]redactRange, int) {
	var ranges []redactRange
	pos := lineEnd
	for pos < len(text) && text[pos] == '\n' {
		next := pos + 1
		if next >= len(text) {
			break
		}
		end := headerLineEnd(text, next)
		indented := text[next] == ' ' || text[next] == '\t'
		contentStart := next
		if indented {
			for contentStart < end && (text[contentStart] == ' ' || text[contentStart] == '\t') {
				contentStart++
			}
		}
		if strings.TrimSpace(text[contentStart:end]) == "" {
			break
		}
		if !indented && (!allowParam || !looksLikeHeaderParamLine(text[contentStart:end])) {
			break
		}
		ranges = append(ranges, redactRange{contentStart, end})
		pos = end
	}
	return ranges, pos
}

// authHeaderRanges covers same-line and cross-line auth headers and their
// whole values, including Token, Bearer, Basic, Digest, Negotiate and other
// multi-parameter schemes. Only the value bytes are returned so line breaks
// stay intact.
func authHeaderRanges(text string) []redactRange {
	var out []redactRange
	keywords := []string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"}
	for i := 0; i < len(text); {
		if i > 0 && isHeaderBoundaryByte(text[i-1]) {
			i++
			continue
		}
		matched := ""
		for _, kw := range keywords {
			if asciiFoldPrefixAt(text, i, kw) {
				matched = kw
				break
			}
		}
		if matched == "" {
			i++
			continue
		}
		j := i + len(matched)
		k := j
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k >= len(text) || text[k] != ':' {
			i = j
			continue
		}
		k++
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		lineEnd := headerLineEnd(text, k)
		rawLine := text[k:lineEnd]
		trimmed := strings.TrimSpace(rawLine)
		consumedEnd := lineEnd
		if trimmed == "" || isSchemeOnlyValue(trimmed) {
			if lineEnd < len(text) && text[lineEnd] == '\n' {
				p := lineEnd + 1
				p2 := p
				for p2 < len(text) && (text[p2] == ' ' || text[p2] == '\t') {
					p2++
				}
				e2 := headerLineEnd(text, p2)
				nextVal := text[p2:e2]
				if strings.TrimSpace(nextVal) != "" {
					out = append(out, redactRange{p2, e2})
					consumedEnd = e2
					if isSchemeOnlyValue(nextVal) && e2 < len(text) && text[e2] == '\n' {
						p4 := e2 + 1
						for p4 < len(text) && (text[p4] == ' ' || text[p4] == '\t') {
							p4++
						}
						e4 := headerLineEnd(text, p4)
						if strings.TrimSpace(text[p4:e4]) != "" {
							out = append(out, redactRange{p4, e4})
							consumedEnd = e4
							e2 = e4
							nextVal = text[p4:e4]
						}
					}
					allowParam := isMultiParamScheme(trimmed) || isMultiParamScheme(nextVal) || strings.Contains(nextVal, "=")
					more, end := consumeIndentedContinuation(text, e2, allowParam)
					out = append(out, more...)
					consumedEnd = end
				} else {
					consumedEnd = e2
				}
			}
		} else {
			if end := k + trimRightHorizontal(rawLine); end > k {
				out = append(out, redactRange{k, end})
			}
			allowParam := isMultiParamScheme(trimmed) || strings.Contains(trimmed, "=")
			more, end := consumeIndentedContinuation(text, lineEnd, allowParam)
			out = append(out, more...)
			consumedEnd = end
		}
		if consumedEnd > i {
			i = consumedEnd
		} else {
			i = j
		}
	}
	return out
}

func isStrongCredentialSymbol(r rune) bool {
	switch r {
	case '_', '=', '+', '~', '@', '%', '$', '^', '&', '*', '#', '|', '\\':
		return true
	}
	return false
}

// looksLikeFileNameToken reports tokens shaped like a filename with one short
// letter extension, such as guide2.md or readme_v2.md.
func looksLikeFileNameToken(tok string) bool {
	if strings.Count(tok, ".") != 1 {
		return false
	}
	stem, ext, ok := strings.Cut(tok, ".")
	if !ok || stem == "" || ext == "" || len(ext) > 5 {
		return false
	}
	for _, r := range ext {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	for _, r := range stem {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// looksLikeJWTToken reports a three-or-more-part dotted token whose long
// base64url-like segments resemble a JWT.
func looksLikeJWTToken(tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) < 3 {
		return false
	}
	longParts, total := 0, 0
	for _, part := range parts {
		if part == "" {
			return false
		}
		total += len(part)
		if utf8.RuneCountInString(part) >= 8 {
			longParts++
		}
		for _, r := range part {
			if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
				return false
			}
		}
	}
	return longParts >= 2 && total >= 20
}

// isPaddedBase64Token reports a base64-shaped token with = padding and at
// least four alphanumeric characters.
func isPaddedBase64Token(tok string) bool {
	if !strings.HasSuffix(tok, "=") || utf8.RuneCountInString(tok) < 8 {
		return false
	}
	alnum := 0
	for _, r := range tok {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			alnum++
		case r == '+' || r == '/' || r == '_' || r == '-' || r == '=':
		default:
			return false
		}
	}
	return alnum >= 4
}

// isHexLikeToken reports a long lowercase/uppercase hexadecimal string with at
// least three distinct digits, such as a hash or API secret.
func isHexLikeToken(tok string) bool {
	if utf8.RuneCountInString(tok) < 16 {
		return false
	}
	distinct := map[rune]struct{}{}
	for _, r := range tok {
		if r >= 'A' && r <= 'F' {
			r = r - 'A' + 'a'
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
		distinct[r] = struct{}{}
	}
	return len(distinct) >= 3
}

// looksLikeYearSuffix reports a lowercase word ending in a four-digit year,
// such as report2024, which is prose rather than a credential.
func looksLikeYearSuffix(tok string) bool {
	i := len(tok)
	for i > 0 && tok[i-1] >= '0' && tok[i-1] <= '9' {
		i--
	}
	if len(tok)-i != 4 || i == 0 {
		return false
	}
	for _, r := range tok[:i] {
		if !(r >= 'a' && r <= 'z') && r != '_' && r != '-' {
			return false
		}
	}
	year := tok[i:]
	return strings.HasPrefix(year, "19") || strings.HasPrefix(year, "20")
}

// looksLikeCredentialToken accepts a single credential-shaped token after a
// bare Bearer, Basic or Token keyword using multi-feature / high-entropy
// checks. Plain prose such as "phase1", "step12", "report2024" and file names
// such as guide2.md or readme_v2.md stay untouched, while padded base64,
// mixed high-entropy strings, JWTs and long API keys are still redacted.
func looksLikeCredentialToken(tok string) bool {
	if tok == "" || len(tok) > 1<<20 || !utf8.ValidString(tok) {
		return false
	}
	if looksLikeFileNameToken(tok) {
		return false
	}
	if looksLikeJWTToken(tok) {
		return true
	}
	if isPaddedBase64Token(tok) {
		return true
	}
	if isHexLikeToken(tok) {
		return true
	}
	runes, digits, upper, lower, strong, transitions, weakPunct := 0, 0, 0, 0, 0, 0, 0
	lastCase := 0 // 1 upper, 2 lower
	for _, r := range tok {
		runes++
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsUpper(r):
			upper++
			if lastCase == 2 {
				transitions++
			}
			lastCase = 1
		case unicode.IsLower(r):
			lower++
			if lastCase == 1 {
				transitions++
			}
			lastCase = 2
		case r == '.' || r == '-':
			weakPunct++
		case isStrongCredentialSymbol(r):
			strong++
		}
	}
	letters := upper + lower
	if runes < 6 {
		return false
	}
	if digits >= 3 && letters >= 3 && !looksLikeYearSuffix(tok) {
		return true
	}
	if digits >= 6 && letters == 0 && weakPunct == 0 {
		return true
	}
	if upper >= 1 && lower >= 1 && digits >= 2 && runes >= 8 && transitions >= 2 {
		return true
	}
	if strong > 0 && runes >= 12 {
		return true
	}
	if upper >= 12 && lower == 0 && digits == 0 && strong == 0 {
		return true
	}
	if lower >= 24 && upper == 0 && digits == 0 && strong == 0 {
		return true
	}
	return upper >= 2 && lower >= 2 && runes >= 12 && transitions >= 2
}

// looksLikeQuotedCredential reports whether a quoted span after a bare scheme
// is credential-like. Quoted phrases with spaces or ordinary file names stay
// untouched.
func looksLikeQuotedCredential(content string) bool {
	if content == "" || strings.ContainsAny(content, " \t\r\n") {
		return false
	}
	if looksLikeCredentialToken(content) {
		return true
	}
	return strings.ContainsAny(content, `,;)"']`)
}

// bareSchemeRanges covers one credential-shaped token after a bare Bearer,
// Basic or Token keyword. It never crosses whitespace to swallow the rest of
// a line and leaves ordinary prose such as "Basic setup instructions",
// "Basic guide.md" and "Token notes.txt" unchanged.
func bareSchemeRanges(text string) []redactRange {
	var out []redactRange
	for i := 0; i < len(text); {
		if i > 0 && isHeaderBoundaryByte(text[i-1]) {
			i++
			continue
		}
		kwLen := 0
		for _, kw := range []string{"bearer", "basic", "token"} {
			if asciiFoldPrefixAt(text, i, kw) {
				kwLen = len(kw)
				break
			}
		}
		if kwLen == 0 {
			i++
			continue
		}
		j := i + kwLen
		k := j
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k == j || k >= len(text) || text[k] == '\n' {
			i = j
			continue
		}
		start := k
		quote := text[k]
		if quote == '"' || quote == '\'' {
			closeIdx := -1
			for p := k + 1; p < len(text) && text[p] != '\n'; p++ {
				if text[p] == quote {
					closeIdx = p
					break
				}
			}
			if closeIdx >= 0 {
				if looksLikeQuotedCredential(text[k+1 : closeIdx]) {
					out = append(out, redactRange{start, closeIdx + 1})
				}
				i = closeIdx + 1
				continue
			}
			end := k + 1
			for end < len(text) {
				c := text[end]
				if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',' || c == ';' || c == ')' || c == '"' || c == '\'' || c == ']' {
					break
				}
				end++
			}
			if looksLikeCredentialToken(text[k+1 : end]) {
				out = append(out, redactRange{start, end})
			}
			if end == k+1 {
				i = j
			} else {
				i = end
			}
			continue
		}
		end := start
		for end < len(text) {
			c := text[end]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',' || c == ';' || c == ')' || c == '"' || c == '\'' || c == ']' {
				break
			}
			end++
		}
		if looksLikeCredentialToken(text[start:end]) {
			out = append(out, redactRange{start, end})
		}
		if end == start {
			i = j
		} else {
			i = end
		}
	}
	return out
}

// redactSecrets normalizes the text, collects every redaction range against
// that same normalized text, merges overlapping or adjacent ranges and
// replaces once. Collecting all ranges before replacing keeps auth syntax
// detection intact even for short or keyword secrets such as "A", "Bearer",
// "Basic", "Token" or "http", and merging lets a punctuation-bearing secret
// after Bearer, Basic or Token cover the whole credential without a suffix.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	normalized := normalizeMultilineText(text)
	secrets := collectKnownSecrets(token)
	marker := chooseRedactionMarker(secrets)
	var ranges []redactRange
	for _, secret := range secrets {
		ranges = append(ranges, secretMatchRanges(normalized, secret)...)
	}
	ranges = append(ranges, authHeaderRanges(normalized)...)
	ranges = append(ranges, bareSchemeRanges(normalized)...)
	ranges = append(ranges, urlUserinfoRanges(normalized)...)
	return replaceRedactRanges(normalized, ranges, marker)
}

func validPortString(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

func validURLText(raw, token string) (string, *url.URL, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) || strings.Contains(trimmed, `\`) {
		return "", nil, false
	}
	if redactSecrets(trimmed, token) != trimmed {
		return "", nil, false
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || isVariationSelector(r) {
			return "", nil, false
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", nil, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "." || host == ".." || strings.Contains(host, "%") {
		return "", nil, false
	}
	if port := u.Port(); port != "" && !validPortString(port) {
		return "", nil, false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", nil, false
	}
	return trimmed, u, true
}

// safeHTTPSURL returns a normalized https URL without credentials, control or
// BiDi characters, or a URL whose text changes under redaction (meaning it
// carries the access token or another credential). Anything else fails closed.
func safeHTTPSURL(raw, token string) (string, bool) {
	trimmed, u, ok := validURLText(raw, token)
	if !ok || strings.ToLower(u.Scheme) != "https" {
		return "", false
	}
	_ = trimmed
	u.Scheme = "https"
	out := u.String()
	if !strings.HasPrefix(out, "https://") {
		return "", false
	}
	return out, true
}

// safeDisplayURL returns a trimmed http(s) URL only when it carries no
// credentials or secret that redaction would change.
func safeDisplayURL(raw, token string) (string, bool) {
	trimmed, _, ok := validURLText(raw, token)
	if !ok {
		return "", false
	}
	return trimmed, true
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
