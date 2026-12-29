package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	redactedMarker               = "[REDACTED]"
	minCrossSeparatorSecretRunes = 4
)

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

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

// isVariationSelector reports whether r is a Unicode variation selector
// (including emoji selectors and Mongolian free variation selectors) that
// renders invisibly and could otherwise split a secret.
func isVariationSelector(r rune) bool {
	return r == 0x034F ||
		(r >= 0xFE00 && r <= 0xFE0F) ||
		(r >= 0xE0100 && r <= 0xE01EF) ||
		(r >= 0x180B && r <= 0x180D) ||
		r == 0x180F
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

// isRemovableFormat reports whether r must be removed before secret
// redaction: control characters, BiDi overrides, invisible format characters,
// Unicode format (Cf) characters and variation selectors, so a credential
// split by removable characters cannot be reassembled and leak after
// redaction.
func isRemovableFormat(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) ||
		unicode.Is(unicode.Cf, r) || isVariationSelector(r)
}

// cleanInlineText removes control characters, BiDi overrides, invisible
// format characters and variation selectors, turning line breaks and tabs
// into spaces so a value stays on one line.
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

// cleanMultilineText removes control characters, BiDi overrides, invisible
// format characters and variation selectors while keeping line breaks for
// notes, descriptions and the Markdown brief export.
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
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	for j := range len(word) {
		if asciiLowerByte(text[i+j]) != asciiLowerByte(word[j]) {
			return false
		}
	}
	return true
}

func isSecretWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isPercentHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// lowerPercentHex lowercases hexadecimal letters in percent-encoded escapes
// while preserving byte length, so encoded credentials match regardless of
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

func addSecretVariants(dst map[string]struct{}, s string) {
	addSecretVariantsDepth(dst, s, 0)
}

func addSecretVariantsDepth(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	dst[s] = struct{}{}
	if q := url.QueryEscape(s); q != "" {
		dst[q] = struct{}{}
	}
	if p := url.PathEscape(s); p != "" {
		dst[p] = struct{}{}
	}
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addSecretVariantsDepth(dst, cleaned, depth+1)
		}
	}
}

const minProxySecretRunes = 5

func proxySecretStrongEnough(s string) bool {
	if s == "" {
		return false
	}
	if utf8.RuneCountInString(s) < minProxySecretRunes {
		return false
	}
	if utf8.RuneCountInString(cleanInlineText(s)) < minProxySecretRunes {
		return false
	}
	if len(flattenSecretRunes(s)) < minProxySecretRunes {
		return false
	}
	return true
}

// addProxySecretVariants registers a proxy credential component and its
// normalized and percent-encoded variants only when each variant stays long
// enough (at least minProxySecretRunes runes before and after de-formatting),
// so a credential such as "pa\u200bss" never registers the common word "pass".
func addProxySecretVariants(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	if proxySecretStrongEnough(s) {
		dst[s] = struct{}{}
	}
	for _, encoded := range []string{url.QueryEscape(s), url.PathEscape(s)} {
		if encoded != "" && encoded != s && proxySecretStrongEnough(encoded) {
			dst[encoded] = struct{}{}
		}
	}
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addProxySecretVariants(dst, cleaned, depth+1)
		}
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme, and adds enough username and
// password components separately so short common words are not replaced.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		if rawUI := u.User.String(); rawUI != "" {
			addProxySecretVariants(dst, rawUI, 0)
			if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
				addProxySecretVariants(dst, uPart, 0)
				addProxySecretVariants(dst, pPart, 0)
			}
		}
		if user := u.User.Username(); user != "" {
			addProxySecretVariants(dst, user, 0)
		}
		if pass, ok := u.User.Password(); ok && pass != "" {
			addProxySecretVariants(dst, pass, 0)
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
			addProxySecretVariants(dst, auth, 0)
			if uPart, pPart, ok := strings.Cut(auth, ":"); ok {
				addProxySecretVariants(dst, uPart, 0)
				addProxySecretVariants(dst, pPart, 0)
			}
		}
	}
}

func collectKnownSecrets(token string) []string {
	set := map[string]struct{}{}
	addSecretVariants(set, token)
	for _, envKey := range proxyEnvVars {
		collectProxyURLSecrets(set, os.Getenv(envKey))
	}
	out := make([]string, 0, len(set))
	for s := range set {
		if s != "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func markerContainsSecret(marker string, secrets []string) bool {
	lowerMarker := strings.ToLower(lowerPercentHex(marker))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		needle := strings.ToLower(lowerPercentHex(s))
		if needle != "" && strings.Contains(lowerMarker, needle) {
			return true
		}
	}
	return false
}

// chooseRedactionMarker returns a replacement marker that contains none of the
// known secrets as a substring, so emitting the marker can never leak a short
// or unusual credential.
func chooseRedactionMarker(secrets []string) string {
	candidates := []string{
		redactedMarker, "[REMOVED]", "[***]", "***", "[###]", "[…]", "…",
		"[███]", "■■■", "[□□□]", "□□□", "(□□□)", "[◆◆◆]",
	}
	for _, c := range candidates {
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for _, r := range "■□◆◇○●△▲※★☆§¤¶†‡▣▤▥▦▧▨▩" {
		c := strings.Repeat(string(r), 3)
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	return redactedMarker
}

type byteSpan struct {
	start int
	end   int
}

func mergeSpans(spans []byteSpan) []byteSpan {
	if len(spans) == 0 {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end < spans[j].end
	})
	out := spans[:1]
	for _, sp := range spans[1:] {
		if sp.start >= sp.end {
			continue
		}
		last := &out[len(out)-1]
		if sp.start <= last.end {
			if sp.end > last.end {
				last.end = sp.end
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

func spanReplacement(spanText, marker string) string {
	if !strings.Contains(spanText, "\n") {
		return marker
	}
	parts := strings.Split(spanText, "\n")
	for i, part := range parts {
		if part != "" {
			parts[i] = marker
		}
	}
	return strings.Join(parts, "\n")
}

func applyRedaction(text string, spans []byteSpan, marker string) string {
	if text == "" || len(spans) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, sp := range spans {
		if sp.start < last || sp.start >= sp.end || sp.end > len(text) {
			continue
		}
		b.WriteString(text[last:sp.start])
		b.WriteString(spanReplacement(text[sp.start:sp.end], marker))
		last = sp.end
	}
	b.WriteString(text[last:])
	return b.String()
}

func collectShortSecretSpans(spans *[]byteSpan, text, scan, needle string) {
	if needle == "" {
		return
	}
	needleRunes := []rune(needle)
	firstWord := isSecretWordRune(needleRunes[0])
	lastWord := isSecretWordRune(needleRunes[len(needleRunes)-1])
	for pos := 0; pos+len(needle) <= len(scan); {
		rel := strings.Index(scan[pos:], needle)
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
			*spans = append(*spans, byteSpan{start: start, end: end})
		}
		pos = end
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

func collectSeparatorSkippingSecretSpans(spans *[]byteSpan, scan string, needle string) {
	needleRunes := flattenSecretRunes(needle)
	if len(needleRunes) == 0 {
		return
	}
	pi := secretPrefixFunction(needleRunes)
	q := 0
	starts := make([]int, 0, len(needleRunes))
	for i, r := range scan {
		if secretMatchSkip(r) {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		for q > 0 && r != needleRunes[q] {
			q = pi[q-1]
			if q == 0 {
				starts = starts[:0]
			} else {
				starts = starts[len(starts)-q:]
			}
		}
		if r == needleRunes[q] {
			if q == 0 {
				starts = append(starts[:0], i)
			} else {
				starts = append(starts, i)
			}
			q++
			if q == len(needleRunes) {
				start := starts[0]
				end := i + size
				if end > start {
					*spans = append(*spans, byteSpan{start: start, end: end})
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
}

func collectSecretSpans(spans *[]byteSpan, text string, secrets []string) {
	scan := lowerPercentHex(text)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		needle := lowerPercentHex(secret)
		if needle == "" {
			continue
		}
		if utf8.RuneCountInString(needle) < minCrossSeparatorSecretRunes {
			collectShortSecretSpans(spans, text, scan, needle)
		} else {
			collectSeparatorSkippingSecretSpans(spans, scan, needle)
		}
	}
}

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '\v', '\f', '"', '\'', '<', '>', '`':
		return true
	}
	return false
}

// collectURLUserinfoSpans redacts non-empty userinfo between scheme:// and the
// last '@' before any '/', '?' or '#'. A bare '@' in a path such as
// https://medium.com/@alice/post is not authority userinfo and stays intact.
func collectURLUserinfoSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			authStart := i + 3
			end := authStart
			for end < len(text) && !isURLAuthorityStop(text[end]) {
				end++
			}
			authority := text[authStart:end]
			if at := strings.LastIndexByte(authority, '@'); at > 0 {
				*spans = append(*spans, byteSpan{start: authStart, end: authStart + at})
			}
			i = end
			continue
		}
		i++
	}
}

var authHeaderNames = [...]string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"}

func startsWithAuthScheme(value string) bool {
	for _, scheme := range []string{"bearer", "basic", "digest", "negotiate"} {
		if asciiWordAt(value, 0, scheme) {
			if len(value) == len(scheme) {
				return true
			}
			b := value[len(scheme)]
			if b == ' ' || b == '\t' || b == ',' {
				return true
			}
		}
	}
	return false
}

// isAuthHeaderNameByte reports whether b continues a header name token, so a
// name such as "Authorization" inside "X-Not-Authorization" is not a header.
func isAuthHeaderNameByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// collectAuthHeaderSpans redacts the complete value after a colon auth header
// (Authorization, Proxy-Authorization, X-API-Key, X-Auth-Token), on the same
// line or on the next line, covering Bearer, Basic, Digest, Negotiate and
// multi-parameter schemes.
func collectAuthHeaderSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if i > 0 && isAuthHeaderNameByte(text[i-1]) {
			i++
			continue
		}
		nameLen := 0
		for _, name := range authHeaderNames {
			if asciiWordAt(text, i, name) {
				nameLen = len(name)
				break
			}
		}
		if nameLen == 0 {
			i++
			continue
		}
		j := i + nameLen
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
		valueStart := k
		if valueStart < len(text) && (text[valueStart] == '\r' || text[valueStart] == '\n') {
			p := valueStart
			if text[p] == '\r' && p+1 < len(text) && text[p+1] == '\n' {
				p += 2
			} else {
				p++
			}
			for p < len(text) && (text[p] == ' ' || text[p] == '\t') {
				p++
			}
			if p < len(text) && text[p] != '\r' && text[p] != '\n' {
				valueStart = p
			} else {
				i = j
				continue
			}
		}
		if valueStart >= len(text) || text[valueStart] == '\r' || text[valueStart] == '\n' {
			i = j
			continue
		}
		end := valueStart
		for end < len(text) && text[end] != '\r' && text[end] != '\n' {
			end++
		}
		firstLine := text[valueStart:end]
		if startsWithAuthScheme(strings.TrimLeft(firstLine, " \t")) || strings.Contains(firstLine, ",") {
			for end < len(text) {
				nl := end
				if text[nl] == '\r' && nl+1 < len(text) && text[nl+1] == '\n' {
					nl += 2
				} else {
					nl++
				}
				if nl >= len(text) || (text[nl] != ' ' && text[nl] != '\t') {
					break
				}
				ce := nl
				for ce < len(text) && text[ce] != '\r' && text[ce] != '\n' {
					ce++
				}
				if ce == nl {
					break
				}
				end = ce
			}
		}
		if end > valueStart {
			*spans = append(*spans, byteSpan{start: valueStart, end: end})
		}
		i = end
	}
}

func isBareTokenStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\v', '\f', '"', '\'', ',', ';', ')', ']', '}', '>', '<', '(', '[', '{', '`':
		return true
	}
	return false
}

// isBase64URLTokenSegment reports whether seg looks like one base64url segment
// of a token (JWT header, payload or signature) rather than an ordinary dotted
// phrase word: at least 8 characters from the base64url alphabet, with a digit
// or URL-safe symbol, or at least two case transitions that mixed-case random
// base64url text has and title-case prose words do not.
func isBase64URLTokenSegment(seg string) bool {
	if len(seg) < 8 {
		return false
	}
	transitions := 0
	prevUpper, prevLower := false, false
	hasDigitOrSymbol := false
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= 'A' && c <= 'Z':
			if prevLower {
				transitions++
			}
			prevUpper, prevLower = true, false
		case c >= 'a' && c <= 'z':
			if prevUpper {
				transitions++
			}
			prevUpper, prevLower = false, true
		case c >= '0' && c <= '9', c == '-', c == '_':
			hasDigitOrSymbol = true
			prevUpper, prevLower = false, false
		default:
			return false
		}
	}
	return hasDigitOrSymbol || transitions >= 2
}

// looksLikeCredentialToken reports whether value after a bare Bearer or Basic
// keyword looks like a credential rather than ordinary prose. A single digit,
// a single '.' or '-', or an ordinary path or filename such as "notes/plan.md",
// "readme_v2.md", "phase1" or "2026-01" is never enough, while base64 padding,
// strong symbols, high-entropy mixed tokens, hex strings and three-segment
// JWTs are still recognized.
func looksLikeCredentialToken(value string) bool {
	if len(value) < 6 {
		return false
	}
	hasUpper, hasLower := false, false
	digits, strongSym, weakSym, dots := 0, 0, 0, 0
	var prevClass byte
	caseTransitions := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		var class byte
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
			class = 1
		case c >= 'A' && c <= 'Z':
			hasUpper = true
			class = 2
		case c >= '0' && c <= '9':
			digits++
			class = 3
		case c == '+' || c == '=' || c == '~':
			strongSym++
			class = 4
		case c == '/' || c == '_' || c == '-' || c == '.':
			weakSym++
			if c == '.' {
				dots++
			}
			class = 5
		default:
			return false
		}
		if i > 0 && (class == 1 || class == 2) && (prevClass == 1 || prevClass == 2) && class != prevClass {
			caseTransitions++
		}
		prevClass = class
	}
	if strongSym > 0 {
		if strings.HasSuffix(value, "=") && len(value) >= 8 {
			trimmed := strings.TrimRight(value, "=")
			if len(value)-len(trimmed) <= 2 && len(trimmed) >= 6 && !strings.Contains(trimmed, "=") {
				return true
			}
		}
		if (strings.Contains(value, "+") || strings.Contains(value, "~")) && len(value) >= 8 {
			return true
		}
		return false
	}
	if hasUpper && hasLower {
		if digits > 0 && len(value) >= 10 {
			return true
		}
		if caseTransitions >= 4 && len(value) >= 12 && weakSym == 0 {
			return true
		}
		if len(value) >= 20 && weakSym <= 1 {
			return true
		}
	}
	if digits >= 4 && len(value) >= 12 && weakSym == 0 {
		return true
	}
	if digits == len(value) && digits >= 16 {
		return true
	}
	if digits >= 3 && len(value) >= 16 && weakSym <= 1 && (hasUpper || hasLower) {
		return true
	}
	if digits >= 2 && len(value) >= 12 && (hasUpper || hasLower) && weakSym <= 2 && !strings.ContainsAny(value, "./_") {
		return true
	}
	if dots >= 2 && len(value) >= 24 && hasUpper && hasLower {
		segs := strings.Split(value, ".")
		if len(segs) == 3 && isBase64URLTokenSegment(segs[0]) && isBase64URLTokenSegment(segs[1]) && isBase64URLTokenSegment(segs[2]) {
			return true
		}
	}
	if len(value) >= 32 && weakSym <= 1 {
		return true
	}
	return false
}

// collectBareSchemeSpans redacts the single credential-shaped token after a
// bare Bearer or Basic keyword without ever swallowing the rest of the line.
func collectBareSchemeSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if i > 0 && isASCIIWordByte(text[i-1]) {
			i++
			continue
		}
		kwLen := 0
		if asciiWordAt(text, i, "bearer") {
			kwLen = 6
		} else if asciiWordAt(text, i, "basic") {
			kwLen = 5
		}
		if kwLen == 0 {
			i++
			continue
		}
		k := i + kwLen
		ws := k
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k == ws || k >= len(text) || text[k] == '\r' || text[k] == '\n' {
			i++
			continue
		}
		tokenStart := k
		if text[k] == '"' || text[k] == '\'' {
			quote := text[k]
			p := k + 1
			for p < len(text) && text[p] != '\n' && text[p] != '\r' {
				if text[p] == '\\' && p+1 < len(text) && text[p+1] != '\n' && text[p+1] != '\r' {
					p += 2
					continue
				}
				if text[p] == quote {
					break
				}
				p++
			}
			closed := p < len(text) && text[p] == quote
			if closed {
				if looksLikeCredentialToken(text[tokenStart+1 : p]) {
					*spans = append(*spans, byteSpan{start: tokenStart, end: p + 1})
				}
				i = p + 1
				continue
			}
			if p > tokenStart+1 && looksLikeCredentialToken(text[tokenStart+1:p]) {
				*spans = append(*spans, byteSpan{start: tokenStart, end: p})
			}
			i = p
			if i == tokenStart {
				i++
			}
			continue
		}
		end := tokenStart
		for end < len(text) && !isBareTokenStop(text[end]) {
			end++
		}
		if end > tokenStart && looksLikeCredentialToken(text[tokenStart:end]) {
			*spans = append(*spans, byteSpan{start: tokenStart, end: end})
		}
		i = end
		if i == tokenStart {
			i++
		}
	}
}

var kvCredentialKeys = [...]string{
	"client_secret", "refresh_token", "access_token", "auth_token", "session_token",
	"api_token", "password", "passwd", "secret", "token",
}

func collectKVSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if i > 0 && isASCIIWordByte(text[i-1]) {
			i++
			continue
		}
		matched := ""
		for _, key := range kvCredentialKeys {
			if !asciiWordAt(text, i, key) {
				continue
			}
			j := i + len(key)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && text[k] == '=' {
				matched = key
				break
			}
		}
		if matched == "" {
			i++
			continue
		}
		k := i + len(matched)
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k >= len(text) || text[k] != '=' {
			i++
			continue
		}
		k++
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k >= len(text) || text[k] == '\r' || text[k] == '\n' || text[k] == '&' {
			i = k
			continue
		}
		valueStart := k
		if text[k] == '"' || text[k] == '\'' {
			quote := text[k]
			p := k + 1
			for p < len(text) && text[p] != quote && text[p] != '\r' && text[p] != '\n' {
				p++
			}
			if p < len(text) && text[p] == quote {
				p++
			}
			if p > valueStart+1 {
				*spans = append(*spans, byteSpan{start: valueStart, end: p})
			}
			i = p
			if i == valueStart {
				i++
			}
			continue
		}
		p := k
		for p < len(text) {
			c := text[p]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '&' || c == '#' ||
				c == '"' || c == '\'' || c == ',' || c == ';' || c == ')' || c == ']' ||
				c == '>' || c == '`' {
				break
			}
			p++
		}
		if p > valueStart {
			*spans = append(*spans, byteSpan{start: valueStart, end: p})
		}
		i = p
		if i == valueStart {
			i++
		}
	}
}

// redactSecretPatterns collects every redaction interval on the same
// normalized text, sorts and merges overlapping or adjacent intervals, and
// replaces them once with a marker that contains none of the known secrets.
func redactSecretPatterns(text, token string) string {
	if text == "" {
		return ""
	}
	secrets := collectKnownSecrets(token)
	marker := chooseRedactionMarker(secrets)
	var spans []byteSpan
	collectSecretSpans(&spans, text, secrets)
	collectURLUserinfoSpans(&spans, text)
	collectAuthHeaderSpans(&spans, text)
	collectBareSchemeSpans(&spans, text)
	collectKVSpans(&spans, text)
	spans = mergeSpans(spans)
	return applyRedaction(text, spans, marker)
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

// redactSensitiveText keeps the historical entry point used by status and
// tests, now backed by the single-source interval redaction.
func redactSensitiveText(msg, token string) string {
	return redactSecrets(msg, token)
}

func redactedInline(text, token string) string {
	return strings.TrimSpace(redactSecrets(text, token))
}

func redactedMultiline(text, token string) string {
	return strings.TrimSpace(redactSecretsMultiline(text, token))
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// sanitizeTransportError redacts secrets from a transport error while keeping
// its error chain (errUnavailable, context cancellation and the original error).
func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		if err == context.DeadlineExceeded {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %w: %w", errUnavailable, context.DeadlineExceeded, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		if err == context.Canceled {
			return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		return fmt.Errorf("%w: %w: %w", errUnavailable, context.Canceled, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
	}
	return fmt.Errorf("%w: %w", errUnavailable, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
}
