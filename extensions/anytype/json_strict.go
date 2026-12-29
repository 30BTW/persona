package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

const (
	maxArgsBytes           = 256 << 10
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxJSONNestDepth       = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// canonicalFold maps every Unicode rune to the smallest rune in its
// unicode.SimpleFold equivalence class, matching encoding/json's
// strings.EqualFold field lookup (including non-ASCII folds like Kelvin 'K'
// and long-S 'ſ').
func canonicalFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 128 {
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			b.WriteByte(byte(r))
			continue
		}
		minRune := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minRune {
				minRune = f
			}
		}
		if minRune >= 'A' && minRune <= 'Z' {
			minRune += 'a' - 'A'
		}
		b.WriteRune(minRune)
	}
	return b.String()
}

// checkStrictJSONObject verifies that raw holds a single JSON object within
// maxBytes and maxJSONNestDepth, with no trailing tokens and no duplicate
// object keys at any nesting level. When caseInsensitive is true, object keys
// are folded with canonicalFold to block Go encoding/json case-insensitive shadowing.
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive bool) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStrictJSON
			}
			return nil
		}
		if err != nil {
			return errStrictJSON
		}
		if !started {
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: make(map[string]struct{})})
			case '[':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: false})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObj || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObj {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj && frames[len(frames)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errStrictJSON
			}
			if caseInsensitive {
				key = canonicalFold(key)
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[key]; dup {
				return errStrictJSON
			}
			seen[key] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// checkTopLevelKeyCase inspects the top-level keys of a validated JSON object.
// When exactOnly is true, every top-level key must appear in keys with exact casing.
// When exactOnly is false, unknown keys are tolerated for forward compatibility,
// while any key that case-folds to a known key must match its canonical casing.
func checkTopLevelKeyCase(raw []byte, exactOnly bool, keys ...string) error {
	allowed := make(map[string]struct{}, len(keys))
	folded := make(map[string]string, len(keys))
	for _, k := range keys {
		allowed[k] = struct{}{}
		folded[canonicalFold(k)] = k
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errStrictJSON
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errStrictJSON
		}
		key, ok := tok.(string)
		if !ok {
			return errStrictJSON
		}
		if exactOnly {
			if _, ok := allowed[key]; !ok {
				return fmt.Errorf("unknown field %q", key)
			}
		} else if canonical, known := folded[canonicalFold(key)]; known && key != canonical {
			return fmt.Errorf("field %q must use canonical casing %q", key, canonical)
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return errStrictJSON
		}
	}
	return nil
}

func decodeStrictObject(raw json.RawMessage, maxBytes int, out any, allowedKeys ...string) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return errors.New("invalid arguments: expected a single bounded JSON object without duplicate keys")
	}
	if len(allowedKeys) > 0 {
		if err := checkTopLevelKeyCase(trimmed, true, allowedKeys...); err != nil {
			return fmt.Errorf("invalid arguments: %w", err)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid arguments: trailing JSON value")
	}
	return nil
}

func isBiDiControl(r rune) bool {
	switch r {
	case '\u061c', '\u200e', '\u200f':
		return true
	}
	return (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func hasUnsafeInlineChar(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isLineSeparator(r)
}

func hasUnsafeBodyChar(r rune) bool {
	return r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') || r == '\u2028' || r == '\u2029' || isBiDiControl(r)
}

func sanitizeSingleLine(s string) string {
	return strings.TrimSpace(cleanInlineText(s))
}

func sanitizeMultilineText(s string) string {
	return cleanMultilineText(s)
}

// hasLoneSurrogateEscape reports whether raw JSON contains a \uXXXX surrogate
// escape that is not part of a valid high/low pair. Go's JSON decoder replaces
// lone surrogates with U+FFFD instead of failing, so callers check this first.
func hasLoneSurrogateEscape(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '"' {
			inString = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return false
		}
		esc := raw[i+1]
		if esc != 'u' {
			i++
			continue
		}
		if i+5 >= len(raw) {
			return false
		}
		cu, ok := parseHex4(raw[i+2 : i+6])
		if !ok {
			return false
		}
		i += 5
		switch {
		case cu >= 0xD800 && cu <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return true
			}
			lo, ok := parseHex4(raw[i+3 : i+7])
			if !ok || lo < 0xDC00 || lo > 0xDFFF {
				return true
			}
			i += 6
		case cu >= 0xDC00 && cu <= 0xDFFF:
			return true
		}
	}
	return false
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}
