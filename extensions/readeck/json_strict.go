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

// maxArgsBytes bounds one tool/action argument object. The largest accepted
// field is a 30,000-rune note; JSON can escape each non-ASCII rune as a
// surrogate pair of up to 12 bytes, so the worst-case encoded note is about
// 360 KiB and this cap leaves headroom above it.
const maxArgsBytes = 512 << 10

// maxJSONNestDepth bounds object/array nesting so a hostile argument cannot
// make the tokenizer recurse without limit.
const maxJSONNestDepth = 64

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune maps r to the smallest code point in its unicode.SimpleFold
// equivalence orbit so keys matched equivalently by encoding/json (ASCII case
// as well as non-ASCII folds such as long s U+017F and Kelvin sign U+212A) map to
// the exact same canonical key.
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

// checkStrictJSONObject verifies that raw is valid UTF-8 holding a single JSON
// object within maxBytes and maxJSONNestDepth, with no trailing tokens and no
// duplicate keys at any nesting level. Keys are canonicalized with the same
// Unicode simple folding encoding/json uses for struct field lookup, so a
// second spelling of one field cannot shadow the first.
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
// or Unicode-folded key variants and decodes it into out. Top-level keys must
// match the struct's canonical JSON names exactly.
func decodeStrictObject(raw json.RawMessage, out any) error {
	return decodeStrictObjectBounded(raw, out, maxArgsBytes)
}

// decodeStrictObjectBounded is decodeStrictObject with an explicit byte cap.
// Persisted receipts live in a file bounded by maxReceiptStoreSize, so each
// receipt entry is validated against that larger store cap rather than the
// smaller tool-argument cap.
func decodeStrictObjectBounded(raw json.RawMessage, out any, maxBytes int) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxBytes, true); err != nil {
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
	return nil
}
