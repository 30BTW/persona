package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
)

// asciiLowerByte lowercases an ASCII letter without touching multi-byte runes,
// so offsets always refer to the original byte slice.
func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasASCIIFoldPrefixAt(s string, pos int, lowerPrefix string) bool {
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

func isURLAuthorityTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']', '>', ',', ';':
		return true
	default:
		return false
	}
}

// redactURLUserinfo removes userinfo (user:pass@) from every URL authority
// while preserving the host and port. Scanning is byte-wise so a Unicode case
// expansion cannot shift offsets into the original string.
func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			b.WriteString(s[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(s) && !isURLAuthorityTerminator(s[authEnd]) {
			authEnd++
		}
		authority := s[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		b.WriteString(s[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '"' || b == '\'' || b == ')' || b == ']' || b == ',' || b == ';'
}

func redactHeaderValue(text, keyword string, header bool) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		wordBoundary := i == 0 || !isASCIIWordByte(text[i-1])
		if wordBoundary && hasASCIIFoldPrefixAt(text, i, keyword) {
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

// redactNetworkError removes the API token, ambient proxy credentials, and
// auth headers from transport errors. Prefix matching is byte-wise and
// ASCII-folded, so Unicode case expansion cannot shift offsets into the
// original message.
func redactNetworkError(message, secret string) string {
	message = redactURLUserinfo(message)
	secretSet := map[string]struct{}{}
	addSecretVariants(secretSet, secret)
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
			message = strings.ReplaceAll(message, s, "[REDACTED]")
		}
	}
	for _, kw := range []string{"proxy-authorization", "authorization", "x-api-key"} {
		message = redactHeaderValue(message, kw, true)
	}
	for _, kw := range []string{"bearer", "basic"} {
		message = redactHeaderValue(message, kw, false)
	}
	return message
}
