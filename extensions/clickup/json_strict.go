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
	maxRPCParamBytes = 1 << 20
	maxToolArgBytes  = 512 << 10
	maxJSONNestDepth = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit,
// matching the equivalence encoding/json uses when selecting struct fields.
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

// checkStrictJSONObject requires one bounded JSON object with no trailing value
// and no duplicate keys. Nested objects always use folded duplicate detection;
// caseInsensitive controls the top level so receipt IDs can remain case-sensitive.
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive bool) error {
	if !utf8.Valid(raw) || len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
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

// decodeStrictEnvelope accepts additive unknown fields from newer hubs while
// rejecting malformed objects and exact or Unicode-folded duplicate keys.
func decodeStrictEnvelope(raw []byte, out any) error {
	if err := checkStrictJSONObject(raw, maxRPCParamBytes, true); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// isUnsafeDisplayRune reports directional formatting and Unicode line separators
// that can spoof approval text or component boundaries.
func isUnsafeDisplayRune(r rune) bool {
	if r == 0 || r == ' ' || r == ' ' {
		return true
	}
	if r == '؜' || r == '‎' || r == '‏' {
		return true
	}
	return (r >= '‪' && r <= '‮') || (r >= '⁦' && r <= '⁩')
}
