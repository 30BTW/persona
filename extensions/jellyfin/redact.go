package main

import (
	"net/url"
	"os"
	"sort"
	"strings"
)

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

// redactSecrets removes the configured token, ambient proxy credentials, and
// credential spans that can appear in transport errors. All scanning works on
// the original bytes: no whole-string lowercasing is done, so byte offsets
// never shift when a folded rune changes UTF-8 length.
func redactSecrets(message, token string) string {
	// Strip URL userinfo first so a password embedded in an authority cannot
	// survive in path/query text; then replace raw/escaped token and ambient
	// proxy credentials longest-first, followed by authorization headers and
	// standalone auth schemes.
	message = redactURLUserInfo(message)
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
			message = strings.ReplaceAll(message, s, "[REDACTED]")
		}
	}
	for _, keyword := range []string{
		"proxy-authorization",
		"x-mediabrowser-token",
		"x-emby-token",
		"authorization",
		"x-api-key",
		"api-key",
	} {
		message = redactHeaderValue(message, keyword, true)
	}
	for _, keyword := range []string{"bearer", "basic"} {
		message = redactHeaderValue(message, keyword, false)
	}
	return message
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func asciiWordAt(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	for j := range word {
		a, b := s[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// isHeaderStop ends a credential span in a header/error token. Spaces are
// allowed inside the value (for example "Bearer <token>"); the span ends at a
// newline or a closing delimiter the value cannot contain.
func isHeaderStop(b byte) bool {
	switch b {
	case '\r', '\n', '"', '\'', ')', ']', '}', ',', ';':
		return true
	}
	return false
}

func isSchemeValueStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ']', '}', ',', ';':
		return true
	}
	return false
}

// redactHeaderValue replaces the value following an authorization-like header
// keyword (header=true, requiring ':') or standalone auth scheme keyword
// (header=false, such as Bearer or Basic), including quoted values and
// MediaBrowser Token="..." parameters. It matches keywords case-insensitively
// without lowercasing the input.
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
			if k > j && (!header || sawColon) && k < len(text) {
				var end int
				if header {
					end = k
					atValueStart := true
					for end < len(text) {
						c := text[end]
						if atValueStart && (c == '"' || c == '\'') {
							quote := c
							end++
							for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
								end++
							}
							if end < len(text) && text[end] == quote {
								end++
							}
							atValueStart = false
							continue
						}
						if isHeaderStop(c) {
							break
						}
						atValueStart = c == ' ' || c == '\t' || c == '='
						end++
					}
				} else if text[k] == '"' || text[k] == '\'' {
					quote := text[k]
					end = k + 1
					for end < len(text) && text[end] != quote && text[end] != '\r' && text[end] != '\n' {
						end++
					}
					if end < len(text) && text[end] == quote {
						end++
					}
				} else {
					end = k
					for end < len(text) && !isSchemeValueStop(text[end]) {
						end++
					}
				}
				if end > k {
					b.WriteString(text[i:k])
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

// isAuthorityStop marks the end of a URL authority. '/', '?' and '#' separate
// the path/query/fragment, and the delimiters cover the error contexts a URL
// is embedded in. Backslash is treated like a slash by browsers.
func isAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

// redactURLUserInfo removes userinfo (user:password@) from the authority of
// every embedded URL while keeping scheme, host, port and path. The scan stops
// at authority terminators so an '@' inside a path is untouched; the last '@'
// in the authority is the separator, which also hides a password containing '@'.
func redactURLUserInfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+3 <= len(s) && s[i:i+3] == "://" {
			authorityStart := i + 3
			j := authorityStart
			for j < len(s) && !isAuthorityStop(s[j]) {
				j++
			}
			authority := s[authorityStart:j]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(s[i:authorityStart])
				b.WriteString("[REDACTED]@")
				i = authorityStart + at + 1
				continue
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
