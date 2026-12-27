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
	maxArgsBytes           = 1 << 20
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxJSONNestDepth       = 64
)

var errStrictJSON = errors.New("invalid JSON object")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit.
func foldRune(r rune) rune {
	minRune := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < minRune {
			minRune = next
		}
	}
	return minRune
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

// checkStrictJSONObject validates a single bounded JSON object with no
// duplicate keys (compared across Unicode fold orbits), no trailing tokens and
// a depth cap. When rootCaseSensitive is true the top-level object keys are
// compared verbatim (receipt request ids); nested keys are always folded.
func checkStrictJSONObject(raw []byte, maxBytes int, rootCaseSensitive bool) error {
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
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{})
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
			normalized := key
			if !rootCaseSensitive || len(frames) > 1 {
				normalized = foldJSONKey(key)
			}
			seen := frames[len(frames)-1].seen
			if _, duplicate := seen[normalized]; duplicate {
				return errStrictJSON
			}
			seen[normalized] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// validateTopLevelKeys constrains the root object keys. With exact=true every
// key must match an allowed name verbatim; otherwise additive keys are allowed
// but a known key must keep its exact spelling.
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
			if _, known := exactSet[key]; !known {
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
	if err := checkStrictJSONObject(data, maxBytes, false); err != nil {
		return nil, err
	}
	return data, nil
}

// decodeStrictObject validates one object and, when exact is true, restricts
// root keys to allowed names with exact spelling and rejects unknown fields.
func decodeStrictObject(raw json.RawMessage, maxBytes int, out any, exact bool, allowed ...string) error {
	data, err := strictObjectBytes(raw, maxBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, exact, allowed...); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if exact {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

// decodeConnectorObject accepts an empty or single null envelope and additive
// hub fields, but requires the known envelope keys to keep exact spelling.
func decodeConnectorObject(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	data, err := strictObjectBytes(raw, maxConnectorParamBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, false, "contribution", "name", "args", "request_id"); err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// hasUnsafeRune rejects whitespace, control and BiDi formatting characters.
func hasUnsafeRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
	})
}
