package main

import (
	"net/url"
	"os"
	"strings"
)

// asciiWordAt compares the original bytes with ASCII case folding. Lowering
// the whole string would change byte offsets for Unicode runes whose case fold
// changes length.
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

func isRedactionStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' ||
		b == ')' || b == ']' || b == '#' || b == '?' || b == '&'
}

// looksLikeCredential avoids treating ordinary English words after a scheme
// keyword as secrets while still covering tokens such as other-tok-123.
func looksLikeCredential(token string) bool {
	for i := 0; i < len(token); i++ {
		b := token[i]
		if (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' ||
			b == '/' || b == '+' || b == '=' || b == ':' {
			return true
		}
	}
	return len(token) >= 16
}

func isAuthSchemeAt(text string, i int) (int, bool) {
	for _, scheme := range []string{"bearer", "basic"} {
		if !asciiWordAt(text, i, scheme) {
			continue
		}
		p := i + len(scheme)
		if p < len(text) && (text[p] == ' ' || text[p] == '\t') {
			return p, true
		}
	}
	return i, false
}

// redactQueryKey removes the value of a URL query parameter named key. It
// scans bytes instead of parsing a URL so malformed ambient URLs are covered.
func redactQueryKey(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, "key") && i+3 < len(text) && text[i+3] == '=' {
			j := i + 4
			end := j
			for end < len(text) && !isRedactionStop(text[end]) {
				end++
			}
			b.WriteString(text[i:j])
			if end > j {
				b.WriteString("***")
			}
			i = end
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactHeaderValue removes the credential in a header value. For colon
// headers it preserves an optional Bearer/Basic scheme and redacts only the
// token after it. Without a colon, only an explicit scheme followed by a
// credential-looking token is handled; ordinary sentences are left intact.
func redactHeaderValue(text, keyword string) string {
	if keyword == "bearer" || keyword == "basic" {
		return redactStandaloneScheme(text, keyword)
	}

	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				if schemeEnd, ok := isAuthSchemeAt(text, k); ok {
					k = schemeEnd
					for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
						k++
					}
				}
				end := k
				for end < len(text) && !isRedactionStop(text[end]) {
					end++
				}
				if end > k && text[k] != '*' {
					b.WriteString(text[i:k])
					b.WriteString("***")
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

func redactStandaloneScheme(text, scheme string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, scheme) {
			j := i + len(scheme)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > j && k < len(text) && text[k] != '*' {
				end := k
				for end < len(text) && !isRedactionStop(text[end]) {
					end++
				}
				token := text[k:end]
				if end > k && looksLikeCredential(token) {
					b.WriteString(text[i:k])
					b.WriteString("***")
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

// redactURLUserInfo removes userinfo between scheme:// and the last '@'
// before the path, including a password containing '@'.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			at := -1
			for sep < len(text) {
				c := text[sep]
				if c == '@' {
					at = sep
				}
				// A ')' closes an enclosing proxy(...) group once the URL has
				// already reached userinfo. Before '@' it can be a legal part
				// of a password and must not terminate the scan.
				if c == ')' && at >= 0 {
					break
				}
				if c == '/' || c == '?' || c == '#' || c == ' ' || c == '\t' ||
					c == '"' || c == '\'' || c == '\\' || c == '\n' || c == '\r' || c == ']' {
					break
				}
				sep++
			}
			if at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("***@")
				i = at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func redactAmbientProxyCredentials(text string) string {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := os.Getenv(name)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u == nil || u.User == nil {
			continue
		}
		if password, ok := u.User.Password(); ok && password != "" {
			text = strings.ReplaceAll(text, password, "***")
		}
	}
	return text
}

// redactSecrets removes the configured key and common ambient credentials.
func redactSecrets(text, key string) string {
	if key != "" {
		text = strings.ReplaceAll(text, key, "***")
	}
	text = redactQueryKey(text)
	text = redactURLUserInfo(text)
	for _, keyword := range []string{
		"proxy-authorization", "authorization", "x-api-key", "api-key", "bearer", "basic",
	} {
		text = redactHeaderValue(text, keyword)
	}
	return redactAmbientProxyCredentials(text)
}
