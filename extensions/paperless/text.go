package main

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	redactedSecret    = "[REDACTED]"
	maxPlainTextBytes = 64 << 10
)

var (
	droppedElements  = map[string]bool{"script": true, "style": true, "iframe": true, "object": true, "embed": true, "form": true, "template": true, "svg": true, "math": true, "noscript": true}
	authHeaderRe     = regexp.MustCompile(`(?i)\b((?:token|bearer)\s+)([^\s"'` + "`" + `,;)]+)`)
	urlCredentialsRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)
)

func isBiDiControl(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f ||
		(r >= 0x202a && r <= 0x202e) ||
		(r >= 0x2066 && r <= 0x2069)
}

func isUnsafeControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBiDiControl(r)
}

// sanitizeSingleLine strips BiDi overrides and C0/C1 control characters and replaces
// line breaks and tabs with spaces so untrusted remote metadata cannot forge lines
// or spoof filenames and titles.
func sanitizeSingleLine(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	clean := true
	for _, r := range s {
		if isUnsafeControl(r) {
			clean = false
			break
		}
	}
	if clean {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case isUnsafeControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// sanitizeMultiline normalizes CRLF/CR line endings to LF and strips BiDi overrides
// and unsafe C0/C1 control characters while preserving tabs and newlines.
func sanitizeMultiline(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	clean := true
	for _, r := range s {
		if r == '\r' || (r != '\n' && r != '\t' && isUnsafeControl(r)) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevCR := false
	for _, r := range s {
		if r == '\r' {
			b.WriteByte('\n')
			prevCR = true
			continue
		}
		if r == '\n' && prevCR {
			prevCR = false
			continue
		}
		prevCR = false
		if r != '\n' && r != '\t' && isUnsafeControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// redactText removes configured secrets, Token/Bearer credentials, embedded URL
// credentials (such as proxy userinfo), and unsafe control/BiDi characters.
func redactText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	var values []string
	seen := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		secret = strings.TrimSpace(secret)
		if len(secret) < 6 {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		values = append(values, secret)
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, v := range values {
		text = strings.ReplaceAll(text, v, redactedSecret)
	}
	text = authHeaderRe.ReplaceAllString(text, "${1}"+redactedSecret)
	text = urlCredentialsRe.ReplaceAllString(text, "${1}"+redactedSecret+"@")
	return sanitizeSingleLine(text)
}

// plainText extracts visible plain text from untrusted HTML highlights using an
// iterative traversal with a single bounded buffer to prevent quadratic memory
// blowup on deeply nested markup, and strips BiDi/control characters.
func plainText(raw string) string {
	if raw == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return ""
	}
	var b strings.Builder
	stack := []*html.Node{doc}
	for len(stack) > 0 && b.Len() < maxPlainTextBytes {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.Type == html.ElementNode && droppedElements[strings.ToLower(n.Data)] {
			continue
		}
		if n.Type == html.TextNode {
			rem := maxPlainTextBytes - b.Len()
			data := n.Data
			if len(data) > rem {
				// Trim at most utf8.UTFMax-1 bytes at the cut boundary so we never split a multi-byte rune.
				end := rem
				for end > 0 && rem-end < utf8.UTFMax && !utf8.RuneStart(data[end]) {
					end--
				}
				if end < rem {
					if _, size := utf8.DecodeRuneInString(data[end:]); end+size > rem {
						data = data[:end]
					} else {
						data = data[:rem]
					}
				} else {
					data = data[:rem]
				}
				b.WriteString(data)
				break
			}
			b.WriteString(data)
			continue
		}
		for child := n.LastChild; child != nil; child = child.PrevSibling {
			stack = append(stack, child)
		}
	}
	return strings.Join(strings.Fields(sanitizeSingleLine(b.String())), " ")
}

// clipText truncates text to at most limit Unicode runes on a valid UTF-8 boundary.
func clipText(text string, limit int) string {
	if limit <= 0 || text == "" {
		return ""
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	count := 0
	cutAt := 0
	for i := range text {
		if count == limit-1 {
			cutAt = i
		}
		if count == limit {
			if limit == 1 {
				return "…"
			}
			return text[:cutAt] + "…"
		}
		count++
	}
	return text
}
