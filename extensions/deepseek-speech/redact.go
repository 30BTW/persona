package main

import (
	"net/url"
	"os"
	"strings"
)

var namedSecretKeys = []string{
	"x-api-access-key", "x-api-key", "api-key", "api_key", "apikey",
	"access_token", "refresh_token", "api_token", "token",
	"password", "passwd", "secret",
}

var secretQueryParams = map[string]struct{}{
	"key": {}, "token": {}, "access_token": {}, "access_key": {},
	"api_key": {}, "api-key": {}, "apikey": {},
	"secret": {}, "signature": {}, "x-api-key": {}, "x-api-access-key": {},
	"password": {}, "passwd": {}, "refresh_token": {}, "client_secret": {},
}

// asciiFoldByte lowercases only ASCII A-Z bytes so multi-byte runes never
// change byte length and slice offsets stay aligned with the original text.
func asciiFoldByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiEqualFoldAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	for j := 0; j < len(word); j++ {
		if asciiFoldByte(text[i+j]) != asciiFoldByte(word[j]) {
			return false
		}
	}
	return true
}

func asciiLowerBytes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		b.WriteByte(asciiFoldByte(s[i]))
	}
	return b.String()
}

func isSecretWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isSecretNameBoundary reports whether position i starts a standalone field
// name: only an ASCII letter or digit immediately before it continues a word.
// Underscores and hyphens separate env-style names such as DEEPSEEK_API_KEY.
func isSecretNameBoundary(text string, i int) bool {
	if i == 0 {
		return true
	}
	c := text[i-1]
	return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '"', '\'', ')', ',', ';', '&':
		return true
	default:
		return false
	}
}

func isAuthorityHardTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'':
		return true
	default:
		return false
	}
}

// authorityEnd returns the index just past the authority starting at start.
// ')' and ']' terminate the authority only after '@' has been seen so URL
// passwords containing ')' or ']' stay hidden while outer wrappers are kept.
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
		if (c == ')' || c == ']') && seenAt {
			return end
		}
		if isAuthorityHardTerminator(c) {
			return end
		}
		end++
	}
	return end
}

// redactURLUserInfo removes userinfo (user:password@) from URLs embedded in
// error text without touching the host, path or query.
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
		// Step back before an overlapping "://" whose ':' was scanned as part of
		// a malformed authority (e.g. "https://host]https://user:pass@h").
		next := authEnd
		if authEnd >= 2 && authEnd+1 < len(text) && text[authEnd-1] == ':' && text[authEnd] == '/' && text[authEnd+1] == '/' {
			next = authEnd - 1
		}
		b.WriteString(text[i:next])
		i = next
	}
	return b.String()
}

func isQueryHardStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '#', '<', '>', '`', '\\':
		return true
	default:
		return false
	}
}

func isQueryStop(b byte) bool {
	return b == ')' || b == ']' || isQueryHardStop(b)
}

// isQueryWrapperEnd reports whether an unmatched ')' or ']' at pos closes an
// outer delimiter wrapping a URL rather than appearing inside a secret value.
func isQueryWrapperEnd(text string, pos int) bool {
	j := pos
	for j < len(text) && (text[j] == ')' || text[j] == ']') {
		j++
	}
	if j == len(text) || isQueryHardStop(text[j]) {
		return true
	}
	switch text[j] {
	case ',', ';', '.', ':':
		return j+1 == len(text) || isQueryHardStop(text[j+1])
	default:
		return false
	}
}

func isSecretTokenWrapperEnd(text string, pos int) bool {
	j := pos
	for j < len(text) && (text[j] == ')' || text[j] == ']') {
		j++
	}
	if j == len(text) || isSecretStop(text[j]) || isQueryHardStop(text[j]) {
		return true
	}
	switch text[j] {
	case '.', ':':
		return j+1 == len(text) || isSecretStop(text[j+1]) || isQueryHardStop(text[j+1])
	default:
		return false
	}
}

func scanSecretToken(text string, start int) int {
	end := start
	bracketDepth := 0
	for end < len(text) && !isSecretStop(text[end]) {
		switch text[end] {
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			} else if isSecretTokenWrapperEnd(text, end) {
				return end
			}
		}
		end++
	}
	return end
}

// redactQuerySecrets hides credential values in URL query strings, including
// nested query URLs, while preserving non-secret query parameters.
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
		for i < len(text) && text[i] != '&' && text[i] != '?' && text[i] != '=' && !isQueryStop(text[i]) {
			i++
		}
		if i < len(text) && text[i] == '=' {
			eq := i
			name := asciiLowerBytes(text[start:eq])
			_, secret := secretQueryParams[name]
			i++
			if secret {
				bracketDepth := 0
				parenDepth := 0
			scanSecret:
				for i < len(text) && text[i] != '&' && !isQueryHardStop(text[i]) {
					switch text[i] {
					case '[':
						bracketDepth++
					case ']':
						if bracketDepth > 0 {
							bracketDepth--
						} else if isQueryWrapperEnd(text, i) {
							break scanSecret
						}
					case '(':
						parenDepth++
					case ')':
						if parenDepth > 0 {
							parenDepth--
						} else if isQueryWrapperEnd(text, i) {
							break scanSecret
						}
					}
					i++
				}
			} else {
				for i < len(text) && text[i] != '&' && text[i] != '?' && !isQueryStop(text[i]) {
					i++
				}
			}
			end := i
			if secret {
				b.WriteString(text[start:eq])
				b.WriteByte('=')
				b.WriteString(redactedMarker)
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
			b.WriteString(text[start:end])
			continue
		}
		b.WriteString(text[start:i])
	}
	return b.String()
}

func isSchemeByte(b byte) bool {
	if isASCIILetter(b) || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func isKnownAuthScheme(word string) bool {
	switch strings.ToLower(word) {
	case "bearer", "basic", "token", "apikey", "api-key", "jwt", "bot", "sharedkey",
		"digest", "negotiate", "ntlm", "oauth", "aws4-hmac-sha256",
		"hoba", "mutual", "scram-sha-1", "scram-sha-256":
		return true
	default:
		return false
	}
}

// looksLikeAuthScheme reports whether word is a valid RFC 9110 auth-scheme
// token beginning with an ASCII letter (including all-lowercase custom schemes
// such as "hmac" or "hawk").
func looksLikeAuthScheme(word string) bool {
	if word == "" || !isASCIILetter(word[0]) {
		return false
	}
	for i := 0; i < len(word); i++ {
		if !isSchemeByte(word[i]) {
			return false
		}
	}
	return true
}

func isMultiTokenAuthScheme(word string) bool {
	switch strings.ToLower(word) {
	case "digest", "negotiate", "ntlm", "oauth", "aws4-hmac-sha256",
		"hoba", "mutual", "scram-sha-1", "scram-sha-256":
		return true
	default:
		return false
	}
}

// redactHeaderValue strips the credential following an authorization header
// keyword, handling quoted keys/values, known single- and multi-token HTTP
// auth schemes, and unrecognized scheme prefixes.
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isSecretWordByte(text[i-1])
		if !prevWord && asciiEqualFoldAt(text, i, keyword) {
			k := i + len(keyword)
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && (text[k] == '"' || text[k] == '\'') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				secretStart := k
				var quote byte
				if secretStart < len(text) && (text[secretStart] == '"' || text[secretStart] == '\'') {
					quote = text[secretStart]
					secretStart++
				}
				multiToken := false
				if keyword == "authorization" || keyword == "proxy-authorization" {
					schemeEnd := secretStart
					for schemeEnd < len(text) && isSchemeByte(text[schemeEnd]) {
						schemeEnd++
					}
					if schemeEnd > secretStart && schemeEnd < len(text) && (text[schemeEnd] == ' ' || text[schemeEnd] == '\t') {
						credStart := schemeEnd + 1
						for credStart < len(text) && (text[credStart] == ' ' || text[credStart] == '\t') {
							credStart++
						}
						scheme := text[secretStart:schemeEnd]
						if isKnownAuthScheme(scheme) {
							secretStart = credStart
							multiToken = isMultiTokenAuthScheme(scheme)
						} else if looksLikeAuthScheme(scheme) && credStart < len(text) && text[credStart] != '\r' && text[credStart] != '\n' {
							multiToken = true
						}
					}
				}
				if quote == 0 && secretStart < len(text) && (text[secretStart] == '"' || text[secretStart] == '\'') {
					quote = text[secretStart]
					secretStart++
				}
				end := secretStart
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else if multiToken {
					for end < len(text) && text[end] != '\r' && text[end] != '\n' {
						end++
					}
				} else {
					end = scanSecretToken(text, secretStart)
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

// redactBareScheme handles standalone "Bearer <token>" or "Basic <token>" with
// no colon separator.
func redactBareScheme(text, scheme string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isSecretWordByte(text[i-1])
		if !prevWord && asciiEqualFoldAt(text, i, scheme) {
			afterScheme := i + len(scheme)
			k := afterScheme
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > afterScheme && k < len(text) && text[k] != ':' && text[k] != '=' {
				var quote byte
				start := k
				if text[k] == '"' || text[k] == '\'' {
					quote = text[k]
					start = k + 1
				}
				end := start
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else {
					end = scanSecretToken(text, start)
				}
				if end > start {
					b.WriteString(text[i:start])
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

// redactNamedAssignment redacts the value after a credential name and a ":" or
// "=" separator, tolerating surrounding quotes and spaces (including JSON and
// env-style prefixes like DEEPSEEK_API_KEY).
func redactNamedAssignment(text, name string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if isSecretNameBoundary(text, i) && asciiEqualFoldAt(text, i, name) {
			k := i + len(name)
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && (text[k] == '"' || text[k] == '\'') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				var quote byte
				if k < len(text) && (text[k] == '"' || text[k] == '\'') {
					quote = text[k]
					k++
				}
				end := k
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else {
					end = scanSecretToken(text, k)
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

const redactedMarker = "[REDACTED]"

func replaceOutsideMarker(text, needle string) string {
	if needle == "" || needle == redactedMarker {
		return text
	}
	if !strings.Contains(redactedMarker, needle) {
		return strings.ReplaceAll(text, needle, redactedMarker)
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], redactedMarker) {
			b.WriteString(redactedMarker)
			i += len(redactedMarker)
			continue
		}
		if strings.HasPrefix(text[i:], needle) {
			b.WriteString(redactedMarker)
			i += len(needle)
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func scrubLiteralSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	text = replaceOutsideMarker(text, secret)
	if escaped := url.QueryEscape(secret); escaped != secret {
		text = replaceOutsideMarker(text, escaped)
	}
	if escaped := url.PathEscape(secret); escaped != secret {
		text = replaceOutsideMarker(text, escaped)
	}
	return text
}

func scrubProxyEnvPasswords(text string) string {
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = scrubLiteralSecret(text, pass)
			}
		}
	}
	return text
}

func redactSecretsMany(text string, tokens ...string) string {
	for _, tok := range tokens {
		text = scrubLiteralSecret(text, tok)
	}
	text = scrubProxyEnvPasswords(text)
	// Redact URL userinfo before inserting other brackets so authority scans
	// cannot be truncated by earlier "[REDACTED]" markers.
	text = redactURLUserInfo(text)
	text = redactQuerySecrets(text)
	for _, keyword := range []string{"proxy-authorization", "authorization", "bearer", "basic"} {
		text = redactHeaderValue(text, keyword)
	}
	text = redactBareScheme(text, "bearer")
	text = redactBareScheme(text, "basic")
	for _, name := range namedSecretKeys {
		text = redactNamedAssignment(text, name)
	}
	text = redactSKKeys(text)
	return text
}

// redactSecrets strips credential material from text. token is the configured
// API key when known, removed verbatim (and query/path-escaped) first.
func redactSecrets(text, token string) string {
	return redactSecretsMany(text, token)
}

// redactedError keeps the original error chain (so errors.Is and errors.As
// keep working) while exposing a credential-free message.
type redactedError struct {
	err  error
	text string
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// rawErrorText returns the unredacted text of a *failure chain (with literal
// tokens scrubbed before truncation) so scrubError and redactErrorWith can
// remove literal keys before generic redaction splits delimiter-bearing keys.
// Already-scrubbed *redactedError wrappers are returned as-is so previously
// redacted keys are never re-exposed.
func rawErrorText(err error, tokens ...string) string {
	switch e := err.(type) {
	case *failure:
		return e.rawMessage(tokens...)
	case *redactedError:
		return e.text
	default:
		return err.Error()
	}
}

// scrubError redacts key from err's message without breaking its unwrap chain.
func scrubError(err error, key string) error {
	if err == nil {
		return nil
	}
	text := redactSecrets(rawErrorText(err, key), key)
	if text == err.Error() {
		return err
	}
	return &redactedError{err: err, text: text}
}
