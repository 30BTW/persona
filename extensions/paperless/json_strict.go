package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxToolArgBytes        = 64 << 10
	maxConnectorParamBytes = maxToolArgBytes + 16<<10
	maxInitConfigBytes     = 64 << 10
	maxJSONNestDepth       = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldKey maps every rune to the minimum rune in its unicode.SimpleFold orbit so
// keys that Go's encoding/json treats as equal via strings.EqualFold collide.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			b.WriteByte(byte(r))
			continue
		}
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// checkStrictJSONObject verifies that raw contains exactly one JSON object within
// maxBytes and maxJSONNestDepth, with no trailing tokens and no duplicate keys at
// any nesting level (folded under EqualFold equivalence when caseInsensitive is true).
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive bool) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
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
			if delim, ok := tok.(json.Delim); !ok || delim != '{' {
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
				key = foldKey(key)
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

// decodeStrictObject decodes a single bounded UTF-8 JSON object with unique
// case-folded keys and rejects unknown fields and trailing tokens.
func decodeStrictObject(raw []byte, out any, maxBytes int, allowEmpty bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowEmpty {
			return nil
		}
		return errStrictJSON
	}
	if !utf8.Valid(trimmed) {
		return errStrictJSON
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

// decodeStrictEnvelope decodes a single bounded UTF-8 JSON object while allowing
// unknown fields for forward-compatible hub envelopes and config payloads.
func decodeStrictEnvelope(raw []byte, out any, maxBytes int, allowEmpty bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowEmpty {
			return nil
		}
		return errStrictJSON
	}
	if !utf8.Valid(trimmed) {
		return errStrictJSON
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return err
	}
	return json.Unmarshal(trimmed, out)
}

// decodeStrictAPIObject decodes a single bounded JSON object returned by Paperless-ngx,
// rejecting null/non-object bodies, trailing tokens, and duplicate or case-shadowed keys
// while tolerating additional server-side fields.
func decodeStrictAPIObject(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if err := checkStrictJSONObject(trimmed, maxResponseBytes, true); err != nil {
		return err
	}
	return json.Unmarshal(trimmed, out)
}
