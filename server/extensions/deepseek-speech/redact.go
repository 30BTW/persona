package deepseekspeech

import (
	"net/url"
	"strings"
)

// asciiEqualFoldAt reports whether text[i:i+len(word)] matches word ignoring
// ASCII case. Matching stays on the original bytes, so a rune whose lowercase
// form changes byte length can never shift a slice offset.
func asciiEqualFoldAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	for j := 0; j < len(word); j++ {
		a := text[i+j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		b := word[j]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isSecretWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '"', '\'', ')', ']', ',', ';':
		return true
	default:
		return false
	}
}

func isAuthorityEnd(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}

// redactURLUserInfo removes userinfo (user:password@) from URLs embedded in
// error text without touching the host, path or query.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiEqualFoldAt(text, i, "://") {
			start := i + 3
			stop := start
			for stop < len(text) && !isAuthorityEnd(text[stop]) {
				stop++
			}
			if at := strings.LastIndexByte(text[start:stop], '@'); at >= 0 {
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

// redactAssignedValue redacts the value after a header or assignment keyword,
// accepting ":", "=" and an optional Bearer/Basic scheme.
func redactAssignedValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiEqualFoldAt(text, i, keyword) &&
			(i == 0 || !isSecretWordByte(text[i-1])) {
			k := i + len(keyword)
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				valueStart := k
				// authSchemePrefix advances past a Bearer/Basic word and its
				// separating whitespace to the credential itself.
				if scheme := authSchemePrefix(text, k); scheme > k {
					valueStart = scheme
				}
				end := valueStart
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > valueStart {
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

// authSchemePrefix returns the index just after a Bearer/Basic scheme word and
// its following whitespace, or k when no scheme is present.
func authSchemePrefix(text string, k int) int {
	for _, scheme := range []string{"bearer", "basic"} {
		if asciiEqualFoldAt(text, k, scheme) {
			p := k + len(scheme)
			if p < len(text) && (text[p] == ' ' || text[p] == '\t') {
				return p + 1
			}
		}
	}
	return k
}

// redactBearerScheme handles a bare "Bearer <token>" with no separator.
func redactBearerScheme(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiEqualFoldAt(text, i, "bearer") &&
			(i == 0 || !isSecretWordByte(text[i-1])) {
			j := i + len("bearer")
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > j && k < len(text) && !isSecretStop(text[k]) {
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				b.WriteString(text[i:j])
				b.WriteString(" [REDACTED]")
				i = end
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactSKKeys masks DeepSeek-style sk- tokens even when the configured key is
// not known to this code path.
func redactSKKeys(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiEqualFoldAt(text, i, "sk-") &&
			(i == 0 || !isSecretWordByte(text[i-1])) {
			j := i + 3
			for j < len(text) && isSecretWordByte(text[j]) {
				j++
			}
			if j > i+3 {
				b.WriteString("[REDACTED]")
				i = j
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

var secretKeywords = []string{
	"proxy-authorization",
	"x-api-key",
	"api-key",
	"api_key",
	"apikey",
	"authorization",
	"access_token",
	"refresh_token",
	"api_token",
	"token",
	"secret",
	"password",
	"passwd",
}

// redactSecrets strips credential material from text. token is the configured
// API key when known, removed verbatim (and URL-escaped) first.
func redactSecrets(text, token string) string {
	text = redactURLUserInfo(text)
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	for _, keyword := range secretKeywords {
		text = redactAssignedValue(text, keyword)
	}
	text = redactBearerScheme(text)
	text = redactSKKeys(text)
	return text
}
