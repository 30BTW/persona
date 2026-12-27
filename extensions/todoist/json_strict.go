package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

const (
	maxRPCParamBytes = 256 << 10
	maxToolArgBytes  = 64 << 10
	maxJSONNestDepth = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit
// so keys equivalent under encoding/json (unicode.SimpleFold / strings.EqualFold)
// map to the exact same canonical key.
func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		m = min(m, f)
	}
	return m
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

// checkStrictJSONObject verifies that raw contains exactly one JSON object within
// maxBytes and maxJSONNestDepth, with no trailing tokens or delimiters and no
// duplicate object keys at any nesting level. When caseInsensitive is true (and
// always for nested objects), keys are canonicalized with Unicode simple case
// folding (unicode.SimpleFold) to match Go encoding/json and prevent shadowing.
// When requireLowerTopLevel is true, top-level keys must already be canonical
// lowercase so encoding/json cannot silently match uppercase or Unicode-folded
// variants onto lowercase fields.
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive, requireLowerTopLevel bool) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
		return errStrictJSON
	}
	return checkStrictReader(bytes.NewReader(raw), caseInsensitive, requireLowerTopLevel, maxJSONNestDepth)
}

// Streaming readers may have already consumed an enclosing object and
// array. Deduct those levels to preserve the document-wide depth bound.
func checkStrictReader(input io.Reader, caseInsensitive, requireLowerTopLevel bool, maxDepth int) error {
	if maxDepth < 1 {
		return errStrictJSON
	}
	dec := json.NewDecoder(input)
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
		if started && len(frames) == 0 {
			return errStrictJSON
		}
		if !started {
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSON
			}
			started = true
			frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: make(map[string]struct{})})
			continue
		}

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: make(map[string]struct{})})
			case '[':
				if len(frames) >= maxDepth {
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
			if requireLowerTopLevel && len(frames) == 1 {
				folded := norm
				if !caseInsensitive {
					folded = foldJSONKey(key)
				}
				if key != strings.ToLower(folded) {
					return errStrictJSON
				}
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

// decodeStrictEnvelope validates a bounded single JSON object without duplicate
// or case-shadowed keys while tolerating additive unknown fields from newer hubs.
func decodeStrictEnvelope(raw []byte, out any, maxBytes int) error {
	if err := checkStrictJSONObject(raw, maxBytes, true, false); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// isUnsafeDisplayRune reports BiDi directional formatting/override characters,
// Unicode line/paragraph separators, and NUL that can spoof approval summaries
// or confirmation prompts.
func isUnsafeDisplayRune(r rune) bool {
	if r == 0 || r == '\u2028' || r == '\u2029' {
		return true
	}
	if r == '\u061C' || r == '\u200E' || r == '\u200F' {
		return true
	}
	if (r >= '\u202A' && r <= '\u202E') || (r >= '\u2066' && r <= '\u2069') {
		return true
	}
	return false
}

// sanitizeOneLine removes BiDi/control characters and collapses line breaks and
// surrounding whitespace so untrusted text stays on one clean display line.
func sanitizeOneLine(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	lastSpace := true
	for _, r := range text {
		if isUnsafeDisplayRune(r) {
			if r == '\u2028' || r == '\u2029' {
				if !lastSpace {
					b.WriteByte(' ')
					lastSpace = true
				}
			}
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// sanitizeMultiline normalizes line endings and strips BiDi/control characters
// except newlines and tabs so untrusted descriptions render safely.
func sanitizeMultiline(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\u2028' || r == '\u2029' {
			b.WriteByte('\n')
			continue
		}
		if isUnsafeDisplayRune(r) {
			continue
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
