package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
	"unicode"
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

// hasUnsafeRune rejects whitespace, control and BiDi formatting characters in
// identifiers and credentials.
func hasUnsafeRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
	})
}

// asciiWordAt reports whether word starts at i using ASCII case folding only.
// It compares the original bytes instead of lowercasing the string, which would
// change byte offsets for Unicode runes whose fold changes length.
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

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']' || b == ';' || b == ','
}

// looksLikeCredentialToken reports whether value after a bare Bearer or Basic
// keyword looks like a credential rather than ordinary prose ("Basic
// concepts", "the bearer of bad news").
func looksLikeCredentialToken(value string) bool {
	if len(value) < 6 {
		return false
	}
	hasUpper, hasLower := false, false
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/', c == '+', c == '=':
			return true
		default:
			return false
		}
	}
	return hasUpper && hasLower
}

// redactHeaderValue removes the value following a credential header or auth
// scheme keyword while preserving the keyword, optional scheme token, and
// original UTF-8 byte offsets. Credential headers redact through the end of
// the line so multi-part schemes (Digest, AWS4, OAuth) cannot leave fields.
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
				if header {
					if keyword == "authorization" || keyword == "proxy-authorization" {
						// Preserve a single auth scheme token (Bearer/Basic/Digest/...) followed by whitespace.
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
						b.WriteString(text[i:secretStart])
						b.WriteString("[REDACTED]")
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
						b.WriteString("[REDACTED]")
						i = end
						continue
					}
					end := secretStart
					for end < len(text) && !isSecretStop(text[end]) {
						end++
					}
					if end > secretStart && looksLikeCredentialToken(text[secretStart:end]) {
						b.WriteString(text[i:secretStart])
						b.WriteString("[REDACTED]")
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

// redactURLUserInfo replaces the userinfo span between scheme:// and the last
// '@' before the path, so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' &&
				text[sep] != '\\' && text[sep] != '\n' && text[sep] != '\r' {
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("[REDACTED]@")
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

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme (Go's proxy parser accepts
// user:pass@host:port), and adds long enough username and password components
// separately so short common words are not replaced everywhere.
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

// redactSecrets removes the configured token, proxy credentials and common
// authorization header values from text before it is shown or returned.
func redactSecrets(text, token string) string {
	// Redact the whole userinfo span before any value replacement inserts
	// brackets that would truncate the authority scan.
	text = redactURLUserInfo(text)
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, token)
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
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
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	text = redactHeaderValue(text, "proxy-authorization", true)
	text = redactHeaderValue(text, "authorization", true)
	text = redactHeaderValue(text, "x-api-key", true)
	text = redactHeaderValue(text, "bearer", false)
	text = redactHeaderValue(text, "basic", false)
	return text
}
