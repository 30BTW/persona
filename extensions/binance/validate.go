package main

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRequestIDBytes = 128

var errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of 1 to 128 characters")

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

// validClientID validates a user-supplied client order id. An empty value is
// allowed when an order id is supplied instead. The length matches Binance's
// clientOrderId limit; whitespace, control/bidi characters and path
// separators are rejected even though the value is only sent as a query
// parameter.
func validClientID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > 36 || !utf8.ValidString(id) || hasPathTraversal(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}

// validateAPIKeyShape rejects malformed or visually spoofed API keys. An empty
// key means read-only mode and is valid. The value is checked after trimming,
// matching the key the signer actually uses.
func validateAPIKeyShape(apiKey string) error {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil
	}
	if len(apiKey) > 128 || !utf8.ValidString(apiKey) {
		return errors.New("API Key does not look like a Binance key")
	}
	for _, r := range apiKey {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) {
			return errors.New("API Key does not look like a Binance key")
		}
	}
	return nil
}
