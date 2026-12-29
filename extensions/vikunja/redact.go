package main

import (
	"context"
	"errors"
	"fmt"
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
	authHeaderSecretRe = regexp.MustCompile(`(?i)((?:proxy-)?authorization\s*[:=]\s*)[^\r\n]+`)
	apiKeySecretRe     = regexp.MustCompile(`(?i)(x-api-key\s*[:=]\s*)(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s"']+)`)
	bearerSecretRe     = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+(?:"[^"\r\n]*"?|'[^'\r\n]*'?|[^\s"']+)`)
	proxyEnvVars       = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
)

// isBiDiControl reports whether r is a Unicode bidirectional override or
// isolate control that can visually reorder surrounding text.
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
// hyphen, invisible math operators).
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

// isRemovableFormat reports whether r must be removed before secret redaction:
// control characters, BiDi overrides, invisible format characters and all
// Unicode format (Cf) characters, including joiners, so a credential split by
// removable characters cannot be reassembled and leak after redaction.
func isRemovableFormat(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) || unicode.Is(unicode.Cf, r)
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
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isLineSeparator(r) || r == '\t':
			b.WriteByte(' ')
		case isRemovableFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cleanMultilineText removes control characters, BiDi overrides and invisible
// format characters while keeping line breaks for descriptions, comments and
// the Markdown brief export.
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
		case r == '\n' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteByte(' ')
		case isRemovableFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// asciiWordAt reports whether word starts at i using ASCII case folding only.
func asciiWordAt(text string, i int, word string) bool {
	if i+len(word) > len(text) {
		return false
	}
	for j := range word {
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

// redactURLUserInfo replaces the userinfo span between scheme:// and the last
// '@' before the path, so credentials containing '@' stay hidden.
func redactURLUserInfo(text string) string {
	return redactURLUserInfoMode(text, false)
}

// redactURLUserInfoAcrossLines also removes userinfo whose username and
// password were split by a line break, but only when the pre-'@' span looks
// like user:password so a bare URL followed by a line starting with '@' or an
// email is not mangled.
func redactURLUserInfoAcrossLines(text string) string {
	return redactURLUserInfoMode(text, true)
}

func redactURLUserInfoMode(text string, allowLineBreaks bool) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' &&
				(allowLineBreaks || (text[sep] != '\n' && text[sep] != '\r')) {
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				if !allowLineBreaks || strings.Contains(text[start:start+at], ":") {
					b.WriteString(text[i : i+3])
					b.WriteString("[REDACTED]@")
					i = start + at + 1
					continue
				}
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
	if quoted := strconv.Quote(s); len(quoted) >= 2 {
		if inner := quoted[1 : len(quoted)-1]; inner != "" && inner != s {
			dst[inner] = struct{}{}
		}
	}
	if cleaned := cleanInlineText(s); cleaned != "" && cleaned != s {
		addSecretVariants(dst, cleaned)
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme, and adds long enough username and
// password components separately so short common words are not replaced.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		if rawUI := u.User.String(); rawUI != "" {
			dst[rawUI] = struct{}{}
			if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
				if len(uPart) >= 5 {
					addSecretVariants(dst, uPart)
				}
				if pPart != "" {
					addSecretVariants(dst, pPart)
				}
			}
		}
		if user := u.User.Username(); len(user) >= 5 {
			addSecretVariants(dst, user)
		}
		if pass, ok := u.User.Password(); ok && pass != "" {
			addSecretVariants(dst, pass)
		}
	}
	rest := raw
	if idx := strings.Index(rest, "://"); idx >= 0 {
		rest = rest[idx+3:]
	}
	if end := strings.IndexAny(rest, "/?# \t\r\n\"'"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at > 0 {
		auth := rest[:at]
		if auth != "" {
			dst[auth] = struct{}{}
			if uPart, pPart, ok := strings.Cut(auth, ":"); ok {
				if len(uPart) >= 5 {
					addSecretVariants(dst, uPart)
				}
				if pPart != "" {
					addSecretVariants(dst, pPart)
				}
			}
		}
	}
}

func secretMatchSkip(r rune) bool {
	return unicode.IsSpace(r) || isRemovableFormat(r)
}

func flattenSecretRunes(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if !secretMatchSkip(r) {
			out = append(out, r)
		}
	}
	return out
}

func secretPrefixFunction(p []rune) []int {
	pi := make([]int, len(p))
	for i := 1; i < len(p); i++ {
		j := pi[i-1]
		for j > 0 && p[i] != p[j] {
			j = pi[j-1]
		}
		if p[i] == p[j] {
			j++
		}
		pi[i] = j
	}
	return pi
}

const minCrossSeparatorSecretRunes = 4

func markerSpans(text string) [][2]int {
	var out [][2]int
	for pos := 0; pos < len(text); {
		idx := strings.Index(text[pos:], "[REDACTED]")
		if idx < 0 {
			break
		}
		start := pos + idx
		end := start + len("[REDACTED]")
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

func overlapsSpan(spans [][2]int, start, end int) bool {
	for _, span := range spans {
		if start < span[1] && span[0] < end {
			return true
		}
	}
	return false
}

func isSecretWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isPercentHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// lowerPercentHex lowercases hexadecimal letters in percent-encoded escapes
// while preserving the byte length, so encoded credentials match regardless of
// hex case without changing replacement offsets.
func lowerPercentHex(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := []byte(s)
	changed := false
	for i := 0; i+2 < len(b); i++ {
		if b[i] != '%' || !isPercentHexByte(b[i+1]) || !isPercentHexByte(b[i+2]) {
			continue
		}
		if b[i+1] >= 'A' && b[i+1] <= 'F' {
			b[i+1] += 'a' - 'A'
			changed = true
		}
		if b[i+2] >= 'A' && b[i+2] <= 'F' {
			b[i+2] += 'a' - 'A'
			changed = true
		}
		i += 2
	}
	if !changed {
		return s
	}
	return string(b)
}

// replaceShortSecret replaces a short secret only at word boundaries so it
// cannot corrupt ordinary prose or an existing [REDACTED] marker.
func replaceShortSecret(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	needle := lowerPercentHex(secret)
	scanText := lowerPercentHex(text)
	secretRunes := []rune(needle)
	markers := markerSpans(text)
	var b strings.Builder
	last := 0
	changed := false
	for pos := 0; pos+len(needle) <= len(scanText); {
		rel := strings.Index(scanText[pos:], needle)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(needle)
		prevOK, nextOK := true, true
		if isSecretWordRune(secretRunes[0]) && start > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:start]); isSecretWordRune(r) {
				prevOK = false
			}
		}
		if isSecretWordRune(secretRunes[len(secretRunes)-1]) && end < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[end:]); isSecretWordRune(r) {
				nextOK = false
			}
		}
		if prevOK && nextOK && !overlapsSpan(markers, start, end) {
			b.WriteString(text[last:start])
			b.WriteString("[REDACTED]")
			last = end
			changed = true
		}
		pos = end
	}
	if !changed {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// replaceSecretIgnoringSeparators replaces every occurrence of secret even
// when whitespace, line breaks, control characters or invisible format
// characters split it, so a credential cannot be reassembled from the output.
func replaceSecretIgnoringSeparators(text, secret string) string {
	needle := flattenSecretRunes(lowerPercentHex(secret))
	if len(needle) == 0 || text == "" {
		return text
	}
	pi := secretPrefixFunction(needle)
	markers := markerSpans(text)
	scanText := lowerPercentHex(text)
	var spans [][2]int
	q := 0
	starts := make([]int, 0, len(needle))
	for i, r := range scanText {
		if secretMatchSkip(r) {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		for q > 0 && r != needle[q] {
			q = pi[q-1]
			if q == 0 {
				starts = starts[:0]
			} else {
				starts = starts[len(starts)-q:]
			}
		}
		if r == needle[q] {
			if q == 0 {
				starts = append(starts[:0], i)
			} else {
				starts = append(starts, i)
			}
			q++
			if q == len(needle) {
				if !overlapsSpan(markers, starts[0], i+size) {
					spans = append(spans, [2]int{starts[0], i + size})
				}
				q = pi[q-1]
				if q == 0 {
					starts = starts[:0]
				} else {
					starts = starts[len(starts)-q:]
				}
			}
		} else {
			starts = starts[:0]
		}
	}
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, span := range spans {
		if span[0] < last {
			continue
		}
		b.WriteString(text[last:span[0]])
		b.WriteString("[REDACTED]")
		last = span[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// redactSecretPatterns replaces the API token, proxy credentials, auth headers
// and URL userinfo with [REDACTED] while preserving line breaks.
func redactSecretPatterns(text, token string) string {
	text = redactURLUserInfo(text)
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, envKey := range proxyEnvVars {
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
		for _, s := range secrets {
			if s == "" {
				continue
			}
			if utf8.RuneCountInString(s) < minCrossSeparatorSecretRunes {
				text = replaceShortSecret(text, s)
			} else {
				text = replaceSecretIgnoringSeparators(text, s)
			}
		}
	}
	text = redactURLUserInfo(text)
	text = redactURLUserInfoAcrossLines(text)
	text = authHeaderSecretRe.ReplaceAllString(text, "${1}[REDACTED]")
	text = apiKeySecretRe.ReplaceAllString(text, "${1}[REDACTED]")
	text = bearerSecretRe.ReplaceAllString(text, "[REDACTED]")
	text = strings.ReplaceAll(text, "[REDACTED]]", "[REDACTED]")
	return text
}

// redactSecrets normalizes text to one line before redacting configured
// secrets, proxy credentials, auth headers and URL userinfo.
func redactSecrets(text, token string) string {
	return redactSecretPatterns(cleanInlineText(text), token)
}

// redactSecretsMultiline normalizes text while keeping line breaks before
// redacting the same secrets as redactSecrets.
func redactSecretsMultiline(text, token string) string {
	return redactSecretPatterns(cleanMultilineText(text), token)
}

func sanitizeInline(text, token string) string {
	return strings.TrimSpace(redactSecrets(text, token))
}

func sanitizeMultiline(text, token string) string {
	return strings.TrimSpace(redactSecretsMultiline(text, token))
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	return fmt.Errorf("%w: %s", errUnavailable, redactSecrets(err.Error(), token))
}
