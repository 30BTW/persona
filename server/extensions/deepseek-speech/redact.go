package deepseekspeech

import (
	"errors"
	"net/url"
	"os"
	"sort"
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

func isSecretOuterBoundary(text string, i int) bool {
	for i < len(text) && (text[i] == ')' || text[i] == ']') {
		i++
	}
	if i >= len(text) {
		return true
	}
	return text[i] != '&' && isSecretStop(text[i])
}

func scanUnquotedSecret(text string, start int) int {
	end := start
	brackets := 0
	for end < len(text) {
		if text[end] == '[' {
			brackets++
			end++
			continue
		}
		if text[end] == ']' {
			if brackets > 0 {
				brackets--
				end++
				continue
			}
			if isSecretOuterBoundary(text, end) {
				break
			}
			end++
			continue
		}
		if isSecretStop(text[end]) {
			break
		}
		end++
	}
	return end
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

// isQueryOuterBoundary reports whether closing delimiters starting at i sit at
// the outer edge of an embedded URL (followed only by more closing delimiters
// and then end-of-text or a non-URL hard boundary) rather than inside a
// credential value.
func isQueryOuterBoundary(text string, i int) bool {
	for i < len(text) && (text[i] == ')' || text[i] == ']') {
		i++
	}
	if i >= len(text) {
		return true
	}
	switch text[i] {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '`', '\\':
		return true
	default:
		return false
	}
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
				brackets := 0
				parens := 0
			scanSecret:
				for i < len(text) && text[i] != '&' {
					switch text[i] {
					case '[':
						brackets++
						i++
						continue
					case ']':
						if brackets > 0 {
							brackets--
							i++
							continue
						}
						if isQueryOuterBoundary(text, i) {
							break scanSecret
						}
						i++
						continue
					case '(':
						parens++
						i++
						continue
					case ')':
						if parens > 0 {
							parens--
							i++
							continue
						}
						if isQueryOuterBoundary(text, i) {
							break scanSecret
						}
						i++
						continue
					}
					if isQueryHardStop(text[i]) {
						break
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

// looksLikeAuthScheme reports whether word has RFC 9110 auth-scheme token
// syntax starting with an ASCII letter. HTTP auth schemes are case-insensitive,
// so lowercase custom schemes such as "hmac" or "hawk" are recognized alongside
// mixed-case and hyphenated schemes while "[REDACTED]" (starting with '[') is not.
func looksLikeAuthScheme(word string) bool {
	if word == "" || !isASCIILetter(word[0]) {
		return false
	}
	for i := 1; i < len(word); i++ {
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
						scheme := text[secretStart:schemeEnd]
						if isKnownAuthScheme(scheme) {
							secretStart = schemeEnd + 1
							for secretStart < len(text) && (text[secretStart] == ' ' || text[secretStart] == '\t') {
								secretStart++
							}
							multiToken = isMultiTokenAuthScheme(scheme)
						} else if looksLikeAuthScheme(scheme) {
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
					end = scanUnquotedSecret(text, secretStart)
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
					end = scanUnquotedSecret(text, start)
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
					end = scanUnquotedSecret(text, k)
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

func scrubLiteralSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	text = strings.ReplaceAll(text, secret, "[REDACTED]")
	if escaped := url.QueryEscape(secret); escaped != secret {
		text = strings.ReplaceAll(text, escaped, "[REDACTED]")
	}
	if escaped := url.PathEscape(secret); escaped != secret {
		text = strings.ReplaceAll(text, escaped, "[REDACTED]")
	}
	return text
}

// redactSecrets strips credential material from text. token is the configured
// API key when known, removed verbatim (and query/path-escaped) first.
func redactSecrets(text, token string) string {
	text = scrubLiteralSecret(text, token)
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

func scrubLiteralSecrets(text string, secrets ...string) string {
	var nonEmpty []string
	for _, s := range secrets {
		if s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	if len(nonEmpty) > 1 {
		sort.Slice(nonEmpty, func(i, j int) bool {
			return len(nonEmpty[i]) > len(nonEmpty[j])
		})
	}
	for _, s := range nonEmpty {
		text = scrubLiteralSecret(text, s)
	}
	return text
}

// redactSecretsWithTokens strips all known literal tokens (longest first)
// before running generic pattern redaction so delimiter-containing keys are
// never fractured before literal matching.
func redactSecretsWithTokens(text string, tokens ...string) string {
	text = scrubLiteralSecrets(text, tokens...)
	return redactSecrets(text, "")
}

// redactedError keeps the original error chain (so errors.Is and errors.As
// keep working) while exposing a credential-free message.
type redactedError struct {
	err  error
	text string
	keys []string
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// renderErrorWithTokens renders err while scrubbing tokens before any generic
// redaction inside *failure so keys containing delimiters (such as '&') are
// removed whole rather than partially rewritten by generic patterns.
func renderErrorWithTokens(err error, tokens ...string) string {
	if err == nil {
		return ""
	}
	switch e := err.(type) {
	case *redactedError:
		merged := make([]string, 0, len(e.keys)+len(tokens))
		merged = append(merged, e.keys...)
		merged = append(merged, tokens...)
		return renderErrorWithTokens(e.err, merged...)
	case *failure:
		return e.renderWithTokens(tokens...)
	}
	raw := err.Error()
	var re *redactedError
	if errors.As(err, &re) && re != nil {
		if rendered := renderErrorWithTokens(re, tokens...); rendered != "" {
			if fallback := re.Error(); fallback != "" && fallback != rendered {
				raw = strings.ReplaceAll(raw, fallback, rendered)
			}
		}
	} else {
		var f *failure
		if errors.As(err, &f) && f != nil {
			if rendered := f.renderWithTokens(tokens...); rendered != "" {
				if fallback := f.Error(); fallback != "" && fallback != rendered {
					raw = strings.ReplaceAll(raw, fallback, rendered)
				}
			}
		}
	}
	return redactSecretsWithTokens(raw, tokens...)
}

// scrubError redacts key from err's message without breaking its unwrap chain.
func scrubError(err error, key string) error {
	if err == nil {
		return nil
	}
	text := renderErrorWithTokens(err, key)
	if text == err.Error() {
		return err
	}
	var keys []string
	if prev, ok := err.(*redactedError); ok && len(prev.keys) > 0 {
		keys = append(keys, prev.keys...)
	}
	if key != "" {
		keys = append(keys, key)
	}
	return &redactedError{err: err, text: text, keys: keys}
}
