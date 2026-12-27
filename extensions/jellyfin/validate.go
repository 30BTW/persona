package main

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxRequestIDBytes   = 128
	maxTokenBytes       = 1024
	maxInstanceURLBytes = 2048
	// uiFavoritePrefix is the request-id prefix used by the favorite UI action.
	uiFavoritePrefix = "ui-favorite:"
	// maxDraftIDLen leaves room for the longest UI request-id prefix so a page
	// draft can never grow the persisted request id past maxRequestIDBytes.
	maxDraftIDLen = maxRequestIDBytes - len(uiFavoritePrefix)
)

var errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
var errInvalidToken = errors.New("Jellyfin API key contains unsupported whitespace, control or bidirectional characters")

// isBidiControl reports Unicode bidirectional formatting controls that can
// visually spoof identifiers, including the Arabic mark U+061C.
func isBidiControl(r rune) bool {
	switch r {
	case 0x061C, 0x200E, 0x200F,
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E,
		0x2066, 0x2067, 0x2068, 0x2069:
		return true
	}
	return false
}

// hasPathTraversal rejects separators and parent-directory segments even
// though ids are only map keys: they must never be usable as a path component.
func hasPathTraversal(id string) bool {
	return strings.ContainsAny(id, `/\`) || strings.Contains(id, "..")
}

// validRequestID keeps connector request ids safe as in-memory and persisted
// map keys: nonempty, bounded byte length, valid UTF-8, no whitespace, control
// or bidirectional formatting characters and no path traversal.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDBytes || !utf8.ValidString(id) || hasPathTraversal(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}

// validDraftID validates the UI draft id before it is prefixed into a request
// id. Empty is allowed for views that are not writing; the favorite action
// additionally requires a non-empty draft.
func validDraftID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > maxDraftIDLen || !utf8.ValidString(id) || hasPathTraversal(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}

// validateToken rejects values that could inject headers or be malformed. An
// empty token means the connector is disabled. The raw value is checked before
// any trimming so surrounding control characters cannot be silently stripped.
func validateToken(token string) error {
	if token == "" {
		return nil
	}
	if len(token) > maxTokenBytes || !utf8.ValidString(token) {
		return errInvalidToken
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) {
			return errInvalidToken
		}
	}
	return nil
}

// validSearchQuery bounds a search term and rejects control/bidi characters.
// Spaces remain allowed because they separate search words.
func validSearchQuery(query string) bool {
	query = strings.TrimSpace(query)
	if len([]rune(query)) > maxQueryChars || !utf8.ValidString(query) {
		return false
	}
	return !strings.ContainsFunc(query, func(r rune) bool {
		return unicode.IsControl(r) || isBidiControl(r)
	})
}

func instanceURL(raw string) (string, error) {
	// Validate the original bytes before trimming: surrounding whitespace or a
	// trailing newline/control character must not be silently stripped.
	if raw == "" || len(raw) > maxInstanceURLBytes || !utf8.ValidString(raw) || strings.Contains(raw, `\`) {
		return "", errors.New("Jellyfin instance URL must be a clean absolute address")
	}
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r)
	}) {
		return "", errors.New("Jellyfin instance URL must be a clean absolute address")
	}
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", errors.New("Jellyfin instance URL must be a clean absolute address")
	}
	u, err := url.Parse(clean)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Jellyfin instance URL must be a clean absolute address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("Jellyfin requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}
