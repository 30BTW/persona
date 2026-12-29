package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
)

// asciiFoldByte lowercases only ASCII A-Z bytes. Multi-byte runes are never
// rewritten, so byte offsets always refer to the original message.
func asciiFoldByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func asciiWordAt(s string, i int, word string) bool {
	if i < 0 || i+len(word) > len(s) {
		return false
	}
	for j := 0; j < len(word); j++ {
		if asciiFoldByte(s[i+j]) != word[j] {
			return false
		}
	}
	return true
}

// isAuthorityTerminator reports bytes that end a URL authority (host[:port] or
// userinfo) when scanning an error message.
func isAuthorityTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}

// redactURLUserInfo replaces every userinfo span (user:password@) inside a URL
// authority while keeping the host and port. It scans original bytes and uses
// the last '@' so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		rel := strings.Index(text[i:], "://")
		if rel < 0 {
			b.WriteString(text[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(text) && !isAuthorityTerminator(text[authEnd]) {
			authEnd++
		}
		authority := text[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(text[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		b.WriteString(text[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ']', ',', ';':
		return true
	default:
		return false
	}
}

// redactHeaderValue removes the whole credential following an authorization
// header or auth scheme keyword, preserving an optional scheme such as
// "Bearer" and covering quoted values. The scan works on the original bytes,
// so a Unicode fold that changes UTF-8 length cannot shift offsets.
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
					// Preserve a single auth scheme token (Bearer/Basic/Token/...) followed by whitespace.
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
				if end > secretStart {
					b.WriteString(text[i:secretStart])
					b.WriteString("[REDACTED]")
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

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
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
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User == nil {
		return
	}
	if idx := strings.Index(raw, "://"); idx >= 0 {
		rest := raw[idx+3:]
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

// redactSecrets removes the configured API token, proxy credentials and
// common authorization header values before an error is shown.
func redactSecrets(text, token string) string {
	// Userinfo is redacted first so inserted brackets cannot truncate the
	// authority scan.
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
	for _, keyword := range []string{"proxy-authorization", "authorization", "x-api-key"} {
		text = redactHeaderValue(text, keyword, true)
	}
	for _, keyword := range []string{"bearer", "basic"} {
		text = redactHeaderValue(text, keyword, false)
	}
	return text
}
