package adbwire

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSerialLength matches the tool schema ceiling for adb device serials.
	MaxSerialLength = 128
	// MaxEndpointLength bounds host:port strings for wireless debugging endpoints.
	MaxEndpointLength = 260
)

// ContainsNUL reports whether s contains a NUL byte.
func ContainsNUL(s string) bool {
	return strings.IndexByte(s, 0) >= 0
}

// ContainsControlOrNUL reports whether s contains any ASCII control byte
// (< 0x20 or 0x7f), including NUL, CR, LF, and TAB.
func ContainsControlOrNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ValidateSerial trims and validates an explicit ADB device serial, rejecting
// flag-like values (leading '-'), whitespace, control bytes, path-dot tokens,
// and shell metacharacters while permitting USB, mDNS, and IPv4/IPv6 endpoints.
func ValidateSerial(serial string) (string, error) {
	s := strings.TrimSpace(serial)
	if s == "" {
		return "", errors.New("serial is empty")
	}
	if len(s) > MaxSerialLength {
		return "", fmt.Errorf("serial exceeds %d bytes", MaxSerialLength)
	}
	if strings.HasPrefix(s, "-") {
		return "", errors.New("serial must not start with '-'")
	}
	if s == "." || s == ".." {
		return "", errors.New("serial must not be a dot path")
	}
	if ContainsControlOrNUL(s) {
		return "", errors.New("serial must not contain control characters")
	}
	if strings.ContainsAny(s, "[]") {
		if _, err := ValidateEndpoint(s); err != nil {
			return "", fmt.Errorf("invalid bracketed serial: %w", err)
		}
		return s, nil
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == ':' || c == '-'
		if !ok {
			return "", fmt.Errorf("serial contains disallowed character %q", c)
		}
	}
	return s, nil
}

// ValidateEndpoint trims and validates a host:port wireless ADB endpoint
// (IPv4, bracketed IPv6, or RFC-1123 hostname with port 1..65535).
func ValidateEndpoint(address string) (string, error) {
	s := strings.TrimSpace(address)
	if s == "" {
		return "", errors.New("address must be host:port")
	}
	if len(s) > MaxEndpointLength {
		return "", fmt.Errorf("address exceeds %d bytes", MaxEndpointLength)
	}
	if ContainsControlOrNUL(s) || strings.ContainsAny(s, " \t") {
		return "", errors.New("address must not contain whitespace or control characters")
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil || host == "" || portStr == "" {
		return "", errors.New("address must be host:port")
	}
	if strings.HasPrefix(host, "-") {
		return "", errors.New("address host must not start with '-'")
	}
	if !validPort(portStr) {
		return "", errors.New("address port must be between 1 and 65535")
	}
	if strings.HasPrefix(s, "[") {
		if ip := net.ParseIP(host); ip == nil || !strings.Contains(host, ":") {
			return "", errors.New("bracketed address host must be a valid IPv6 literal")
		}
		return s, nil
	}
	if ip := net.ParseIP(host); ip != nil {
		return s, nil
	}
	if !validHostname(host) {
		return "", errors.New("address host must be a valid IP or hostname")
	}
	return s, nil
}

func validPort(s string) bool {
	if len(s) == 0 || len(s) > 5 || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func validHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			ok := (c >= 'a' && c <= 'z') ||
				(c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') ||
				c == '-'
			if !ok {
				return false
			}
		}
	}
	return true
}

// ClipUTF8 returns s truncated to at most maxBytes on a valid UTF-8 rune
// boundary, appending suffix when truncation occurs.
func ClipUTF8(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes && utf8.ValidString(s) {
		return s
	}
	valid := strings.ToValidUTF8(s, "\uFFFD")
	if len(valid) <= maxBytes {
		return valid
	}
	cut := 0
	for i := range valid {
		if i > maxBytes {
			break
		}
		cut = i
	}
	if cut == 0 {
		// Check whether the first rune itself fits within maxBytes.
		_, size := utf8.DecodeRuneInString(valid)
		if size <= maxBytes {
			cut = size
		}
	}
	return valid[:cut] + suffix
}
