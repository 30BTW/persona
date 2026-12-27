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
	maxArgsBytes      = 128 << 10
	maxStateBytes     = 16 << 10
	maxConnectorBytes = maxArgsBytes + 16<<10
	maxReceiptBytes   = 2 << 20
	maxResponseBytes  = 4 << 20
	maxJSONDepth      = 64
)

var errStrictJSON = errors.New("invalid JSON object")

type jsonFrame struct {
	isObject  bool
	expectKey bool
	seen      map[string]struct{}
}

// foldJSONKey maps a key to the smallest rune in its unicode.SimpleFold orbit.
// This is rune-based: indexing the original string with a byte offset from a
// lowercased copy would panic when a fold changes the byte length.
func foldJSONKey(key string) string {
	var b bytes.Buffer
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

// checkStrictJSONObject verifies one bounded JSON object with no trailing
// token and no duplicate object key at any depth. Nested keys are folded across
// unicode.SimpleFold orbits to block case-insensitive field shadowing. Top-level
// keys are folded only when foldTopLevel is true, because some top-level maps
// (such as request receipts) are case-sensitive identifiers.
func checkStrictJSONObject(raw []byte, maxBytes int, foldTopLevel bool) error {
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
				frames = append(frames, jsonFrame{isObject: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObject || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObject {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObject && frames[len(frames)-1].expectKey {
			key, ok := token.(string)
			if !ok {
				return errStrictJSON
			}
			if foldTopLevel || len(frames) > 1 {
				key = foldJSONKey(key)
			}
			seen := frames[len(frames)-1].seen
			if _, duplicate := seen[key]; duplicate {
				return errStrictJSON
			}
			seen[key] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObject {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func decodeStrictObject(raw json.RawMessage, maxBytes int, out any, disallowUnknown bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if disallowUnknown {
		if err := checkExactTopLevelKeys(trimmed, out); err != nil {
			return fmt.Errorf("invalid arguments: %w", err)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if disallowUnknown {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid arguments: trailing JSON value")
	}
	return nil
}

func decodeEnvelopeObject(raw json.RawMessage, maxBytes int, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
		return fmt.Errorf("invalid connector parameters: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("invalid connector parameters: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid connector parameters: trailing JSON value")
	}
	return nil
}

// exactTopLevelFieldNames returns the exact JSON tag names of a struct's
// exported fields. Only the top-level object is constrained; nested values
// keep the shared duplicate-key/fold checks.
func exactTopLevelFieldNames(out any) (map[string]struct{}, bool) {
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil, false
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
	return names, true
}

// checkExactTopLevelKeys rejects a top-level key that only matches a struct
// field through encoding/json's case/Unicode folding, even when it is the only
// occurrence. The canonical snake_case tag must be used exactly.
func checkExactTopLevelKeys(raw []byte, out any) error {
	allowed, ok := exactTopLevelFieldNames(out)
	if !ok {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil {
		return errStrictJSON
	}
	delim, isDelim := first.(json.Delim)
	if !isDelim || delim != '{' {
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
		if _, known := allowed[key]; !known {
			return errStrictJSON
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
}
