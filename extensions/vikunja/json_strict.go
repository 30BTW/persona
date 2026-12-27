package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxArgsBytes           = 256 << 10
	maxJSONNestDepth       = 64
	maxConnectorParamBytes = maxArgsBytes
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldJSONKey maps a key to the minimum rune in its unicode.SimpleFold orbit.
// encoding/json matches field names through that equivalence relation, so
// ordinary lowercase comparison misses shadowing keys such as U+017F.
func foldJSONKey(s string) string {
	var b bytes.Buffer
	b.Grow(len(s))
	for _, r := range s {
		minR := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < minR {
				minR = next
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// checkStrictJSONObject rejects non-objects, trailing tokens, duplicate keys
// at every nesting level, and keys that are distinct but fold to the same
// struct field under encoding/json's case-insensitive matching. When known
// is non-nil, a folded alias of a known exact field name is rejected.
func checkStrictJSONObject(raw []byte, maxBytes int, caseInsensitive bool, known map[string]struct{}) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	knownCanonical := map[string]struct{}{}
	for name := range known {
		knownCanonical[foldJSONKey(name)] = struct{}{}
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
			rawKey, ok := tok.(string)
			if !ok {
				return errStrictJSON
			}
			isTopLevel := len(frames) == 1
			key := rawKey
			if !isTopLevel || caseInsensitive {
				// Nested objects always use the fold relation because their
				// duplicate keys can still collapse after later decoding.
				key = foldJSONKey(rawKey)
			}
			if isTopLevel {
				if _, knownFold := knownCanonical[key]; knownFold {
					if _, exact := known[rawKey]; !exact {
						return errStrictJSON
					}
				}
			}
			seen := frames[len(frames)-1].seen
			if _, duplicate := seen[key]; duplicate {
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

func knownJSONFields(out any) map[string]struct{} {
	t := reflect.TypeOf(out)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	fields := map[string]struct{}{}
	for i := range t.NumField() {
		field := t.Field(i)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		fields[name] = struct{}{}
	}
	return fields
}

func decodeStrictJSONObject(raw json.RawMessage, maxBytes int, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true, knownJSONFields(out)); err != nil {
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
