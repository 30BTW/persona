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

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

// isInvisibleFormat reports BiDi overrides and invisible format characters:
// every Unicode Cf format character (zero-width space, BOM, joiners, tags,
// interlinear annotations), plus invisible combining and variation selectors.
// Removing them all before redaction prevents a hidden character from splitting
// a credential or a keyword.
func isInvisibleFormat(r rune) bool {
	if isBidiControl(r) || unicode.Is(unicode.Cf, r) {
		return true
	}
	switch {
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5:
		return true
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	case r >= 0xE0100 && r <= 0xE01EF:
		return true
	default:
		return false
	}
}

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters, and turns line breaks and tabs into spaces so the value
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
		case isLineSeparator(r) || unicode.IsControl(r):
			return ' '
		case isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanMultilineText removes control characters, BiDi overrides and invisible
// format characters while keeping line breaks so Markdown stays line-oriented.
func cleanMultilineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			b.WriteByte('\n')
		case unicode.IsControl(r):
			b.WriteByte(' ')
		case isInvisibleFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func cleanSingleLine(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

func redactInline(raw, token string) string {
	return strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
}

func redactMultiline(raw, token string) string {
	return redactSecrets(cleanMultilineText(raw), token)
}

var (
	authHeaderRe         = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key|X-Auth-Token)([ \t]*:[ \t]*)([^\r\n]+)`)
	authHeaderNextLineRe = regexp.MustCompile(`(?i)\b(Proxy-Authorization|Authorization|X-API-Key|X-Auth-Token)([ \t]*:[ \t]*)(?:(?:Bearer|Basic|Token|Digest|Negotiate)[ \t]*)?\n([ \t]*)([^\n]+)`)
)

// redactionRange is one half-open byte interval [start, end) to replace.
type redactionRange struct {
	start int
	end   int
}

func addRedactionRange(dst *[]redactionRange, start, end, textLen int) {
	if start < 0 || end <= start || end > textLen {
		return
	}
	*dst = append(*dst, redactionRange{start: start, end: end})
}

func mergeRedactionRanges(ranges []redactionRange) []redactionRange {
	if len(ranges) <= 1 {
		return ranges
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].start != ranges[j].start {
			return ranges[i].start < ranges[j].start
		}
		return ranges[i].end < ranges[j].end
	})
	out := make([]redactionRange, 0, len(ranges))
	for _, r := range ranges {
		if r.end <= r.start {
			continue
		}
		if len(out) == 0 || r.start > out[len(out)-1].end {
			out = append(out, r)
			continue
		}
		if r.end > out[len(out)-1].end {
			out[len(out)-1].end = r.end
		}
	}
	return out
}

func applyRedactionRanges(text string, ranges []redactionRange, marker string) string {
	if len(ranges) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for _, r := range ranges {
		if r.start > len(text) {
			break
		}
		if r.start > pos {
			b.WriteString(text[pos:r.start])
		}
		b.WriteString(marker)
		if r.end > pos {
			pos = r.end
		}
	}
	if pos < len(text) {
		b.WriteString(text[pos:])
	}
	return b.String()
}

// collectAuthHeaderRanges collects the value ranges of auth headers, including
// a header whose value sits on the next line, while keeping names, separators
// and line breaks.
func collectAuthHeaderRanges(text string, dst *[]redactionRange) {
	for _, loc := range authHeaderRe.FindAllStringSubmatchIndex(text, -1) {
		if len(loc) >= 8 {
			addRedactionRange(dst, loc[6], loc[7], len(text))
		}
	}
	for _, loc := range authHeaderNextLineRe.FindAllStringSubmatchIndex(text, -1) {
		if len(loc) >= 10 && strings.TrimSpace(text[loc[8]:loc[9]]) != "" {
			addRedactionRange(dst, loc[8], loc[9], len(text))
		}
	}
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// isCredentialToken reports whether tok looks like a single credential rather
// than an ordinary prose word such as "setup", "instructions", "JavaScript" or
// "README.md".
func isCredentialToken(tok string) bool {
	if len(tok) < 8 || len(tok) > 4096 {
		return false
	}
	var upper, lower, digit, strongSymbol, weakSymbol, otherSymbol int
	pureLetters := true
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
		switch {
		case c >= 'A' && c <= 'Z':
			upper++
		case c >= 'a' && c <= 'z':
			lower++
		case c >= '0' && c <= '9':
			digit++
			pureLetters = false
		case c == '_', c == '=', c == '+', c == '/', c == '~', c == ':':
			strongSymbol++
			pureLetters = false
		case c == '.', c == '-':
			weakSymbol++
			pureLetters = false
		default:
			otherSymbol++
			pureLetters = false
		}
	}
	startsAlnum := (tok[0] >= 'A' && tok[0] <= 'Z') || (tok[0] >= 'a' && tok[0] <= 'z') || (tok[0] >= '0' && tok[0] <= '9')
	if strings.HasSuffix(tok, "=") && upper+lower+digit >= 4 {
		return true
	}
	if strongSymbol > 0 && (digit > 0 || upper > 0 || lower > 0) {
		return true
	}
	if digit >= 4 {
		return true
	}
	if digit > 0 && (upper > 0 || lower > 0) {
		return true
	}
	if weakSymbol > 0 && len(tok) >= 12 && upper+lower+digit >= 8 {
		return true
	}
	if otherSymbol > 0 && startsAlnum && len(tok) >= 8 && upper+lower+digit > 0 {
		return true
	}
	// Pure-letter mixed-case opaque tokens (base64 of user:pass) carry at least
	// two uppercase letters and are long enough not to be technical prose words.
	if pureLetters && upper >= 2 && lower >= 2 && len(tok) >= 12 {
		return true
	}
	// Long alphabetic runs are opaque tokens rather than short prose words.
	if pureLetters && upper+lower >= 16 {
		return true
	}
	return false
}

func trimTokenSentencePunct(tok string) string {
	return strings.TrimRight(tok, ".,;:!?)]}>\"'")
}

// collectBareSchemeRanges collects the single credential-shaped token
// immediately after a bare Bearer or Basic keyword. It never crosses a line
// break, never swallows the rest of a line, and leaves prose such as
// "Basic setup instructions" unchanged.
func collectBareSchemeRanges(text string, dst *[]redactionRange) {
	for i := 0; i < len(text); {
		if i == 0 || !isWordByte(text[i-1]) {
			kw := 0
			switch {
			case hasASCIIFoldPrefix(text, i, "bearer"):
				kw = len("bearer")
			case hasASCIIFoldPrefix(text, i, "basic"):
				kw = len("basic")
			}
			if kw > 0 {
				k := i + kw
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				if k > i+kw && k < len(text) {
					if text[k] == '"' || text[k] == '\'' {
						quote := text[k]
						end := k + 1
						for end < len(text) && text[end] != quote && text[end] != '\n' && text[end] != '\r' {
							end++
						}
						if end < len(text) && text[end] == quote && isCredentialToken(text[k+1:end]) {
							addRedactionRange(dst, k+1, end, len(text))
							i = end + 1
							continue
						}
					} else {
						end := k
						for end < len(text) && text[end] != ' ' && text[end] != '\t' && text[end] != '\n' && text[end] != '\r' {
							end++
						}
						tok := trimTokenSentencePunct(text[k:end])
						if tok != "" && isCredentialToken(tok) {
							addRedactionRange(dst, k, k+len(tok), len(text))
							i = k + len(tok)
							continue
						}
					}
				}
			}
		}
		i++
	}
}

func hasASCIIFoldPrefix(s string, pos int, lowerPrefix string) bool {
	if pos < 0 || pos+len(lowerPrefix) > len(s) {
		return false
	}
	for i := 0; i < len(lowerPrefix); i++ {
		c := s[pos+i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}

func isProtocolRelativeDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '(', '[', '{', '<', ',', ';', '=', '"', '\'':
		return true
	default:
		return false
	}
}

// urlUserinfoRanges collects the non-empty userinfo (user:pass) ranges in URL
// authorities only, including protocol-relative //authority URLs. The authority
// scan may cross a backslash but never crosses /, ? or #, so ordinary links
// with @ in their path or query are left untouched. An empty userinfo (@host)
// is skipped.
func urlUserinfoRanges(text string) []redactionRange {
	var ranges []redactionRange
	for i := 0; i < len(text); {
		authStart := -1
		switch {
		case strings.HasPrefix(text[i:], "://"):
			authStart = i + 3
		case strings.HasPrefix(text[i:], "//") && (i == 0 || isProtocolRelativeDelim(text[i-1])):
			authStart = i + 2
		}
		if authStart >= 0 {
			authEnd := authStart
			for authEnd < len(text) {
				c := text[authEnd]
				if isURLAuthorityStop(c) {
					break
				}
				if (c == ',' || c == ';') && !strings.ContainsAny(text[authStart:authEnd], ":@") {
					break
				}
				if c == ':' && strings.HasPrefix(text[authEnd:], "://") {
					break
				}
				authEnd++
			}
			authority := text[authStart:authEnd]
			if at := strings.LastIndexByte(authority, '@'); at > 0 {
				addRedactionRange(&ranges, authStart, authStart+at, len(text))
			}
			i = authEnd
			continue
		}
		i++
	}
	return ranges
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

// collectProxyURLSecrets records the credentials embedded in a proxy URL,
// including the raw authority text and each user/password part.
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
			dst[auth] = struct{}{}
			if user, pass, ok := strings.Cut(auth, ":"); ok {
				if user != "" {
					addSecretVariants(dst, user)
				}
				if pass != "" {
					addSecretVariants(dst, pass)
				}
			} else {
				addSecretVariants(dst, auth)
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
				addSecretVariants(dst, user)
			}
			if pass != "" {
				addSecretVariants(dst, pass)
			}
		}
	}
	addSecretVariants(dst, u.User.Username())
	if pw, ok := u.User.Password(); ok {
		addSecretVariants(dst, pw)
	}
}

type secretVariant struct {
	raw  string
	re   *regexp.Regexp
	size int
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func writeHexClass(b *strings.Builder, c byte) {
	switch {
	case c >= '0' && c <= '9':
		b.WriteByte(c)
	case c >= 'a' && c <= 'f':
		b.WriteByte('[')
		b.WriteByte(c - 'a' + 'A')
		b.WriteByte(c)
		b.WriteByte(']')
	case c >= 'A' && c <= 'F':
		b.WriteByte('[')
		b.WriteByte(c)
		b.WriteByte(c - 'A' + 'a')
		b.WriteByte(']')
	default:
		b.WriteString(regexp.QuoteMeta(string(c)))
	}
}

// escapedCredentialRegexp builds a regexp for a percent-encoded credential
// whose hex digits after % match in either letter case.
func escapedCredentialRegexp(escaped string) *regexp.Regexp {
	var b strings.Builder
	for i := 0; i < len(escaped); i++ {
		if escaped[i] == '%' && i+2 < len(escaped) && isHexDigit(escaped[i+1]) && isHexDigit(escaped[i+2]) {
			b.WriteByte('%')
			writeHexClass(&b, escaped[i+1])
			writeHexClass(&b, escaped[i+2])
			i += 2
			continue
		}
		b.WriteString(regexp.QuoteMeta(string(escaped[i])))
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

func buildSecretVariants(secrets map[string]struct{}) []secretVariant {
	var variants []secretVariant
	seenRaw := map[string]bool{}
	seenRe := map[string]bool{}
	addRaw := func(s string) {
		if s == "" || seenRaw[s] {
			return
		}
		seenRaw[s] = true
		variants = append(variants, secretVariant{raw: s, size: len(s)})
	}
	addRegexp := func(encoded string) {
		if encoded == "" || seenRe[encoded] {
			return
		}
		re := escapedCredentialRegexp(encoded)
		if re == nil {
			return
		}
		seenRe[encoded] = true
		variants = append(variants, secretVariant{re: re, size: len(encoded)})
	}
	ordered := make([]string, 0, len(secrets))
	for s := range secrets {
		if s != "" {
			ordered = append(ordered, s)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	for _, s := range ordered {
		addRaw(s)
		if q := url.QueryEscape(s); q != "" && q != s {
			addRegexp(q)
		}
		if p := url.PathEscape(s); p != "" && p != s {
			addRegexp(p)
		}
	}
	sort.Slice(variants, func(i, j int) bool {
		if variants[i].size != variants[j].size {
			return variants[i].size > variants[j].size
		}
		if variants[i].raw != "" || variants[j].raw != "" {
			return variants[i].raw < variants[j].raw
		}
		return variants[i].re.String() < variants[j].re.String()
	})
	return variants
}

func chooseRedactionMarker(variants []secretVariant, secrets map[string]struct{}) string {
	for _, candidate := range []string{"[REDACTED]", "***", "###", "~~~"} {
		ok := true
		for s := range secrets {
			if s != "" && strings.Contains(candidate, s) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for _, v := range variants {
			if v.re != nil && v.re.MatchString(candidate) {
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

func collectSecretRanges(text string, variants []secretVariant, dst *[]redactionRange) {
	for _, v := range variants {
		if v.re != nil {
			for _, loc := range v.re.FindAllStringIndex(text, -1) {
				addRedactionRange(dst, loc[0], loc[1], len(text))
			}
			continue
		}
		if v.raw == "" {
			continue
		}
		start := 0
		for start <= len(text) {
			idx := strings.Index(text[start:], v.raw)
			if idx < 0 {
				break
			}
			begin := start + idx
			addRedactionRange(dst, begin, begin+len(v.raw), len(text))
			start = begin + len(v.raw)
		}
	}
}

// redactSecrets normalizes text first (removing controls, BiDi overrides, U+200B
// and invisible format characters), then collects every redaction interval
// independently on that same normalized text: known credentials and their
// percent-encoded spellings with either hex case, auth header values including
// next-line values, single credential-shaped Bearer/Basic tokens, and non-empty
// URL authority userinfo. Overlapping and adjacent intervals are merged and
// replaced once with the marker, so replacing a short or keyword-like secret
// never hides another credential from detection.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	text = cleanMultilineText(text)
	secrets := map[string]struct{}{}
	addSecretVariants(secrets, token)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(secrets, os.Getenv(key))
	}
	variants := buildSecretVariants(secrets)
	marker := chooseRedactionMarker(variants, secrets)
	var ranges []redactionRange
	collectSecretRanges(text, variants, &ranges)
	collectAuthHeaderRanges(text, &ranges)
	collectBareSchemeRanges(text, &ranges)
	ranges = append(ranges, urlUserinfoRanges(text)...)
	ranges = mergeRedactionRanges(ranges)
	return applyRedactionRanges(text, ranges, marker)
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
