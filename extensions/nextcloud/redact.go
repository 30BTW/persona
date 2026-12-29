package main

import (
	"encoding/base64"
	"net/url"
	"os"
	"sort"
	"strings"
	"unicode"
)

const redactedMarker = "[REDACTED]"

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators and other format controls). ZWNJ and ZWJ
// stay because they are part of legitimate Persian, Indic and emoji text.
func isInvisibleFormat(r rune) bool {
	if isBiDiControl(r) {
		return true
	}
	switch r {
	case 0x00AD, 0x180E, 0x200B, 0x2060, 0xFEFF:
		return true
	}
	if r >= 0x2061 && r <= 0x2064 {
		return true
	}
	if unicode.Is(unicode.Cf, r) && r != 0x200C && r != 0x200D {
		return true
	}
	return false
}

// normalizeMultiline removes control characters, BiDi overrides, U+200B and
// other invisible format characters while preserving line breaks, so a secret
// split by a removable character reassembles before redaction. Tabs become
// spaces and every Unicode line separator becomes '\n'.
func normalizeMultiline(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\u0085", "\n")
	s = strings.ReplaceAll(s, "\u2028", "\n")
	s = strings.ReplaceAll(s, "\u2029", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r) || isInvisibleFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stripAllFormat removes every Unicode format character, including joiners and
// tag characters, so a secret split by any of them is detected before it can
// be reassembled by a reader. It keeps line breaks.
func stripAllFormat(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r >= 0x180B && r <= 0x180D:
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || isInvisibleFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hexValue(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b, true
	case b >= 'A' && b <= 'F':
		return b + ('a' - 'A'), true
	case b >= 'a' && b <= 'f':
		return b, true
	default:
		return 0, false
	}
}

// canonicalPercentHex lowercases the two hexadecimal digits of every percent
// escape without changing the byte length of s, so percent-encoded credentials
// match regardless of hex letter case.
func canonicalPercentHex(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] != '%' {
			continue
		}
		hi, ok1 := hexValue(b[i+1])
		lo, ok2 := hexValue(b[i+2])
		if ok1 && ok2 {
			b[i+1], b[i+2] = hi, lo
			i += 2
		}
	}
	return string(b)
}

func normalizedSecretVariants(s string) []string {
	if s == "" {
		return nil
	}
	variants := []string{s}
	normalized := normalizeMultiline(s)
	if normalized != "" && normalized != s {
		variants = append(variants, normalized)
	}
	stripped := stripAllFormat(s)
	if stripped != "" && stripped != s && stripped != normalized {
		variants = append(variants, stripped)
	}
	return variants
}

func registerSecretVariant(dst map[string]struct{}, variant string) {
	dst[variant] = struct{}{}
	if q := url.QueryEscape(variant); q != "" {
		dst[q] = struct{}{}
	}
	if p := url.PathEscape(variant); p != "" {
		dst[p] = struct{}{}
	}
}

// addSecretVariants registers the original secret and its normalized and
// format-stripped forms, each also as QueryEscape and PathEscape variants, so
// credentials containing invisible format characters still match normalized
// text.
func addSecretVariants(dst map[string]struct{}, s string) {
	for _, variant := range normalizedSecretVariants(s) {
		registerSecretVariant(dst, variant)
	}
}

// addSecretVariantsMinLen registers the same variants as addSecretVariants,
// but checks each variant's own length against minLen before registering it
// and its escaped forms. A short fragment hidden behind invisible format
// characters therefore cannot expand into a common word that over-redacts
// ordinary text and file paths.
func addSecretVariantsMinLen(dst map[string]struct{}, s string, minLen int) {
	for _, variant := range normalizedSecretVariants(s) {
		if len(variant) < minLen {
			continue
		}
		registerSecretVariant(dst, variant)
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme, and adds username and password
// components separately when they are long enough not to be common words.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		if rawUI := u.User.String(); rawUI != "" {
			addSecretVariantsMinLen(dst, rawUI, 5)
			if uPart, pPart, ok := strings.Cut(rawUI, ":"); ok {
				addSecretVariantsMinLen(dst, uPart, 5)
				addSecretVariantsMinLen(dst, pPart, 5)
			}
		}
		addSecretVariantsMinLen(dst, u.User.Username(), 5)
		if pass, ok := u.User.Password(); ok {
			addSecretVariantsMinLen(dst, pass, 5)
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
			addSecretVariantsMinLen(dst, auth, 5)
			if uPart, pPart, ok := strings.Cut(auth, ":"); ok {
				addSecretVariantsMinLen(dst, uPart, 5)
				addSecretVariantsMinLen(dst, pPart, 5)
			}
		}
	}
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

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

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isCredentialTokenByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '-' || c == '_' || c == '.' || c == '/' || c == '+' || c == '=' || c == '~'
}

func tokenMixedSignal(value string) bool {
	hasLower, hasUpper, hasDigit := false, false, false
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	return hasDigit || (hasLower && hasUpper)
}

// looksLikeCredentialToken reports whether the single token after a bare
// Bearer or Basic keyword looks like a credential rather than ordinary prose
// or a filename. A lone '.', '-' or '/' is not a credential signal.
func looksLikeCredentialToken(value string) bool {
	if len(value) < 6 {
		return false
	}
	hasLower, hasUpper := false, false
	nonInitialUpper := 0
	caseTransitions := 0
	prevClass := byte(0)
	strong := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !isCredentialTokenByte(c) {
			return false
		}
		class := byte(0)
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
			class = 2
			if i > 0 {
				nonInitialUpper++
			}
		case c >= 'a' && c <= 'z':
			hasLower = true
			class = 1
		case c >= '0' && c <= '9', c == '=', c == '+', c == '_', c == '~':
			strong = true
		}
		if class != 0 {
			if prevClass != 0 && class != prevClass {
				caseTransitions++
			}
			prevClass = class
		} else {
			prevClass = 0
		}
	}
	if strong {
		return true
	}
	if hasLower && hasUpper && nonInitialUpper >= 2 && nonInitialUpper*3 >= len(value) && caseTransitions >= 3 {
		return true
	}
	// JWT-like multi-segment tokens: at least three parts with substantial,
	// mixed first and second segments.
	if parts := strings.Split(value, "."); len(parts) >= 3 && len(value) >= 16 && len(parts[0]) >= 8 && len(parts[1]) >= 8 && len(parts[2]) >= 1 {
		if tokenMixedSignal(parts[0]) && tokenMixedSignal(parts[1]) {
			return true
		}
	}
	// Long random tokens without filename punctuation.
	if len(value) >= 20 && !strings.ContainsAny(value, "./-") {
		return true
	}
	return false
}

// bareCredentialInterval returns the span of one credential-shaped token or
// quoted value immediately after a bare Bearer or Basic keyword.
func bareCredentialInterval(text string, secretStart int) (int, int, bool) {
	if secretStart >= len(text) {
		return 0, 0, false
	}
	if text[secretStart] == '"' || text[secretStart] == '\'' {
		quote := text[secretStart]
		end := secretStart + 1
		for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
			end++
		}
		inner := text[secretStart+1 : end]
		if end < len(text) && text[end] == quote {
			end++
		}
		if looksLikeCredentialToken(inner) {
			return secretStart, end, true
		}
		return 0, 0, false
	}
	if strings.IndexByte("([{<", text[secretStart]) >= 0 {
		innerStart := secretStart + 1
		end := innerStart
		for end < len(text) && isCredentialTokenByte(text[end]) {
			end++
		}
		if end > innerStart && looksLikeCredentialToken(text[innerStart:end]) {
			return innerStart, end, true
		}
		return 0, 0, false
	}
	end := secretStart
	for end < len(text) && isCredentialTokenByte(text[end]) {
		end++
	}
	if end > secretStart && looksLikeCredentialToken(text[secretStart:end]) {
		return secretStart, end, true
	}
	return 0, 0, false
}

func isURLCredentialStop(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '\v', '\f':
		return true
	}
	return false
}

type redactInterval struct {
	start int
	end   int
}

func collectExplicitIntervals(text string, secrets []string, dst *[]redactInterval) {
	if len(secrets) == 0 {
		return
	}
	canonText := canonicalPercentHex(text)
	for _, secret := range secrets {
		canonSecret := canonicalPercentHex(secret)
		if canonSecret == "" || len(canonSecret) > len(canonText) {
			continue
		}
		for pos := 0; pos+len(canonSecret) <= len(canonText); {
			idx := strings.Index(canonText[pos:], canonSecret)
			if idx < 0 {
				break
			}
			at := pos + idx
			*dst = append(*dst, redactInterval{at, at + len(canonSecret)})
			pos = at + 1
		}
	}
}

func collectHeaderIntervals(text, keyword string, header bool, dst *[]redactInterval) {
	for i := 0; i < len(text); {
		prevWord := i > 0 && isASCIIWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			sawColon := false
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				sawColon = true
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k > j && (!header || sawColon) {
				secretStart := k
				if header {
					if keyword == "authorization" || keyword == "proxy-authorization" {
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
					end := secretStart
					for end < len(text) && text[end] != '\r' && text[end] != '\n' {
						end++
					}
					if end > secretStart {
						*dst = append(*dst, redactInterval{secretStart, end})
						i = end
						continue
					}
				} else if start, end, ok := bareCredentialInterval(text, secretStart); ok {
					*dst = append(*dst, redactInterval{start, end})
					i = end
					continue
				}
			}
		}
		i++
	}
}

func collectURLIntervals(text string, dst *[]redactInterval) {
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			return
		}
		sep := i + idx
		start := sep + 3
		end := start
		for end < len(text) && !isURLCredentialStop(text[end]) {
			end++
		}
		authority := text[start:end]
		if at := strings.LastIndexByte(authority, '@'); at > 0 {
			*dst = append(*dst, redactInterval{start, start + at})
		}
		i = end
	}
}

func mergeRedactionIntervals(intervals []redactInterval) []redactInterval {
	if len(intervals) < 2 {
		return intervals
	}
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].start != intervals[j].start {
			return intervals[i].start < intervals[j].start
		}
		return intervals[i].end > intervals[j].end
	})
	merged := make([]redactInterval, 0, len(intervals))
	for _, iv := range intervals {
		if iv.start >= iv.end {
			continue
		}
		if len(merged) == 0 || iv.start > merged[len(merged)-1].end {
			merged = append(merged, iv)
			continue
		}
		if iv.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = iv.end
		}
	}
	return merged
}

func applyRedactionIntervals(text string, intervals []redactInterval, marker string) string {
	if len(intervals) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for _, iv := range intervals {
		if iv.start < pos {
			continue
		}
		b.WriteString(text[pos:iv.start])
		b.WriteString(marker)
		pos = iv.end
	}
	b.WriteString(text[pos:])
	return b.String()
}

func markerContainsSecret(marker string, secrets []string) bool {
	lower := strings.ToLower(marker)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(lower, strings.ToLower(secret)) {
			return true
		}
	}
	return false
}

// chooseRedactionMarker picks a replacement marker that contains none of the
// configured secrets, so a short secret such as A or RED is never written back
// into the output through the marker itself.
func chooseRedactionMarker(secrets []string) string {
	for _, candidate := range []string{"[REDACTED]", "[REMOVED]", "[HIDDEN]", "[MASKED]", "[FILTERED]", "[OMITTED]", "[XXXX]", "[####]", "[****]"} {
		if !markerContainsSecret(candidate, secrets) {
			return candidate
		}
	}
	used := map[rune]bool{}
	for _, secret := range secrets {
		for _, r := range strings.ToLower(secret) {
			used[r] = true
		}
	}
	var runes []rune
	for r := 'A'; r <= 'Z'; r++ {
		runes = append(runes, r)
	}
	for r := '0'; r <= '9'; r++ {
		runes = append(runes, r)
	}
	for r := '!'; r <= '~'; r++ {
		if r != '[' && r != ']' {
			runes = append(runes, r)
		}
	}
	for r := rune(0x00A1); r < 0x2000; r++ {
		if unicode.IsPrint(r) && !unicode.IsSpace(r) {
			runes = append(runes, r)
		}
	}
	for _, r := range runes {
		if used[unicode.ToLower(r)] {
			continue
		}
		marker := strings.Repeat(string(r), 4)
		if !markerContainsSecret(marker, secrets) {
			return marker
		}
	}
	return strings.Repeat("\uFFFD", 4)
}

func collectSecretSet(username, password string) []string {
	secretSet := map[string]struct{}{}
	if password != "" {
		addSecretVariants(secretSet, password)
		if username != "" {
			for _, user := range normalizedSecretVariants(username) {
				for _, pass := range normalizedSecretVariants(password) {
					encoded := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
					addSecretVariants(secretSet, encoded)
				}
			}
		}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		collectProxyURLSecrets(secretSet, os.Getenv(envKey))
	}
	secrets := make([]string, 0, len(secretSet))
	for s := range secretSet {
		if s != "" {
			secrets = append(secrets, s)
		}
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i]) != len(secrets[j]) {
			return len(secrets[i]) > len(secrets[j])
		}
		return secrets[i] < secrets[j]
	})
	return secrets
}

// redactPlainSecrets collects all explicit secret spans, auth header values,
// bare Bearer/Basic credential tokens and non-empty URL userinfo spans on the
// same normalized text, merges overlapping or adjacent spans and replaces each
// merged span once with a marker that contains none of the secrets.
func redactPlainSecrets(text, username, password string) string {
	secrets := collectSecretSet(username, password)
	marker := chooseRedactionMarker(secrets)
	var intervals []redactInterval
	collectExplicitIntervals(text, secrets, &intervals)
	collectHeaderIntervals(text, "proxy-authorization", true, &intervals)
	collectHeaderIntervals(text, "authorization", true, &intervals)
	collectHeaderIntervals(text, "x-api-key", true, &intervals)
	collectHeaderIntervals(text, "bearer", false, &intervals)
	collectHeaderIntervals(text, "basic", false, &intervals)
	collectURLIntervals(text, &intervals)
	return applyRedactionIntervals(text, mergeRedactionIntervals(intervals), marker)
}

// redactMultiline normalizes text first (control characters, BiDi overrides,
// U+200B and invisible format characters are removed; line breaks are kept)
// and then redacts credentials. A copy with every format character removed
// catches secrets split by joiners or other format characters; ordinary joiner
// text stays intact when no additional secret appears only in that copy.
func redactMultiline(text, username, password string) string {
	if text == "" {
		return ""
	}
	cleaned := normalizeMultiline(text)
	redacted := redactPlainSecrets(cleaned, username, password)
	cfStripped := stripAllFormat(cleaned)
	if cfStripped != cleaned {
		redactedCF := redactPlainSecrets(cfStripped, username, password)
		if redactedCF != cfStripped && stripAllFormat(redacted) != redactedCF {
			return redactedCF
		}
	}
	return redacted
}

// redactInline normalizes to a single line and redacts credentials.
func redactInline(text, username, password string) string {
	return sanitizeSingleLine(redactMultiline(text, username, password))
}

// redactSecrets removes configured and generic credentials from a single-line
// message before it is shown or returned.
func redactSecrets(text, username, password string) string {
	return sanitizeSingleLine(redactMultiline(text, username, password))
}
