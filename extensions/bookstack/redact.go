package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

// isInvisibleFormatRune reports whether r is a BiDi override or a character that renders as nothing on its own
// (zero-width space, BOM, word joiner, soft hyphen, invisible math operators). ZWNJ and ZWJ stay because they are part
// of legitimate Persian, Indic and emoji text.
func isInvisibleFormatRune(r rune) bool {
	if isBiDiRune(r) {
		return true
	}
	switch {
	case r == 0x00AD, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	default:
		return false
	}
}

// sanitizeMultilineExport removes control characters, BiDi overrides and invisible format characters while keeping line
// breaks, so exported Markdown stays line-oriented.
func sanitizeMultilineExport(s string) string {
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
		case r == '\t':
			b.WriteByte(' ')
		case r == 0 || unicode.IsControl(r) || isInvisibleFormatRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWordByte(b byte) bool {
	return isASCIILetter(b) || (b >= '0' && b <= '9') || b == '_'
}

func asciiWordAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	if !strings.EqualFold(text[i:i+len(word)], word) {
		return false
	}
	return i+len(word) == len(text) || !isWordByte(text[i+len(word)])
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '"', '\'', ')', ']', ';', ',', '\\':
		return true
	default:
		return false
	}
}

const redactedMarker = "[REDACTED]"

var schemeProseWords = map[string]bool{
	"a": true, "an": true, "and": true, "api": true, "are": true, "auth": true,
	"authentication": true, "authorization": true, "example": true, "examples": true,
	"flow": true, "flows": true, "for": true, "format": true, "formatting": true,
	"handling": true, "header": true, "headers": true, "http": true, "https": true,
	"in": true, "is": true, "method": true, "methods": true, "mode": true, "on": true,
	"only": true, "or": true, "page": true, "pages": true, "request": true, "requests": true,
	"response": true, "scheme": true, "setup": true, "string": true, "support": true,
	"the": true, "token": true, "tokens": true, "usage": true, "user": true, "users": true,
	"value": true, "values": true, "with": true,
}

func isSchemeProseWord(v string) bool {
	return schemeProseWords[strings.ToLower(v)]
}

func isSchemeProseAt(text string, start, end int) bool {
	word := strings.ToLower(text[start:end])
	if word == "token" {
		j := end
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		return j > end && j < len(text) && text[j] >= 'a' && text[j] <= 'z'
	}
	return schemeProseWords[word]
}

// redactHeaderValue removes the value following a credential header or auth scheme keyword while preserving the
// keyword, optional scheme token and every line break.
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
				if strings.HasPrefix(text[secretStart:], redactedMarker) {
					b.WriteString(text[i : secretStart+len(redactedMarker)])
					i = secretStart + len(redactedMarker)
					continue
				}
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
				if end > secretStart {
					if !header && (keyword == "bearer" || keyword == "basic") && isSchemeProseAt(text, secretStart, end) {
						// Leave ordinary prose such as "Basic setup" unchanged.
					} else {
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

func asciiExactWordAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) || text[i:i+len(word)] != word {
		return false
	}
	return i+len(word) == len(text) || !isWordByte(text[i+len(word)])
}

// redactTokenScheme redacts the value after a standalone Token auth scheme while leaving lowercase prose untouched.
func redactTokenScheme(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiExactWordAt(text, i, "Token") {
			j := i + len("Token")
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > j {
				if strings.HasPrefix(text[k:], redactedMarker) {
					b.WriteString(text[i : k+len(redactedMarker)])
					i = k + len(redactedMarker)
					continue
				}
				if k < len(text) && (text[k] == '"' || text[k] == '\'') {
					quote := text[k]
					end := k + 1
					for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
						end++
					}
					if end < len(text) && text[end] == quote {
						end++
					}
					b.WriteString(text[i:k])
					b.WriteString(redactedMarker)
					i = end
					continue
				}
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > k {
					b.WriteString(text[i:k])
					b.WriteString(redactedMarker)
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

func isURLUserinfoDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '(', '[', '{', '<', ',', ';', '=', '"', '\'':
		return true
	default:
		return false
	}
}

func urlAuthorityEnd(text string, start int) int {
	sep := start
	for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
		text[sep] != ' ' && text[sep] != '\t' && text[sep] != '\n' && text[sep] != '\r' &&
		text[sep] != '"' && text[sep] != '\'' && text[sep] != '\\' &&
		text[sep] != ')' && text[sep] != ']' && text[sep] != '>' && text[sep] != '<' {
		sep++
	}
	return sep
}

// redactURLUserInfo replaces the userinfo span between scheme:// or a protocol-relative // and the last '@' before
// the path, so a password containing '@' stays hidden and line breaks are never consumed.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], "://") {
			start := i + 3
			sep := urlAuthorityEnd(text, start)
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i:start])
				b.WriteString(redactedMarker + "@")
				i = start + at + 1
				continue
			}
		} else if strings.HasPrefix(text[i:], "//") && (i == 0 || isURLUserinfoDelim(text[i-1])) {
			start := i + 2
			sep := urlAuthorityEnd(text, start)
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i:start])
				b.WriteString(redactedMarker + "@")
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
	source := raw
	if !strings.Contains(source, "://") {
		source = "http://" + source
	}
	u, err := url.Parse(source)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if idx := strings.Index(source, "://"); idx >= 0 {
		rest := source[idx+3:]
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

// redactSecretsPreserveLines removes controls, BiDi overrides and invisible format characters while keeping line
// breaks, then removes the configured token parts, proxy credentials, authorization headers and URL userinfo so an
// inserted invisible character cannot hide a credential from redaction.
func redactSecretsPreserveLines(text, tokenID, tokenSecret string) string {
	if text == "" {
		return ""
	}
	text = sanitizeMultilineExport(text)
	text = redactURLUserInfo(text)
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, tokenID)
	addSecretVariants(secretSet, tokenSecret)
	for _, key := range proxyEnvVars {
		collectProxyURLSecrets(secretSet, os.Getenv(key))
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
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	text = redactHeaderValue(text, "proxy-authorization", true)
	text = redactHeaderValue(text, "authorization", true)
	text = redactHeaderValue(text, "token", true)
	text = redactTokenScheme(text)
	text = redactHeaderValue(text, "bearer", false)
	text = redactHeaderValue(text, "basic", false)
	return text
}

// redactSecrets removes credentials from a single-line value and collapses line breaks to spaces.
func redactSecrets(text, tokenID, tokenSecret string) string {
	return sanitizeSingleLine(redactSecretsPreserveLines(text, tokenID, tokenSecret))
}

// cleanMultilineRedacted removes controls and BiDi overrides while keeping line breaks, then redacts credentials.
func cleanMultilineRedacted(text, tokenID, tokenSecret string) string {
	return sanitizeMultilineExport(redactSecretsPreserveLines(text, tokenID, tokenSecret))
}

func hasURLCredentials(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return true
	}
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	return strings.Contains(rest, "@")
}

func hasURLFormatRune(raw string) bool {
	return strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiRune(r) || isInvisibleFormatRune(r) || unicode.Is(unicode.Cf, r)
	}) || strings.ContainsAny(raw, `\`)
}

// safeLink validates an https page link and drops any link carrying credentials, invisible format characters or a
// configured secret.
func safeLink(raw, tokenID, tokenSecret string) string {
	link := safePageLink(raw)
	if link == "" || hasURLCredentials(link) || hasURLFormatRune(link) {
		return ""
	}
	if redactSecretsPreserveLines(link, tokenID, tokenSecret) != link {
		return ""
	}
	return link
}

// safeLinkForBase is safeLink for a link that must share the configured instance origin and path prefix.
func safeLinkForBase(base, raw, tokenID, tokenSecret string) string {
	link := safePageLinkForBase(base, raw)
	if link == "" || hasURLCredentials(link) || hasURLFormatRune(link) {
		return ""
	}
	if redactSecretsPreserveLines(link, tokenID, tokenSecret) != link {
		return ""
	}
	return link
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

// clipOutput bounds text to both maxRunes characters and maxBytes UTF-8 bytes, appending an ellipsis when cut.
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
