package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
	"unicode"
)

const redactedMarker = "[REDACTED]"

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

// labelHasVisibleRune reports whether a cleaned label contains a rune a person
// can see, rejecting labels made only of whitespace, controls or invisible
// formats.
func labelHasVisibleRune(s string) bool {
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
// format characters while keeping line breaks for Markdown export.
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

// cleanLibraryLabel normalizes a label returned by Todoist for display and
// matching. Control characters, BiDi overrides and invisible format characters
// are dropped.
func cleanLibraryLabel(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// normalizeLabelFilter validates and cleans a caller-provided label. The raw
// value must fit maxLabelRunes runes, and after cleaning and trimming the label
// must be non-empty and still within maxLabelRunes runes.
func normalizeLabelFilter(raw string) (string, bool) {
	if len([]rune(raw)) > maxLabelRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || len([]rune(clean)) > maxLabelRunes || !labelHasVisibleRune(clean) {
		return "", false
	}
	return clean, true
}

// cleanDisplayLabel cleans a stored label and redacts secrets after cleaning
// so an invisible character cannot split a secret past redaction and then be
// removed by cleaning.
func cleanDisplayLabel(raw, token string) string {
	return strings.TrimSpace(redactSecrets(cleanLibraryLabel(raw), token))
}

func isRedactionMarker(s string) bool {
	s = strings.TrimSpace(s)
	return strings.EqualFold(s, redactedMarker) || strings.EqualFold(s, "[redacted]")
}

// labelSafeForControl reports whether a cleaned label can enter popular label
// controls, page state and clickable actions without leaking a secret or a
// redaction marker.
func labelSafeForControl(label, token string) bool {
	if label == "" || len([]rune(label)) > maxLabelRunes || !labelHasVisibleRune(label) {
		return false
	}
	if redactSecrets(label, token) != label {
		return false
	}
	return !isRedactionMarker(label)
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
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

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']' || b == ';' || b == ','
}

// looksLikeCredentialToken reports whether value after a bare Bearer or Basic
// keyword looks like a credential rather than ordinary prose.
func looksLikeCredentialToken(value string) bool {
	if len(value) < 6 {
		return false
	}
	strong := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/', c == '+', c == '=':
			strong = true
		default:
			return false
		}
	}
	return strong || len(value) >= 20
}

// redactHeaderValue removes the value following a credential header or auth
// scheme keyword while preserving the keyword, optional scheme token and
// original byte offsets. Credential headers redact through the end of the line
// so multi-part schemes cannot leave fields behind.
func redactHeaderValue(text, keyword string, header bool) string {
	var b strings.Builder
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
						for schemeEnd < len(text) && ((text[schemeEnd] >= 'a' && text[schemeEnd] <= 'z') || (text[schemeEnd] >= 'A' && text[schemeEnd] <= 'Z')) {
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
						b.WriteString(text[i:secretStart])
						b.WriteString(redactedMarker)
						i = end
						continue
					}
				} else {
					if secretStart < len(text) && (text[secretStart] == '"' || text[secretStart] == '\'') {
						quote := text[secretStart]
						end := secretStart + 1
						for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
							end++
						}
						if end < len(text) && text[end] == quote {
							end++
						}
						b.WriteString(text[i:secretStart])
						b.WriteString(redactedMarker)
						i = end
						continue
					}
					end := secretStart
					for end < len(text) && !isSecretStop(text[end]) {
						end++
					}
					if end > secretStart && looksLikeCredentialToken(text[secretStart:end]) {
						b.WriteString(text[i:secretStart])
						b.WriteString(redactedMarker)
						i = end
						continue
					}
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '\v', '\f', '"', '\'', '<', '>':
		return true
	}
	return false
}

func isURLTokenStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\v', '\f', '"', '\'', '<', '>', '`':
		return true
	}
	return false
}

func isSchemeByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '+' || b == '-' || b == '.'
}

func credentialKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	switch key {
	case "token", "access_token", "refresh_token", "auth_token", "session_token", "api_token",
		"api-token", "access-token", "auth-token", "x-api-token", "x-auth-token",
		"api_key", "api-key", "apikey", "secret_key", "private_key", "passphrase",
		"password", "passwd", "secret", "client_secret", "pwd", "auth", "authorization",
		"key", "sig", "signature":
		return true
	}
	return false
}

func urlQueryHasCredential(query string) bool {
	for _, part := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' || r == ';' }) {
		key, value, ok := strings.Cut(part, "=")
		if ok && strings.TrimSpace(value) != "" && credentialKey(key) {
			return true
		}
	}
	return false
}

// redactCredentialURLs clears any URL that carries userinfo credentials or a
// credential query parameter so a credentialed URL is never emitted. URLs
// without credentials stay unchanged.
func redactCredentialURLs(text string) string {
	if !strings.Contains(text, "//") {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], "//")
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		sep := i + idx
		start := sep
		if sep > i && text[sep-1] == ':' {
			s := sep - 1
			for s > i && isSchemeByte(text[s-1]) {
				s--
			}
			if s < sep-1 {
				start = s
			}
		}
		authStart := sep + 2
		end := authStart
		for end < len(text) && !isURLAuthorityStop(text[end]) {
			end++
		}
		authority := text[authStart:end]
		urlEnd := end
		for urlEnd < len(text) && !isURLTokenStop(text[urlEnd]) {
			urlEnd++
		}
		credential := strings.Contains(authority, "@")
		if !credential {
			if q := strings.IndexByte(text[end:urlEnd], '?'); q >= 0 && urlQueryHasCredential(text[end+q+1:urlEnd]) {
				credential = true
			}
		}
		if credential {
			b.WriteString(text[i:start])
			b.WriteString(redactedMarker)
			i = urlEnd
			continue
		}
		b.WriteString(text[i:end])
		i = end
	}
	return b.String()
}

// redactKeyValues removes values after common credential key=value or key: value
// pairs while keeping the key and separator.
func redactKeyValues(text string) string {
	keys := []string{
		"client_secret", "refresh_token", "access_token", "auth_token", "session_token",
		"api_token", "api-token", "access-token", "auth-token", "x-api-token", "x-auth-token",
		"api_key", "api-key", "apikey", "secret_key", "private_key", "passphrase",
		"password", "passwd", "secret", "token", "pwd",
	}
	var b strings.Builder
	for i := 0; i < len(text); {
		matched := ""
		for _, key := range keys {
			if i > 0 && isASCIIWordByte(text[i-1]) && text[i-1] != '_' && text[i-1] != '-' {
				continue
			}
			if asciiWordAt(text, i, key) {
				matched = key
				break
			}
		}
		if matched == "" {
			b.WriteByte(text[i])
			i++
			continue
		}
		j := i + len(matched)
		k := j
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k >= len(text) || (text[k] != '=' && text[k] != ':') {
			b.WriteByte(text[i])
			i++
			continue
		}
		k++
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k < len(text) && (text[k] == '\r' || text[k] == '\n') {
			if text[k] == '\r' && k+1 < len(text) && text[k+1] == '\n' {
				k += 2
			} else {
				k++
			}
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
		}
		if k >= len(text) || text[k] == '\r' || text[k] == '\n' {
			b.WriteString(text[i:k])
			i = k
			continue
		}
		valueStart := k
		if strings.HasPrefix(text[valueStart:], redactedMarker) {
			end := valueStart + len(redactedMarker)
			b.WriteString(text[i:end])
			i = end
			continue
		}
		var valueEnd int
		if text[k] == '"' || text[k] == '\'' {
			quote := text[k]
			valueEnd = k + 1
			for valueEnd < len(text) && text[valueEnd] != quote && text[valueEnd] != '\r' && text[valueEnd] != '\n' {
				valueEnd++
			}
			if valueEnd < len(text) && text[valueEnd] == quote {
				valueEnd++
			}
		} else {
			valueEnd = k
			for valueEnd < len(text) {
				c := text[valueEnd]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '"' || c == '\'' || c == '&' ||
					c == ';' || c == ',' || c == ')' || c == ']' || c == '}' || c == '>' || c == '`' {
					break
				}
				valueEnd++
			}
		}
		if valueEnd <= valueStart {
			b.WriteString(text[i:valueEnd])
			i = valueEnd
			continue
		}
		value := strings.Trim(text[valueStart:valueEnd], "\"'")
		if value == "" || strings.HasPrefix(value, redactedMarker) {
			b.WriteString(text[i:valueEnd])
			i = valueEnd
			continue
		}
		b.WriteString(text[i:valueStart])
		b.WriteString(redactedMarker)
		i = valueEnd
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
				if len(pPart) >= 5 {
					addSecretVariants(dst, pPart)
				}
			}
		}
		if user := u.User.Username(); len(user) >= 5 {
			addSecretVariants(dst, user)
		}
		if pass, ok := u.User.Password(); ok && len(pass) >= 5 {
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
				if len(pPart) >= 5 {
					addSecretVariants(dst, pPart)
				}
			}
		}
	}
}

// stripHiddenForRedaction removes control characters (except line breaks and
// tabs), BiDi overrides and invisible format characters so a secret split by a
// removable character reassembles before redaction. Keeping line breaks lets
// multiline output preserve its shape.
func stripHiddenForRedaction(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return r
		case r == '\u2028' || r == '\u2029':
			return -1
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// stripAllFormat removes every Unicode format character, including joiners and
// tag characters, so a secret split by any of them is detected before it can
// be reassembled by a reader. It keeps line breaks and tabs.
func stripAllFormat(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return r
		case r == '\u2028' || r == '\u2029':
			return -1
		case r >= 0x180B && r <= 0x180D:
			return -1
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// replaceSecretOutsideMarker replaces secret with marker while leaving
// occurrences that overlap an existing redaction marker untouched, so
// redaction stays idempotent even when the secret is a substring of the marker.
func replaceSecretOutsideMarker(text, secret, marker string) string {
	if secret == "" || !strings.Contains(text, secret) {
		return text
	}
	var intervals [][2]int
	for pos := 0; ; {
		idx := strings.Index(text[pos:], marker)
		if idx < 0 {
			break
		}
		start := pos + idx
		intervals = append(intervals, [2]int{start, start + len(marker)})
		pos = start + len(marker)
	}
	var b strings.Builder
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], secret)
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		at := i + idx
		end := at + len(secret)
		inside := false
		for _, iv := range intervals {
			if at < iv[1] && end > iv[0] {
				inside = true
				break
			}
		}
		if inside {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		b.WriteString(text[i:at])
		b.WriteString(marker)
		i = end
	}
	return b.String()
}

// redactSecrets removes credentialed URLs, the configured token, proxy
// credentials, authorization header values and common credential key=value
// pairs from text before it is shown or returned. Hidden format and control
// characters are removed first so a split secret reassembles before redaction;
// a copy with every format character removed catches secrets split by joiners
// or other format characters while ordinary joiner text stays intact.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	cleaned := stripHiddenForRedaction(text)
	cfStripped := stripAllFormat(cleaned)
	if cfStripped != cleaned {
		if redacted := redactPlainSecrets(cfStripped, token); redacted != cfStripped {
			return redacted
		}
	}
	return redactPlainSecrets(cleaned, token)
}

func redactPlainSecrets(text, token string) string {
	text = redactCredentialURLs(text)
	secretSet := map[string]struct{}{}
	if token != "" {
		addSecretVariants(secretSet, token)
		secretSet["Bearer "+token] = struct{}{}
		secretSet["Basic "+basicToken(token)] = struct{}{}
		secretSet[basicToken(token)] = struct{}{}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		collectProxyURLSecrets(secretSet, os.Getenv(envKey))
	}
	if len(secretSet) > 0 {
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
		for _, s := range secrets {
			text = replaceSecretOutsideMarker(text, s, redactedMarker)
		}
	}
	text = redactHeaderValue(text, "proxy-authorization", true)
	text = redactHeaderValue(text, "authorization", true)
	text = redactHeaderValue(text, "x-api-key", true)
	text = redactHeaderValue(text, "bearer", false)
	text = redactHeaderValue(text, "basic", false)
	text = redactKeyValues(text)
	return text
}
