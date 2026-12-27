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
	// maxStoreBytes bounds the persisted macro-radar.json loaded from disk.
	maxStoreBytes = 8 << 20
	// maxArgsBytes bounds one connector tool argument object.
	maxArgsBytes = 256 << 10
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
// JSON object with no trailing tokens and no duplicate keys. Top-level keys are
// folded only when caseInsensitive is true; nested objects always fold so
// duplicate spellings of one struct field cannot shadow each other.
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
// must equal one of out's canonical JSON field names exactly; nested objects
// are checked for duplicates alone. An empty or null payload decodes to the
// zero value, matching the connector's empty-args contract.
func decodeStrictObject(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := checkStrictJSONObject(trimmed, maxArgsBytes, true); err != nil {
		return errors.New("参数必须是单个 JSON 对象，且不能含重复或大小写折叠键")
	}
	if allowed := jsonFieldNames(out); len(allowed) > 0 {
		if err := checkTopLevelKeyCase(trimmed, allowed...); err != nil {
			return err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("参数格式无效：" + err.Error())
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("参数只能包含单个 JSON 对象")
	}
	return nil
}

// decodeStoredData validates the persisted data object strictly (UTF-8, single
// object, no duplicate/folded keys) but keeps additive top-level fields so a
// newer release can write keys an older binary ignores.
func decodeStoredData(raw []byte, out *Data) error {
	if err := checkStrictJSONObject(raw, maxStoreBytes, true); err != nil {
		return errCorrupt
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %v", errCorrupt, err)
	}
	return nil
}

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
			return fmt.Errorf("未知参数 %q", key)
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
