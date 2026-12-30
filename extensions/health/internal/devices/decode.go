package devices

// Strict JSON boundary for device tool and relay payloads. It rejects
// duplicate and Unicode-folded keys, invalid UTF-8, excessive depth and
// trailing tokens. The rune-based key scan never builds a lowercased byte
// copy, so offsets cannot shift when a folded rune changes UTF-8 length.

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

const maxRelayJSON = 64 << 20
const strictMaxDepth = 128

var errStrictJSONInvalid = errors.New("invalid JSON object")

type strictOptions struct {
	disallowUnknown bool
	exactKeys       bool
}

func decodeStrictJSON(raw []byte, dst any) error {
	return strictDecode(raw, dst, strictOptions{disallowUnknown: true, exactKeys: true})
}

func decodeJSON(raw []byte, dst any) error {
	return strictDecode(raw, dst, strictOptions{})
}

func strictDecode(raw []byte, dst any, opts strictOptions) error {
	trimmed, err := strictInspect(raw, dst, opts)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if opts.disallowUnknown {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

type strictFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
}

func strictInspect(raw []byte, dst any, opts strictOptions) ([]byte, error) {
	if len(raw) > maxRelayJSON {
		return nil, errStrictJSONInvalid
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !utf8.Valid(trimmed) || strictHasLoneSurrogate(trimmed) {
		return nil, errStrictJSONInvalid
	}
	known := strictKnownNames(dst)
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var frames []strictFrame
	started := false
	for {
		token, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return nil, errStrictJSONInvalid
			}
			break
		}
		if err != nil {
			return nil, errStrictJSONInvalid
		}
		if !started {
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return nil, errStrictJSONInvalid
			}
		} else if len(frames) == 0 {
			return nil, errStrictJSONInvalid
		}
		started = true
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= strictMaxDepth {
					return nil, errStrictJSONInvalid
				}
				frames = append(frames, strictFrame{object: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= strictMaxDepth {
					return nil, errStrictJSONInvalid
				}
				frames = append(frames, strictFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].object || !frames[len(frames)-1].expectKey {
					return nil, errStrictJSONInvalid
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].object {
					return nil, errStrictJSONInvalid
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].object && frames[len(frames)-1].expectKey {
			key, ok := token.(string)
			if !ok {
				return nil, errStrictJSONInvalid
			}
			folded := strictFoldKey(key)
			if _, duplicate := frames[len(frames)-1].seen[folded]; duplicate {
				return nil, errStrictJSONInvalid
			}
			frames[len(frames)-1].seen[folded] = struct{}{}
			if len(frames) == 1 && opts.exactKeys {
				if _, knownKey := known[key]; !knownKey {
					return nil, errStrictJSONInvalid
				}
			}
			frames[len(frames)-1].expectKey = false
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].object {
			frames[len(frames)-1].expectKey = true
		}
	}
	return trimmed, nil
}

func strictKnownNames(dst any) map[string]struct{} {
	t := reflect.TypeOf(dst)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil
	}
	names := map[string]struct{}{}
	var collect func(reflect.Type, int, map[reflect.Type]bool)
	collect = func(st reflect.Type, depth int, seen map[reflect.Type]bool) {
		if depth > 8 || seen[st] {
			return
		}
		seen[st] = true
		for i := 0; i < st.NumField(); i++ {
			field := st.Field(i)
			tag := field.Tag.Get("json")
			name, hasTag := "", tag != ""
			if hasTag {
				name = strings.Split(tag, ",")[0]
			}
			if field.Anonymous && (!hasTag || name == "") {
				inner := field.Type
				if inner.Kind() == reflect.Ptr {
					inner = inner.Elem()
				}
				if inner.Kind() == reflect.Struct {
					collect(inner, depth+1, seen)
					continue
				}
			}
			if name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			names[name] = struct{}{}
		}
	}
	collect(t.Elem(), 0, map[reflect.Type]bool{})
	return names
}

func strictFoldKey(key string) string {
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

// strictHasLoneSurrogate scans raw JSON string literals for unpaired UTF-16
// surrogate escapes (\uD800..\uDFFF) that encoding/json silently coerces to U+FFFD.
func strictHasLoneSurrogate(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '"' {
			inString = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return true
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		code, ok := parseStrictHex4(raw, i+2)
		if !ok {
			return true
		}
		i += 5
		if code >= 0xDC00 && code <= 0xDFFF {
			return true
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return true
			}
			low, ok := parseStrictHex4(raw, i+3)
			if !ok || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 6
		}
	}
	return false
}

func parseStrictHex4(raw []byte, start int) (uint16, bool) {
	if start+4 > len(raw) {
		return 0, false
	}
	var out uint16
	for j := 0; j < 4; j++ {
		b := raw[start+j]
		var nibble uint16
		switch {
		case b >= '0' && b <= '9':
			nibble = uint16(b - '0')
		case b >= 'a' && b <= 'f':
			nibble = uint16(b-'a') + 10
		case b >= 'A' && b <= 'F':
			nibble = uint16(b-'A') + 10
		default:
			return 0, false
		}
		out = (out << 4) | nibble
	}
	return out, true
}
