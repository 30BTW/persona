package volc

import (
	"net/url"
	"os"
	"strings"
)

// Error text can carry a network URL or an upstream message. Credentials must
// never reach the client or the log through it. Every scan below walks the
// original bytes; no lower-cased copy is indexed, so a Unicode fold that changes
// byte length can never shift an offset.

// asciiFoldByte lowercases only ASCII A-Z bytes.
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

// isAuthorityHardTerminator reports bytes that always end a URL authority
// (host[:port] or userinfo) while scanning an error message. ')' is deliberately
// excluded: it may be part of a password, and is handled by authorityEnd once an
// '@' has been seen (the closing parenthesis of a wrapping proxy(...) group).
func isAuthorityHardTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ']':
		return true
	default:
		return false
	}
}

// authorityEnd returns the index just past the authority starting at start. A
// ')' ends the authority only after an '@' has been seen, so a ')' inside the
// userinfo password (https://user:sec)ret@host) does not truncate the scan
// before the '@'. The last '@' then wins for the actual userinfo span.
func authorityEnd(text string, start int) int {
	end := start
	seenAt := false
	for end < len(text) {
		c := text[end]
		if c == '@' {
			seenAt = true
			end++
			continue
		}
		if c == ')' && seenAt {
			return end
		}
		if isAuthorityHardTerminator(c) {
			return end
		}
		end++
	}
	return end
}

// redactURLUserInfo replaces every userinfo span (user:password@) inside a URL
// authority while keeping the host and port. The last '@' wins so a password
// containing '@' or ')' stays hidden.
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
		authEnd := authorityEnd(text, authStart)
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
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ']', ',', ';', '&':
		return true
	default:
		return false
	}
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSpaceTab(b byte) bool { return b == ' ' || b == '\t' }

// isKnownAuthScheme reports whether word is a standard HTTP authentication
// scheme name (case insensitive).
func isKnownAuthScheme(word string) bool {
	return strings.EqualFold(word, "bearer") || strings.EqualFold(word, "basic")
}

// redactCredentialKeyword removes a credential following keyword. It accepts a
// colon or equals assignment (X-Api-Access-Key: v, token=v) and, for the
// authorization schemes Bearer and Basic, a separator-less form ("Bearer abc")
// that must be separated from the keyword by whitespace. The scheme word after
// a colon is skipped only for the two Authorization headers; for every other
// key the value itself, including a pure-letter value, is the secret.
func redactCredentialKeyword(text, keyword string, separatorless bool) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			k := i + len(keyword)
			afterKeyword := k
			for k < len(text) && isSpaceTab(text[k]) {
				k++
			}
			spaced := k > afterKeyword
			hasSeparator := false
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				hasSeparator = true
				k++
				for k < len(text) && isSpaceTab(text[k]) {
					k++
				}
			}
			if !hasSeparator {
				// Only Bearer/Basic may appear without a colon, and only with a
				// real whitespace boundary: "basically" and "basic_auth" are
				// ordinary words, not the scheme.
				if !separatorless || !spaced {
					b.WriteByte(text[i])
					i++
					continue
				}
			}
			secretStart := k
			if hasSeparator && (keyword == "authorization" || keyword == "proxy-authorization") {
				// "Authorization: Bearer <secret>": skip the scheme word, but only
				// when it is a known scheme followed by whitespace.
				schemeEnd := k
				for schemeEnd < len(text) && isASCIILetter(text[schemeEnd]) {
					schemeEnd++
				}
				if schemeEnd > k && schemeEnd < len(text) && isSpaceTab(text[schemeEnd]) &&
					isKnownAuthScheme(text[k:schemeEnd]) {
					secretStart = schemeEnd + 1
					for secretStart < len(text) && isSpaceTab(text[secretStart]) {
						secretStart++
					}
				}
			}
			// An earlier keyword pass may already have replaced the value; keep
			// the marker rather than nesting a second one.
			if strings.HasPrefix(text[secretStart:], "[REDACTED]") {
				end := secretStart + len("[REDACTED]")
				b.WriteString(text[i:end])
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
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// secretQueryParams are query parameters that carry a credential.
var secretQueryParams = map[string]struct{}{
	"key": {}, "token": {}, "access_token": {}, "access_key": {}, "api_key": {}, "apikey": {},
	"secret": {}, "signature": {}, "x-api-key": {}, "x-api-access-key": {},
}

// redactQuerySecrets hides credential values in URL query strings. It matches
// parameter names at a '?'/'&' boundary on original bytes and leaves every
// other byte untouched.
func redactQuerySecrets(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		c := text[i]
		if c != '?' && c != '&' {
			b.WriteByte(c)
			i++
			continue
		}
		b.WriteByte(c)
		i++
		start := i
		eq := -1
		for i < len(text) && text[i] != '&' && text[i] != ')' && !isAuthorityHardTerminator(text[i]) {
			if text[i] == '=' && eq < 0 {
				eq = i
			}
			i++
		}
		end := i
		if eq >= 0 {
			name := asciiLowerBytes(text[start:eq])
			if _, secret := secretQueryParams[name]; secret {
				b.WriteString(text[start:eq])
				b.WriteByte('=')
				b.WriteString("[REDACTED]")
				if end < len(text) {
					if text[end] == '&' {
						continue
					}
					b.WriteByte(text[end])
					i = end + 1
					continue
				}
				continue
			}
		}
		b.WriteString(text[start:end])
	}
	return b.String()
}

func asciiLowerBytes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		b.WriteByte(asciiFoldByte(s[i]))
	}
	return b.String()
}

// redactSecrets removes the configured key, URL userinfo, authorization-style
// headers, credential assignments and common query credentials before an error
// is logged or sent.
func redactSecrets(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
		if escaped := url.PathEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	// Userinfo is redacted first so inserted brackets cannot truncate the
	// authority scan.
	text = redactURLUserInfo(text)
	text = redactQuerySecrets(text)
	for _, keyword := range []string{
		"proxy-authorization", "x-api-access-key", "x-api-key", "api_key",
		"access_token", "token", "authorization", "bearer", "basic",
	} {
		separatorless := keyword == "bearer" || keyword == "basic"
		text = redactCredentialKeyword(text, keyword, separatorless)
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	return text
}

// redactedError keeps the original error chain (errors.Is/As still work) while
// presenting a credential-free message.
type redactedError struct {
	err  error
	text string
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// scrubError redacts the configured key from err's message without breaking its
// chain. When nothing changes the original error is returned unchanged.
func scrubError(err error, key string) error {
	if err == nil {
		return nil
	}
	text := redactSecrets(err.Error(), key)
	if text == err.Error() {
		return err
	}
	return &redactedError{err: err, text: text}
}

// limitRunes caps a client-bound message at n runes, exactly.
func limitRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
