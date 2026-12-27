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
	maxArgsBytes           = 1 << 20
	maxConnectorParamBytes = maxArgsBytes + 4<<10
	maxJSONNestDepth       = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit
// so keys equivalent under encoding/json (unicode.SimpleFold / strings.EqualFold)
// map to the exact same canonical key. Taking the minimum rune catches fold
// shadowing such as U+017F ('ſ' <-> 's'/'S') that strings.ToLower misses.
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

// checkStrictJSONObject verifies that raw is a single JSON object within
// maxBytes and maxJSONNestDepth, with no trailing tokens and no duplicate
// object keys at any nesting level. When caseInsensitive is true, object keys
// are canonicalized across Unicode simple-fold orbits to block Go
// encoding/json case-insensitive field shadowing. Nested objects are always
// fold-checked so a folded key cannot shadow a struct field there either.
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
			canonical := key
			if caseInsensitive || len(frames) > 1 {
				canonical = foldJSONKey(key)
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[canonical]; dup {
				return errStrictJSON
			}
			seen[canonical] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// decodeStrictJSONObject validates raw as one strict JSON object and decodes it
// into out with unknown fields rejected.
func decodeStrictJSONObject(raw json.RawMessage, maxBytes int, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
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
