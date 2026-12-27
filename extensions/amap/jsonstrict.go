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

const (
	maxJSONObjectBytes = 1 << 20
	maxJSONDepth       = 64
	maxConfigTextRunes = 160
	maxToolTextRunes   = 500
)

var errInvalidJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObject  bool
	expectKey bool
	seen      map[string]struct{}
}

// foldRune returns the smallest rune in the Unicode simple-case-fold orbit.
// encoding/json matches object keys through this orbit, so folded duplicates
// must be rejected instead of letting the last value win.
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

// checkStrictJSONObject rejects oversized or non-UTF-8 input, nesting beyond
// the bound, duplicate keys at every level, and trailing tokens after the root.
func checkStrictJSONObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errInvalidJSON
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errInvalidJSON
			}
			return nil
		}
		if err != nil {
			return errInvalidJSON
		}
		if !started {
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return errInvalidJSON
			}
		} else if len(frames) == 0 {
			return errInvalidJSON
		}
		started = true

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONDepth {
					return errInvalidJSON
				}
				frames = append(frames, jsonFrame{isObject: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errInvalidJSON
				}
				frames = append(frames, jsonFrame{isObject: false})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObject || !frames[len(frames)-1].expectKey {
					return errInvalidJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObject {
					return errInvalidJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObject {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObject && frames[len(frames)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errInvalidJSON
			}
			norm := foldJSONKey(key)
			if _, dup := frames[len(frames)-1].seen[norm]; dup {
				return errInvalidJSON
			}
			frames[len(frames)-1].seen[norm] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObject {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func structJSONKeys(out any) []string {
	t := reflect.TypeOf(out).Elem()
	keys := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name != "" {
			keys = append(keys, name)
		}
	}
	return keys
}

// validateRootKeys accepts unknown additive fields only when exact is false.
// A known key with different spelling or Unicode case folding is always bad.
func validateRootKeys(raw []byte, exact bool, allowed ...string) error {
	allowedSet := make(map[string]struct{}, len(allowed))
	folded := make(map[string]string, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
		folded[foldJSONKey(key)] = key
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errInvalidJSON
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errInvalidJSON
		}
		key, ok := keyTok.(string)
		if !ok {
			return errInvalidJSON
		}
		if exact {
			if _, ok := allowedSet[key]; !ok {
				return errInvalidJSON
			}
		} else if canonical, known := folded[foldJSONKey(key)]; known && key != canonical {
			return errInvalidJSON
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errInvalidJSON
		}
	}
	return nil
}

// decodeJSONObject validates one object and decodes it into out. Empty and
// null input are accepted as the zero value.
func decodeJSONObject(raw json.RawMessage, maxBytes int, out any, exact bool) error {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil
	}
	if err := checkStrictJSONObject(data, maxBytes); err != nil {
		return err
	}
	keys := structJSONKeys(out)
	if err := validateRootKeys(data, exact, keys...); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if exact {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return errInvalidJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return errInvalidJSON
	}
	return nil
}

func isBidiControl(r rune) bool {
	switch r {
	case 0x061C, 0x200E, 0x200F:
		return true
	}
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069
}

func hasUnsafeText(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) || isBidiControl(r) {
			return true
		}
	}
	return false
}

func validToolText(s string) bool {
	return utf8.RuneCountInString(s) <= maxToolTextRunes && !hasUnsafeText(s)
}

func validateArgsText(in args, copy userCopy) error {
	v := reflect.ValueOf(in)
	for i := range v.NumField() {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			if !validToolText(f.String()) {
				return errors.New(copy.argsInvalid)
			}
		case reflect.Slice:
			if f.Type().Elem().Kind() != reflect.String {
				continue
			}
			for j := range f.Len() {
				if !validToolText(f.Index(j).String()) {
					return errors.New(copy.argsInvalid)
				}
			}
		}
	}
	return nil
}
