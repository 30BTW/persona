package main

import (
	"regexp"
	"sort"
	"strings"
)

const redactedSecret = "[redacted]"

var (
	bearerTokenRE = regexp.MustCompile("(?i)\\b(bearer\\s+)([^\\s\"'`,;)]+)")
	jwtTokenRE    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	hubTokenRE    = regexp.MustCompile(`\bpext_[A-Za-z0-9_.-]{6,}\b`)
)

// redactText removes exact configured secrets (including 12-character prefixes and suffixes when long enough),
// bearer header tokens, JWT-shaped tokens, hub extension tokens, and unsafe control/BiDi runes.
func redactText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	var values []string
	seen := make(map[string]struct{}, len(secrets)*3)
	add := func(s string) {
		if len(s) < 6 {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		values = append(values, s)
	}
	for _, secret := range secrets {
		secret = strings.TrimSpace(secret)
		if secret == "" {
			continue
		}
		add(secret)
		if len(secret) >= 12 {
			add(secret[:12])
			add(secret[len(secret)-12:])
		}
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, v := range values {
		text = strings.ReplaceAll(text, v, redactedSecret)
	}
	text = bearerTokenRE.ReplaceAllString(text, "${1}"+redactedSecret)
	text = jwtTokenRE.ReplaceAllString(text, redactedSecret)
	text = hubTokenRE.ReplaceAllString(text, redactedSecret)
	return stripUnsafeControls(text)
}

func isUnsafeControl(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	if r < 0x20 || r == 0x7f {
		return true
	}
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

func stripUnsafeControls(s string) string {
	hasUnsafe := false
	for _, r := range s {
		if isUnsafeControl(r) {
			hasUnsafe = true
			break
		}
	}
	if !hasUnsafe {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		if isUnsafeControl(r) {
			return -1
		}
		return r
	}, s)
}

var sensitiveAttrWords = []string{
	"access_token",
	"refresh_token",
	"client_secret",
	"private_key",
	"api_key",
	"apikey",
	"password",
	"passwd",
	"authorization",
	"cookie",
	"secret",
	"token",
}

// isSensitiveAttr reports whether an entity attribute key carries credentials or access tokens
// (such as Home Assistant camera/media_player access_token) that must not be displayed to the assistant or UI.
func isSensitiveAttr(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, word := range sensitiveAttrWords {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}
