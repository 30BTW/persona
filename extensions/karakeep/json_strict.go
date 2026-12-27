package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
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

// foldRune maps r to the smallest code point in its unicode.SimpleFold
// equivalence orbit so keys matched equivalently by encoding/json (ASCII case
// as well as non-ASCII folds like long s U+017F and Kelvin sign U+212A) map to
// the exact same canonical key.
func foldRune(r rune) rune {
	minRune := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < minRune {
			minRune = f
		}
	}
	return minRune
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

// checkStrictJSONObject verifies that raw is valid UTF-8 holding a single JSON
// object within maxBytes and maxJSONNestDepth, with no trailing tokens and no
// duplicate keys at any nesting level. When caseInsensitive is true (and always
// for nested objects), keys are canonicalized using unicode.SimpleFold orbit
// minimums to match Go's encoding/json struct field lookup. When caseInsensitive
// is false, top-level map keys remain case-sensitive while rejecting exact
// duplicates and still folding nested struct keys.
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive bool) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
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
			norm := key
			if caseInsensitive || len(frames) > 1 {
				norm = foldJSONKey(key)
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[norm]; dup {
				return errStrictJSON
			}
			seen[norm] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// checkTopLevelKeyCase inspects the top-level keys of a validated JSON object.
// When exactOnly is true, every top-level key must appear in allowedKeys with
// exact canonical casing. When exactOnly is false, unknown keys are tolerated
// for rolling-upgrade compatibility while any key folding to a known field must
// use its canonical casing.
func checkTopLevelKeyCase(raw []byte, exactOnly bool, allowedKeys ...string) error {
	allowed := make(map[string]struct{}, len(allowedKeys))
	folded := make(map[string]string, len(allowedKeys))
	for _, k := range allowedKeys {
		allowed[k] = struct{}{}
		folded[foldJSONKey(k)] = k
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
		} else if canonical, known := folded[foldJSONKey(key)]; known && key != canonical {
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
	return decodeStrictNonNullObject(trimmed, maxBytes, out, allowedKeys...)
}

func decodeStrictNonNullObject(raw []byte, maxBytes int, out any, allowedKeys ...string) error {
	trimmed := bytes.TrimSpace(raw)
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return errors.New("invalid arguments: expected a single bounded JSON object without duplicate keys")
	}
	if err := checkTopLevelKeyCase(trimmed, true, allowedKeys...); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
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
	return r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') || r == '\u0085' || r == '\u2028' || r == '\u2029' || isBiDiControl(r)
}

func sanitizeSingleLine(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isLineSeparator(r) || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r) || isBiDiControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultilineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			b.WriteByte('\n')
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case unicode.IsControl(r) || isBiDiControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
