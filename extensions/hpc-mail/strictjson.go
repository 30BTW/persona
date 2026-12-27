package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounded strict decoding for data that originates from the hub or the
// model: valid UTF-8, a single JSON object, bounded size and depth, no
// trailing token, no duplicate keys (including Unicode fold collisions), and
// exact spelling of known keys. Additive keys from a newer hub stay accepted;
// truly unknown keys are rejected by the caller's DisallowUnknownFields.

const (
	maxToolArgsBytes = 64 << 10
	maxConfigBytes   = 256 << 10
	maxParamsBytes   = 1 << 20
	maxJSONDepth     = 64
)

var (
	errStrictJSON = errors.New("invalid JSON object")
	nullLiteral   = []byte("null")
)

type jsonFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
}

// foldJSONKey maps a key to the smallest rune in its unicode.SimpleFold orbit.
// The scan is rune based so byte offsets from a folded copy can never shift
// when a rune's lowercase form changes UTF-8 byte length.
func foldJSONKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range key {
		minRune := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < minRune {
				minRune = next
			}
		}
		b.WriteRune(minRune)
	}
	return b.String()
}

// checkStrictObject validates one bounded JSON value that must be a single
// object: valid UTF-8, depth limit, no trailing token and no duplicate keys,
// including keys that collide across Unicode fold orbits.
func checkStrictObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		token, err := dec.Token()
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
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{object: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].object || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].object {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		top := len(frames) - 1
		if top >= 0 && frames[top].object && frames[top].expectKey {
			key, ok := token.(string)
			if !ok {
				return errStrictJSON
			}
			folded := foldJSONKey(key)
			if _, duplicate := frames[top].seen[folded]; duplicate {
				return errStrictJSON
			}
			frames[top].seen[folded] = struct{}{}
			frames[top].expectKey = false
			continue
		}

		if top >= 0 && frames[top].object {
			frames[top].expectKey = true
		}
	}
}

// exactJSONNames returns the canonical JSON names of a struct's fields,
// honoring explicit json tags and skipping "-" fields.
func exactJSONNames(out any) map[string]struct{} {
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil
	}
	names := map[string]struct{}{}
	st := t.Elem()
	for i := 0; i < st.NumField(); i++ {
		field := st.Field(i)
		name := field.Name
		if tag := field.Tag.Get("json"); tag != "" {
			name = strings.Split(tag, ",")[0]
			if name == "-" {
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		names[name] = struct{}{}
	}
	return names
}

// checkKnownSpelling rejects case/fold variants of known top-level keys while
// allowing additive keys from a newer host.
func checkKnownSpelling(raw []byte, known map[string]struct{}) error {
	if len(known) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil {
		return errStrictJSON
	}
	delim, ok := first.(json.Delim)
	if !ok || delim != '{' {
		return errStrictJSON
	}
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return errStrictJSON
		}
		if err != nil {
			return errStrictJSON
		}
		if d, ok := token.(json.Delim); ok && d == '}' {
			return nil
		}
		key, ok := token.(string)
		if !ok {
			return errStrictJSON
		}
		for name := range known {
			if strings.EqualFold(key, name) && key != name {
				return errStrictJSON
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
}

// decodeStrictObjectInto validates a single object and decodes it into out.
// Empty input and JSON null decode to the zero value, matching connector and
// config compatibility requirements.
func decodeStrictObjectInto(raw []byte, out any, maxBytes int) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, nullLiteral) {
		return nil
	}
	if err := checkStrictObject(trimmed, maxBytes); err != nil {
		return err
	}
	if err := checkKnownSpelling(trimmed, exactJSONNames(out)); err != nil {
		return err
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return errStrictJSON
	}
	return nil
}
