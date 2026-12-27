package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxInstanceURLBytes = 2048
	maxAccessTokenBytes = 4096
	maxRequestIDBytes   = 128
	maxDraftIDBytes     = 118 // 128 - len("ui-create:")
)

// inputError marks local caller/validation failures that never contacted Memos
// and therefore must not poison connector health status.
type inputError struct{ msg string }

func (e inputError) Error() string { return e.msg }

func isInputError(err error) bool {
	var ie inputError
	return errors.As(err, &ie)
}

func isBiDiControl(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f ||
		(r >= 0x202a && r <= 0x202e) ||
		(r >= 0x2066 && r <= 0x2069)
}

func isLineSeparator(r rune) bool {
	return r == '\u2028' || r == '\u2029'
}

func hasUnsafeIdentifierRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r) {
			return true
		}
	}
	return false
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxInstanceURLBytes || strings.ContainsAny(trimmed, "?#\\") || hasUnsafeIdentifierRune(trimmed) {
		return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
	}
	if strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
	}
	host := u.Hostname()
	if host == "" {
		return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
	}
	if port := u.Port(); port != "" {
		if !isAllASCIIDigits(port) {
			return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
		}
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", inputError{msg: "Memos instance URL must be a clean absolute address"}
		}
	}
	scheme := strings.ToLower(u.Scheme)
	loopback := host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
	if scheme != "https" && !(scheme == "http" && loopback) {
		return "", inputError{msg: "Memos requires HTTPS except on the local machine"}
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validUsername(value string) error {
	if len(value) == 0 || len(value) > 80 || value == "." || value == ".." || hasUnsafeIdentifierRune(value) || strings.ContainsAny(value, "/\\\"'?#") {
		return inputError{msg: "Memos username must be a single account name without slashes or quotes"}
	}
	return nil
}

func validMemoID(value string) error {
	if len(value) == 0 || len(value) > 80 || value == "." || value == ".." || hasUnsafeIdentifierRune(value) || strings.ContainsAny(value, "/\\?#") {
		return inputError{msg: "memo ID must be a single path segment"}
	}
	return nil
}

func validPageToken(value string) error {
	if len(value) > 2048 {
		return inputError{msg: "invalid Memos page token"}
	}
	for _, r := range value {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r) {
			return inputError{msg: "invalid Memos page token"}
		}
	}
	return nil
}

func validQuery(value string) error {
	if len([]rune(value)) > maxQueryChars {
		return inputError{msg: "invalid note search"}
	}
	for _, r := range value {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r) {
			return inputError{msg: "invalid note search"}
		}
	}
	return nil
}

func validRequestID(value string) error {
	if len(value) == 0 || len(value) > maxRequestIDBytes || hasUnsafeIdentifierRune(value) {
		return inputError{msg: "actions.do needs a nonempty request_id of at most 128 characters"}
	}
	return nil
}

func validDraftID(value string) error {
	if len(value) == 0 || len(value) > maxDraftIDBytes || hasUnsafeIdentifierRune(value) {
		return inputError{msg: "invalid draft identifier"}
	}
	return nil
}

func validAccessToken(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > maxAccessTokenBytes || hasUnsafeIdentifierRune(value) {
		return inputError{msg: "Memos access token contains invalid whitespace or control characters"}
	}
	return nil
}

func validContent(content string) error {
	if strings.TrimSpace(content) == "" || len([]rune(content)) > maxContentStateChars {
		return inputError{msg: "note content must be nonempty and at most 10000 characters"}
	}
	for _, r := range content {
		if r == 0 || isBiDiControl(r) || isLineSeparator(r) || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return inputError{msg: "note content contains unsupported control characters"}
		}
	}
	return nil
}

func sanitizeSingleLine(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case isBiDiControl(r):
			continue
		case r == '\r' || r == '\n' || r == '\t' || isLineSeparator(r) || unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiline(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	var prevCR bool
	for _, r := range text {
		if prevCR && r == '\n' {
			prevCR = false
			continue
		}
		prevCR = false
		switch {
		case isBiDiControl(r):
			continue
		case r == '\r':
			b.WriteByte('\n')
			prevCR = true
		case isLineSeparator(r):
			b.WriteByte('\n')
		case unicode.IsControl(r) && r != '\n' && r != '\t':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
