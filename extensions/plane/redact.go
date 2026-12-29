package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

const minCrossSeparatorSecretRunes = 4

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators, variation selectors).
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x00AD, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	case r >= 0xE0100 && r <= 0xE01EF:
		return true
	default:
		return false
	}
}

// isRemovableFormat reports whether r must be removed before secret redaction:
// control characters, BiDi overrides, invisible format characters and all
// Unicode format (Cf) characters, including joiners and variation selectors,
// so a credential split by removable characters cannot be reassembled and
// leak after redaction.
func isRemovableFormat(r rune) bool {
	return r == 0x034F || unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) || unicode.Is(unicode.Cf, r)
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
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
	s = stripANSI(s)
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
// format characters while keeping line breaks for descriptions and the
// Markdown brief export.
func cleanMultilineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = stripANSI(s)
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

const minProxySecretBytes = 5

func addSecretVariants(dst map[string]struct{}, s string) {
	addSecretVariantsMin(dst, s, 0)
}

// addSecretVariantsMin registers s and its percent-encoded, quoted and
// normalized variants only when each candidate is at least minBytes long.
func addSecretVariantsMin(dst map[string]struct{}, s string, minBytes int) {
	if s == "" {
		return
	}
	if _, ok := dst[s]; ok && len(s) >= minBytes {
		return
	}
	add := func(v string) {
		if v == "" || len(v) < minBytes {
			return
		}
		if minBytes > 0 {
			if len(cleanInlineText(v)) < minBytes || len(cleanMultilineText(v)) < minBytes || len(string(flattenSecretRunes(v))) < minBytes {
				return
			}
		}
		dst[v] = struct{}{}
	}
	add(s)
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	if quoted := strconv.Quote(s); len(quoted) >= 2 {
		if inner := quoted[1 : len(quoted)-1]; inner != s {
			add(inner)
		}
	}
	if cleaned := cleanInlineText(s); cleaned != "" && cleaned != s {
		addSecretVariantsMin(dst, cleaned, minBytes)
	}
	if cleaned := cleanMultilineText(s); cleaned != "" && cleaned != s {
		addSecretVariantsMin(dst, cleaned, minBytes)
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme. Proxy user/pass raw strings and
// every normalized variant must be at least 5 bytes so short common words and
// de-formatted fragments such as "pass" from "pa\u200bss" are not replaced in
// ordinary text.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	addProxyParts := func(ui string) {
		if ui == "" {
			return
		}
		addSecretVariantsMin(dst, ui, minProxySecretBytes)
		if uPart, pPart, ok := strings.Cut(ui, ":"); ok {
			addSecretVariantsMin(dst, uPart, minProxySecretBytes)
			addSecretVariantsMin(dst, pPart, minProxySecretBytes)
		}
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		addProxyParts(u.User.String())
		addSecretVariantsMin(dst, u.User.Username(), minProxySecretBytes)
		if pass, ok := u.User.Password(); ok {
			addSecretVariantsMin(dst, pass, minProxySecretBytes)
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
		addProxyParts(rest[:at])
	}
}

func knownSecrets(token string) []string {
	set := map[string]struct{}{}
	addSecretVariants(set, token)
	for _, envKey := range proxyEnvVars {
		collectProxyURLSecrets(set, os.Getenv(envKey))
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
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

func isSecretWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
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

type redactSpan struct {
	start int
	end   int
}

// findExactSecretSpans finds a short secret at word boundaries on the
// normalized text. scanText has the same byte length as text with percent
// escapes lowercased, so offsets line up.
func findExactSecretSpans(text, scanText, needle string) []redactSpan {
	if needle == "" {
		return nil
	}
	secretRunes := []rune(needle)
	firstWord := isSecretWordRune(secretRunes[0])
	lastWord := isSecretWordRune(secretRunes[len(secretRunes)-1])
	var spans []redactSpan
	for pos := 0; pos+len(needle) <= len(scanText); {
		rel := strings.Index(scanText[pos:], needle)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(needle)
		prevOK, nextOK := true, true
		if firstWord && start > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:start]); isSecretWordRune(r) {
				prevOK = false
			}
		}
		if lastWord && end < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[end:]); isSecretWordRune(r) {
				nextOK = false
			}
		}
		if prevOK && nextOK {
			spans = append(spans, redactSpan{start, end})
		}
		pos = end
	}
	return spans
}

// findIgnoringSeparatorsSpans finds a long secret even when whitespace or line
// breaks split it, so a credential cannot be reassembled from the output.
func findIgnoringSeparatorsSpans(scanText, needle string) []redactSpan {
	pat := flattenSecretRunes(needle)
	if len(pat) == 0 || scanText == "" {
		return nil
	}
	pi := secretPrefixFunction(pat)
	var spans []redactSpan
	q := 0
	starts := make([]int, 0, len(pat))
	for i, r := range scanText {
		if secretMatchSkip(r) {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		for q > 0 && r != pat[q] {
			q = pi[q-1]
			if q == 0 {
				starts = starts[:0]
			} else {
				starts = starts[len(starts)-q:]
			}
		}
		if r == pat[q] {
			if q == 0 {
				starts = append(starts[:0], i)
			} else {
				starts = append(starts, i)
			}
			q++
			if q == len(pat) {
				spans = append(spans, redactSpan{starts[0], i + size})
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
	return spans
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func isHeaderBoundaryPrev(r rune) bool {
	return !(isASCIIWordRune(r) || r == '-')
}

var authHeaderNames = []string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"}

func isAuthSchemeOnly(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "bearer", "basic", "digest", "negotiate":
		return true
	default:
		return false
	}
}

func nextLineEnd(text string, from int) int {
	if idx := strings.IndexByte(text[from:], '\n'); idx >= 0 {
		return from + idx
	}
	return len(text)
}

// extendFoldedContinuation includes HTTP header continuation lines that start
// with whitespace.
func extendFoldedContinuation(text string, end int) int {
	for end < len(text) && text[end] == '\n' {
		nextStart := end + 1
		if nextStart >= len(text) || (text[nextStart] != ' ' && text[nextStart] != '\t') {
			break
		}
		nextEnd := nextLineEnd(text, nextStart)
		if strings.TrimSpace(text[nextStart:nextEnd]) == "" {
			break
		}
		end = nextEnd
	}
	return end
}

// findAuthHeaderSpans collects colon auth headers on one line or across lines,
// covering the whole value including Bearer, Basic, Digest, Negotiate and
// multi-parameter schemes.
func findAuthHeaderSpans(text string) []redactSpan {
	var spans []redactSpan
	for i := 0; i < len(text); {
		matched := ""
		for _, name := range authHeaderNames {
			if asciiWordAt(text, i, name) {
				matched = name
				break
			}
		}
		if matched == "" {
			_, size := utf8.DecodeRuneInString(text[i:])
			if size < 1 {
				size = 1
			}
			i += size
			continue
		}
		if i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:i]); !isHeaderBoundaryPrev(r) {
				i += len(matched)
				continue
			}
		}
		j := i + len(matched)
		if j < len(text) && (text[j] == '"' || text[j] == '\'') {
			j++
		}
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j >= len(text) || text[j] != ':' {
			i += len(matched)
			continue
		}
		j++
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		valueStart := j
		lineEnd := nextLineEnd(text, valueStart)
		valueOnLine := strings.TrimSpace(text[valueStart:lineEnd])
		spanStart, spanEnd := valueStart, lineEnd
		switch {
		case valueOnLine == "":
			// Value may start on the following line.
			if lineEnd < len(text) {
				nextStart := lineEnd + 1
				nextEnd := nextLineEnd(text, nextStart)
				if strings.TrimSpace(text[nextStart:nextEnd]) != "" {
					trimmedStart := nextStart
					for trimmedStart < nextEnd && (text[trimmedStart] == ' ' || text[trimmedStart] == '\t') {
						trimmedStart++
					}
					spanStart = trimmedStart
					spanEnd = extendFoldedContinuation(text, nextEnd)
				}
			}
		case isAuthSchemeOnly(valueOnLine) && lineEnd < len(text):
			nextStart := lineEnd + 1
			nextEnd := nextLineEnd(text, nextStart)
			if strings.TrimSpace(text[nextStart:nextEnd]) != "" {
				spanEnd = extendFoldedContinuation(text, nextEnd)
			} else {
				spanEnd = extendFoldedContinuation(text, lineEnd)
			}
		default:
			spanEnd = extendFoldedContinuation(text, lineEnd)
		}
		if spanEnd > spanStart {
			spans = append(spans, redactSpan{spanStart, spanEnd})
		}
		i = j
	}
	return spans
}

func isStrongTokenSymbol(r rune) bool {
	return r == '=' || r == '+' || r == '/' || r == '_' || r == '~'
}

func isTokenAllowedRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
		return true
	}
	return r == '-' || r == '.' || r == '_' || r == '=' || r == '+' || r == '/' || r == '~'
}

// looksLikeCredentialToken decides whether a token after a bare Bearer or
// Basic keyword looks like a credential rather than ordinary prose or a file
// name. A single dot or hyphen is never a strong credential signal, so
// "Basic setup instructions", "Basic guide.md" and "Basic notes/plan.md" are
// left untouched, while dotted credentials with strong symbols or high-entropy
// mixed characters are still redacted.
func looksLikeCredentialToken(token string) bool {
	if token == "" {
		return false
	}
	runes := []rune(token)
	if len(runes) < 3 {
		return false
	}
	hasDigit, hasUpper, hasLower, hasStrong, hasStrongNoSlash := false, false, false, false, false
	hasDot := false
	onlyDigits := true
	onlyStrong := true
	for _, r := range runes {
		if !isTokenAllowedRune(r) {
			return false
		}
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
			onlyStrong = false
		case r >= 'a' && r <= 'z':
			hasLower = true
			onlyDigits = false
			onlyStrong = false
		case r >= 'A' && r <= 'Z':
			hasUpper = true
			onlyDigits = false
			onlyStrong = false
		default:
			onlyDigits = false
			if r == '.' {
				hasDot = true
				onlyStrong = false
			} else if r == '-' {
				onlyStrong = false
			} else if isStrongTokenSymbol(r) {
				hasStrong = true
				if r != '/' {
					hasStrongNoSlash = true
				}
			}
		}
	}
	if onlyDigits {
		return len(runes) >= 4
	}
	if onlyStrong {
		return len(runes) >= 3
	}
	if len(runes) < 4 {
		return false
	}
	if hasDot {
		segments := strings.Split(token, ".")
		if len(segments) < 2 {
			return false
		}
		allBase64ish := true
		for _, seg := range segments {
			if seg == "" {
				return false
			}
			for _, r := range seg {
				if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
					allBase64ish = false
				}
			}
		}
		if len(segments) >= 3 && len(runes) >= 16 && allBase64ish && hasDigit && (hasUpper || hasStrongNoSlash) {
			return true
		}
		if len(runes) < 8 {
			return false
		}
		if hasStrongNoSlash && (hasDigit || hasUpper || (hasLower && len(runes) >= 16)) {
			return true
		}
		if hasDigit && hasUpper {
			return true
		}
		if hasUpper && hasLower && (hasDigit || hasStrongNoSlash || len(runes) >= 16) {
			return true
		}
		if hasDigit && hasLower && len(runes) >= 16 {
			return true
		}
		return false
	}
	if strings.HasSuffix(token, "=") && len(runes) >= 8 && (hasUpper || hasLower || hasDigit) {
		return true
	}
	if hasUpper && hasLower && len(runes) >= 8 {
		return true
	}
	if hasDigit && hasLower && len(runes) >= 8 {
		return true
	}
	if hasStrong && (hasDigit || hasUpper) && len(runes) >= 8 {
		return true
	}
	if len(runes) >= 16 {
		return true
	}
	return false
}

// findBareBearerBasicSpans collects a single credential-shaped token after a
// bare Bearer or Basic keyword. It never crosses whitespace to swallow a line
// and leaves ordinary prose and headings untouched.
func findBareBearerBasicSpans(text string) []redactSpan {
	var spans []redactSpan
	for i := 0; i < len(text); {
		matched := ""
		for _, kw := range []string{"bearer", "basic"} {
			if asciiWordAt(text, i, kw) {
				matched = kw
				break
			}
		}
		if matched == "" {
			_, size := utf8.DecodeRuneInString(text[i:])
			if size < 1 {
				size = 1
			}
			i += size
			continue
		}
		if i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:i]); !isHeaderBoundaryPrev(r) {
				i += len(matched)
				continue
			}
		}
		after := i + len(matched)
		if after >= len(text) || (text[after] != ' ' && text[after] != '\t') {
			i += len(matched)
			continue
		}
		j := after
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j >= len(text) {
			break
		}
		if text[j] == '"' || text[j] == '\'' {
			quote := text[j]
			closeRel := strings.IndexByte(text[j+1:], quote)
			if closeRel >= 0 {
				inner := text[j+1 : j+1+closeRel]
				if looksLikeCredentialToken(inner) {
					spans = append(spans, redactSpan{j, j + 1 + closeRel + 1})
				}
				i = j + 1 + closeRel + 1
				continue
			}
			i = j + 1
			continue
		}
		tokenStart := j
		k := j
		for k < len(text) {
			r, size := utf8.DecodeRuneInString(text[k:])
			if unicode.IsSpace(r) {
				break
			}
			k += size
		}
		end := k
		for end > tokenStart {
			last := text[end-1]
			if strings.ContainsRune(".,;:!?)]}\"'`>", rune(last)) {
				end--
				continue
			}
			break
		}
		if end > tokenStart && looksLikeCredentialToken(text[tokenStart:end]) {
			spans = append(spans, redactSpan{tokenStart, end})
		}
		i = k
	}
	return spans
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func looksLikeHostPort(s string) bool {
	host, port, ok := strings.Cut(s, ":")
	if !ok || host == "" || strings.Contains(host, "@") || !allASCIIDigits(port) {
		return false
	}
	return true
}

// validURLUserinfo reports whether the text before '@' is a non-empty
// userinfo span. A span crossing a newline is accepted only when the line
// before the break looks like userinfo (or the next line starts with ':') and
// not like a host:port followed by unrelated text.
func validURLUserinfo(ui string, crossedNewline bool) bool {
	if !crossedNewline {
		return true
	}
	if !strings.Contains(ui, ":") {
		return false
	}
	before, after, ok := strings.Cut(ui, "\n")
	if !ok {
		return true
	}
	if looksLikeHostPort(before) {
		return false
	}
	if strings.HasPrefix(after, ":") {
		return true
	}
	return strings.Contains(before, ":")
}

// findURLUserinfoSpans collects non-empty authority userinfo in URLs. It never
// looks for '@' across '/', '?' or '#', so a path like
// https://medium.com/@alice/post stays intact.
func findURLUserinfoSpans(text string) []redactSpan {
	var spans []redactSpan
	pos := 0
	for {
		idx := strings.Index(text[pos:], "://")
		if idx < 0 {
			break
		}
		i := pos + idx
		start := i + 3
		if start >= len(text) {
			break
		}
		j := start
		crossedNewline := false
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if r == '/' || r == '?' || r == '#' || r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' ||
				r == ' ' || r == '\t' || r == '\r' || r == '\\' {
				break
			}
			if r == '\n' {
				if crossedNewline {
					break
				}
				firstLine := text[start:j]
				if strings.Contains(firstLine, "@") || looksLikeHostPort(firstLine) {
					break
				}
				crossedNewline = true
				j += size
				continue
			}
			j += size
		}
		auth := text[start:j]
		if at := strings.LastIndexByte(auth, '@'); at > 0 {
			ui := auth[:at]
			if ui != "" && validURLUserinfo(ui, crossedNewline) {
				spans = append(spans, redactSpan{start, start + at})
			}
		}
		pos = start
	}
	return spans
}

// collectRedactionSpans collects every redaction byte interval on the same
// normalized text from independent rules.
func collectRedactionSpans(text, token string) []redactSpan {
	if text == "" {
		return nil
	}
	var spans []redactSpan
	scanText := lowerPercentHex(text)
	for _, secret := range knownSecrets(token) {
		needle := lowerPercentHex(secret)
		if needle == "" {
			continue
		}
		if utf8.RuneCountInString(needle) < minCrossSeparatorSecretRunes {
			spans = append(spans, findExactSecretSpans(text, scanText, needle)...)
		} else {
			spans = append(spans, findIgnoringSeparatorsSpans(scanText, needle)...)
		}
	}
	spans = append(spans, findAuthHeaderSpans(text)...)
	spans = append(spans, findBareBearerBasicSpans(text)...)
	spans = append(spans, findURLUserinfoSpans(text)...)
	return spans
}

func markerContainsSecret(marker string, secrets []string) bool {
	lower := strings.ToLower(marker)
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if strings.Contains(marker, s) || strings.Contains(lower, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

func collectSecrets(token string) []string {
	return knownSecrets(token)
}

// chooseRedactionMarker picks a replacement marker that contains none of the
// known secrets, so the marker itself cannot reveal a short or keyword secret.
// It accepts a secret slice, a set map or a single secret string.
func chooseRedactionMarker(input any) string {
	var secrets []string
	switch v := input.(type) {
	case []string:
		secrets = v
	case map[string]struct{}:
		for s := range v {
			secrets = append(secrets, s)
		}
	case map[string]bool:
		for s, ok := range v {
			if ok {
				secrets = append(secrets, s)
			}
		}
	case string:
		if v != "" {
			secrets = []string{v}
		}
	}
	candidates := []string{"[REDACTED]", "[redacted]", "[hidden]", "[masked]", "[removed]", "[withheld]", "***", "███", "…", "[X]", "~"}
	for _, c := range candidates {
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for _, r := range "█▓▒░■□●○◆◇#@!?%&+=^_|" {
		if markerContainsSecret(string(r), secrets) {
			continue
		}
		cand := strings.Repeat(string(r), 3)
		if !markerContainsSecret(cand, secrets) {
			return cand
		}
	}
	for r := rune(0x2500); r < 0x3000; r++ {
		if markerContainsSecret(string(r), secrets) {
			continue
		}
		cand := strings.Repeat(string(r), 3)
		if !markerContainsSecret(cand, secrets) {
			return cand
		}
	}
	return "***"
}

func mergeRedactionSpans(spans []redactSpan) []redactSpan {
	if len(spans) == 0 {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	out := make([]redactSpan, 0, len(spans))
	for _, sp := range spans {
		if sp.end <= sp.start {
			continue
		}
		if len(out) == 0 || sp.start > out[len(out)-1].end {
			out = append(out, sp)
			continue
		}
		if sp.end > out[len(out)-1].end {
			out[len(out)-1].end = sp.end
		}
	}
	return out
}

// redactNormalized collects all intervals on the normalized text, merges
// overlapping or adjacent intervals and replaces each merged interval once.
func redactNormalized(text, token string) string {
	if text == "" {
		return text
	}
	spans := mergeRedactionSpans(collectRedactionSpans(text, token))
	if len(spans) == 0 {
		return text
	}
	marker := chooseRedactionMarker(knownSecrets(token))
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, sp := range spans {
		if sp.start < last {
			continue
		}
		b.WriteString(text[last:sp.start])
		b.WriteString(marker)
		last = sp.end
	}
	b.WriteString(text[last:])
	return b.String()
}

// redactSecretPatterns redacts normalized text with the single-source interval
// engine. It is kept as a named entry point for callers and tests.
func redactSecretPatterns(text, token string) string {
	return redactNormalized(text, token)
}

// redactSecrets normalizes text to one line before redacting configured
// secrets, proxy credentials, auth headers, bare credentials and URL userinfo.
func redactSecrets(text, token string) string {
	return redactNormalized(cleanInlineText(text), token)
}

// redactSecretsMultiline normalizes text while keeping line breaks before
// redacting the same secrets as redactSecrets.
func redactSecretsMultiline(text, token string) string {
	return redactNormalized(cleanMultilineText(text), token)
}

func sanitizeInlineToken(text, token string) string {
	return strings.TrimSpace(redactSecrets(sanitizeInline(text), token))
}

func sanitizeBodyToken(text, token string) string {
	return strings.TrimSpace(redactSecretsMultiline(sanitizeBody(text), token))
}

type redactedTransportError struct {
	msg   string
	cause error
}

func (e *redactedTransportError) Error() string { return e.msg }
func (e *redactedTransportError) Unwrap() []error {
	return []error{errUnavailable, e.cause}
}

func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
	}
	return &redactedTransportError{
		msg:   errUnavailable.Error() + ": " + redactSecrets(err.Error(), token),
		cause: err,
	}
}
