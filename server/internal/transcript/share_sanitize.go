package transcript

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"golang.org/x/text/unicode/norm"
)

const ShareMessageLimit = 1 << 20
const ShareDisplayLimit = 32 << 10

var ErrShareComponentLimit = errors.New("sharing component exceeds complete-content limit")
var privateKeyStart = lazyre.New(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
var privateKeyEnd = lazyre.New(`(?i)-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
var shareBearer = lazyre.New(`(?i)\bBearer[ \t]+[A-Za-z0-9._~+/=-]+`)

// shareSecretName matches any identifier that contains a credential word, so
// OPENAI_API_KEY, DB_PASSWORD, client_secret and X-Auth-Token all count.
const shareSecretName = `[A-Za-z0-9_.-]*(?:api[_-]?key|apikey|secret|passw(?:or)?d|token|credential|private[_-]?key|access[_-]?key|session[_-]?key|authorization|cookie|signature)[A-Za-z0-9_.-]*`

var shareAssignment = lazyre.New(`(?i)(^|[^A-Za-z0-9_.-])(` + shareSecretName + `)((?:\\?["'])?[ \t]*[:=][ \t]*)`)
var shareCredential = lazyre.New(`\b(?:sk-[A-Za-z0-9_-]{16,}|(?:sk|rk|pk)_live_[A-Za-z0-9]{16,}|gh[pousr]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_-]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{30,}|(?:AKIA|ASIA)[A-Z0-9]{16}|npm_[A-Za-z0-9]{30,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)\b`)

// shareSecretWords matches a credential written the way people write it in Chinese (made-up examples: 密码 Zx9-made-up,
// 口令是 abc12345, 密钥：sk_made_up, 验证码 482913, token 是 made-up-xyz): a Chinese credential word, or an English one
// with a Chinese connector, then spaces, a colon or equals sign (full-width too: MaskSecrets does not normalise), 是 or
// 为. Its last group is the value, a run of ASCII without spaces, so Chinese prose after the word stays as written.
var shareSecretWords = lazyre.New(`(?i)((?:密码|口令|密钥|秘钥|私钥|验证码|校验码|令牌)` + shareSecretGap + `(?:(?:是|为|就是)` + shareSecretGap + `)?|` +
	`(?:token|password|passwd|pwd|secret|api[ _-]?key)[ \t\x{3000}]*(?:是|为|就是)` + shareSecretGap + `)([A-Za-z0-9!@#$%^&*_+=./~?-]{4,})`)

// shareSecretGap is what may stand between a credential word and its value: spaces (ideographic too) and at most one
// colon or equals sign.
const shareSecretGap = `[ \t\x{3000}]*(?:[:=：＝][ \t\x{3000}]*)?`

var shareURL = lazyre.New(`(?i)\b[a-z][a-z0-9+.-]{1,15}://[^\s<>"']+`)
var shareSensitiveKey = lazyre.New(`(?i)(?:api[_-]?key|apikey|secret|passw(?:or)?d|token|credential|private[_-]?key|access[_-]?key|session[_-]?key|authorization|cookie|signature|^sig$|x-amz-credential)`)
var shareBasicUser = lazyre.New(`(?i)((?:^|\s)(?:-u|--user)[ =]+)("[^"\r\n]*"|'[^'\r\n]*'|\S+)`)
var shareDigits = lazyre.New(`^[0-9]+$`)
var shareCountKey = lazyre.New(`(?i)^(?:max_tokens|max_output_tokens|max_completion_tokens|input_tokens|output_tokens|total_tokens|token_count|token_limit|tokens)$`)
var shareFlagKey = lazyre.New(`(?i)^use_tokens?$`)

// redactAssignments replaces the value after `name:` or `name=` for any
// credential-like name. Quoted values end at their quote; header-style values
// (authorization, password, passwd, secret, cookie) end at the line, since they
// often contain spaces; other values end at whitespace or a delimiter. Only
// explicit count/flag keys retain numeric/boolean values; numeric credentials
// such as password=123456 are still secrets.
func redactAssignments(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range shareAssignment.FindAllStringSubmatchIndex(s, -1) {
		if m[0] < at {
			continue
		}
		name := strings.ToLower(s[m[4]:m[5]])
		valueStart := m[1]
		end := valueStart
		escapedQuote := false
		closedEscaped := false
		switch {
		case end < len(s) && (s[end] == '"' || s[end] == '\''):
			q := s[end]
			end++
			for end < len(s) && s[end] != q && s[end] != '\n' {
				if s[end] == '\\' && end+1 < len(s) {
					end++
				}
				end++
			}
			if end < len(s) && s[end] == q {
				end++
			}
		case end+1 < len(s) && s[end] == '\\' && (s[end+1] == '"' || s[end+1] == '\''):
			escapedQuote = true
			q := s[end+1]
			end += 2
			for end < len(s) && s[end] != '\n' && s[end] != '\r' {
				if s[end] == '\\' {
					bs := 0
					for end+bs < len(s) && s[end+bs] == '\\' {
						bs++
					}
					if end+bs < len(s) && s[end+bs] == q {
						// In one-level escaped text (such as JSON-in-JSON or shell double quotes),
						// each inner backslash is doubled: 1, 5, ... backslashes before q close the
						// inner string; 3, 7, ... represent an escaped quote inside it; an even run
						// ends the outer string at the unescaped q.
						if bs%4 == 1 {
							end += bs + 1
							closedEscaped = true
							break
						}
						if bs%2 == 0 {
							end += bs
							break
						}
						end += bs + 1
						continue
					}
					end += bs
					continue
				}
				if s[end] == q {
					break
				}
				end++
			}
		case strings.Contains(name, "authorization") || strings.Contains(name, "passw") || strings.Contains(name, "secret") || strings.Contains(name, "cookie"):
			for end < len(s) && s[end] != '\n' && s[end] != '\r' {
				end++
			}
		default:
			for end < len(s) && !strings.ContainsRune(" \t\r\n,;}\"'", rune(s[end])) {
				end++
			}
		}
		value := s[valueStart:end]
		if value == "" || shareCountKey.MatchString(name) && shareDigits.MatchString(value) ||
			shareFlagKey.MatchString(name) && (value == "true" || value == "false") {
			continue
		}
		b.WriteString(s[at:valueStart])
		if escapedQuote {
			b.WriteByte('\\')
			b.WriteByte(value[1])
			b.WriteString("[REDACTED]")
			if closedEscaped {
				b.WriteByte('\\')
				b.WriteByte(value[1])
			}
		} else {
			quoted := value[0] == '"' || value[0] == '\''
			if quoted {
				b.WriteByte(value[0])
			}
			b.WriteString("[REDACTED]")
			if quoted {
				b.WriteByte(value[0])
			}
		}
		at = end
	}
	b.WriteString(s[at:])
	return b.String()
}

// SanitizeShareText sees the entire decoded component before any display clipping.
// An unterminated private-key block removes everything through EOF. This is
// best-effort credential redaction, not a promise to remove sensitive prose.
func SanitizeShareText(s string) (string, error) {
	if len(s) > ShareMessageLimit || !utf8.ValidString(s) {
		return "", ErrShareComponentLimit
	}
	s = norm.NFKC.String(s)
	if len(s) > ShareMessageLimit {
		return "", ErrShareComponentLimit
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return redactCredentials(s, false), nil
}

// redactCredentials masks the credential shapes SanitizeShareText and MaskSecrets look for (mask_secrets.go). Every
// URL is written again (its query in key order) unless keepURLs, which leaves one with nothing to mask as it was.
func redactCredentials(s string, keepURLs bool) string {
	for {
		begin := privateKeyStart.FindStringIndex(s)
		if begin == nil {
			break
		}
		end := privateKeyEnd.FindStringIndex(s[begin[1]:])
		stop := len(s)
		if end != nil {
			stop = begin[1] + end[1]
		}
		s = s[:begin[0]] + "[REDACTED PRIVATE KEY]" + s[stop:]
	}
	s = shareURL.ReplaceAllStringFunc(s, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			if keepURLs {
				return raw // not a URL after all: the other patterns still look at it
			}
			return "[REDACTED URL]"
		}
		masked := u.User != nil
		u.User = nil
		q := u.Query()
		for k := range q {
			if shareSensitiveKey.MatchString(k) {
				q.Set(k, "[REDACTED]")
				masked = true
			}
		}
		if keepURLs && !masked {
			return raw
		}
		u.RawQuery = q.Encode()
		return u.String()
	})
	s = shareBearer.ReplaceAllString(s, "Bearer [REDACTED]")
	s = shareBasicUser.ReplaceAllString(s, "${1}[REDACTED]")
	s = redactAssignments(s)
	s = shareSecretWords.ReplaceAllString(s, "${1}[REDACTED]")
	return shareCredential.ReplaceAllString(s, "[REDACTED]")
}

// sanitizeShareSegments scans the entire logical text before choosing its final
// segment. If a private-key block spans segments it removes the separators too;
// omit that component rather than exposing an unmarked suffix as a final answer.
func sanitizeShareSegments(texts []string) ([]string, error) {
	separator := "\n" + rand.Text() + "\n"
	clean, err := SanitizeShareText(strings.Join(texts, separator))
	if err != nil {
		return nil, err
	}
	parts := strings.Split(clean, separator)
	if len(parts) != len(texts) {
		return nil, ErrShareComponentLimit
	}
	return parts, nil
}

func ShareDisplayText(s string) string {
	if len(s) <= ShareDisplayLimit {
		return s
	}
	end := ShareDisplayLimit - len("\n[Display truncated]")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "\n[Display truncated]"
}

// SanitizeShareArguments normalizes decoded strings and redacts sensitive
// object fields while preserving valid serialized JSON.
func SanitizeShareArguments(raw json.RawMessage) (string, error) {
	if len(raw) > ShareMessageLimit {
		return "", ErrShareComponentLimit
	}
	var value any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	var walk func(any) (any, error)
	walk = func(v any) (any, error) {
		switch x := v.(type) {
		case string:
			return SanitizeShareText(x)
		case []any:
			for i := range x {
				a, err := walk(x[i])
				if err != nil {
					return nil, err
				}
				x[i] = a
			}
			return x, nil
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, a := range x {
				key, err := SanitizeShareText(k)
				if err != nil {
					return nil, err
				}
				if shareSensitiveKey.MatchString(key) {
					keep := a == nil
					switch a.(type) {
					case json.Number:
						keep = shareCountKey.MatchString(key)
					case bool:
						keep = shareFlagKey.MatchString(key)
					}
					if !keep {
						out[key] = "[REDACTED]"
						continue
					}
				}
				a, err = walk(a)
				if err != nil {
					return nil, err
				}
				out[key] = a
			}
			return out, nil
		default:
			return v, nil
		}
	}
	normalized, err := walk(value)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	if len(b) > ShareMessageLimit {
		return "", ErrShareComponentLimit
	}
	return string(b), nil
}
