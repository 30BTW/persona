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
	// maxArgsBytes bounds a single tool argument object. Fields are short, so
	// the limit still leaves generous room for escaped Unicode.
	maxArgsBytes = 1 << 20
	// maxConnectorParamBytes leaves room for additive envelope fields around args.
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxConfigBytes         = 1 << 20
	maxJSONNestDepth       = 64
	maxQueryChars          = 200
	maxTagChars            = 60
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit.
// encoding/json matches object keys case-insensitively through this orbit, so
// two keys that fold to one value must be rejected instead of shadowing.
func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	return m
}

func foldJSONKey(key string) string { return strings.Map(foldRune, key) }

// checkStrictJSONObject verifies raw is a single JSON object within maxBytes
// and maxJSONNestDepth, with no trailing tokens and no duplicate keys at any
// level.
func checkStrictJSONObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
		return errStrictJSON
	}
	if !utf8.Valid(raw) {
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
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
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
			norm := foldJSONKey(key)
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

// validateTopLevelKeys checks only the root object. With exact=true every
// root key must be one of allowed and match the spelling exactly; otherwise
// unknown additive keys are tolerated while known keys must be exact.
func validateTopLevelKeys(raw []byte, exact bool, allowed ...string) error {
	exactSet := make(map[string]struct{}, len(allowed))
	folded := make(map[string]string, len(allowed))
	for _, key := range allowed {
		exactSet[key] = struct{}{}
		folded[foldJSONKey(key)] = key
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errStrictJSON
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errStrictJSON
		}
		key, ok := keyTok.(string)
		if !ok {
			return errStrictJSON
		}
		if exact {
			if _, ok := exactSet[key]; !ok {
				return errStrictJSON
			}
		} else if canonical, known := folded[foldJSONKey(key)]; known && key != canonical {
			return errStrictJSON
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
	return nil
}

func strictObjectBytes(raw json.RawMessage, maxBytes int) ([]byte, error) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		data = []byte(`{}`)
	}
	if err := checkStrictJSONObject(data, maxBytes); err != nil {
		return nil, err
	}
	return data, nil
}

// decodeStrictObject validates one object and, when exact is true, restricts
// root keys to allowed with exact spelling and rejects unknown fields.
func decodeStrictObject(raw json.RawMessage, maxBytes int, out any, exact bool, allowed ...string) error {
	data, err := strictObjectBytes(raw, maxBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, exact, allowed...); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if exact {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

// decodeConnectorObject accepts an empty or single-null envelope and additive
// hub fields, but requires known keys to keep exact spelling.
func decodeConnectorObject(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	data, err := strictObjectBytes(raw, maxConnectorParamBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, false, "contribution", "name", "args"); err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// hasControlOrBiDi rejects control characters and bidirectional formatting
// marks while allowing ordinary spaces and normal multilingual text.
func hasControlOrBiDi(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

// validFreeText enforces UTF-8, the rune cap and the control/BiDi policy for
// user-supplied search and tag text.
func validFreeText(s string, maxRunes int) bool {
	return utf8.ValidString(s) && len([]rune(s)) <= maxRunes && !hasControlOrBiDi(s)
}
