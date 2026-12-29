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
	// maxArgsBytes bounds one tool/action argument object.
	maxArgsBytes = 256 << 10
	// maxRPCParamBytes bounds one connector envelope.
	maxRPCParamBytes = 1 << 20
	// maxJSONNestDepth bounds object/array nesting so a hostile payload cannot
	// make the tokenizer recurse without limit.
	maxJSONNestDepth = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune maps r to the smallest code point in its unicode.SimpleFold
// equivalence orbit. encoding/json matches struct fields with Unicode simple
// case folding (including non-ASCII orbits such as long s U+017F and Kelvin
// sign U+212A), so folded spellings must collide here too.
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

// checkStrictJSONObject verifies raw is valid UTF-8 holding a single bounded
// JSON object with no trailing tokens and no duplicate keys. At the top level,
// caseInsensitive decides whether keys are folded: argument objects reject
// folded variants of one field, while a map keyed by opaque request IDs keeps
// exact, case-sensitive identity. Nested objects always fold so duplicate
// spellings of one struct field cannot shadow each other.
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
			started = true
			frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			continue
		}
		if len(frames) == 0 {
			return errStrictJSON
		}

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

// jsonFieldNames returns the canonical JSON object keys encoding/json maps
// onto out's top-level struct fields.
func jsonFieldNames(out any) []string {
	v := reflect.ValueOf(out)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	t := v.Type()
	keys := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := f.Name
		if tag, ok := f.Tag.Lookup("json"); ok {
			if n := strings.Split(tag, ",")[0]; n != "" && n != "-" {
				name = n
			} else if n == "-" {
				continue
			}
		}
		keys = append(keys, name)
	}
	return keys
}

// decodeStrictObject validates a single bounded JSON object with no duplicate
// or Unicode-folded key variants and decodes it into out. Every top-level key
// must equal one of out's canonical JSON field names exactly; the whitelist
// applies only at the top level, while nested objects are checked for
// duplicates alone.
func decodeStrictObject(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxArgsBytes, true); err != nil {
		return errors.New("expected a single bounded JSON object without duplicate keys")
	}
	if allowed := jsonFieldNames(out); len(allowed) > 0 {
		if err := checkTopLevelKeyCase(trimmed, allowed...); err != nil {
			return err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

// checkTopLevelKeyCase requires every top-level key to equal one of the
// canonical allowed names exactly; folded or unknown spellings are rejected.
func checkTopLevelKeyCase(raw []byte, allowedKeys ...string) error {
	allowed := make(map[string]struct{}, len(allowedKeys))
	for _, k := range allowedKeys {
		allowed[k] = struct{}{}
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
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("unknown field %q", key)
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return errStrictJSON
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errStrictJSON
	}
	return nil
}

// rejectNullFields rejects an explicit JSON null for any named top-level
// field. It runs after decodeStrictObject has already validated the object.
func rejectNullFields(raw json.RawMessage, names ...string) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	wanted := make(map[string]struct{}, len(names))
	for _, name := range names {
		wanted[name] = struct{}{}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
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
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
		if _, check := wanted[key]; check && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("field %q must not be null", key)
		}
	}
	return nil
}

// decodeStrictEnvelope rejects malformed envelopes and exact or Unicode-folded
// duplicate keys but accepts additive fields from newer hubs. An empty or
// null envelope is treated as an empty params object so a parameterless handoff
// keeps working.
func decodeStrictEnvelope(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxRPCParamBytes, true); err != nil {
		return err
	}
	return json.Unmarshal(trimmed, out)
}
