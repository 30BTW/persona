package main

// Strict JSON boundary validation shared by the Health HTTP and MCP entry
// points. It rejects oversized bodies, deeply nested values, invalid UTF-8,
// duplicate keys (including Unicode fold collisions), case-spelled known keys
// and trailing tokens after the root value. The key scan is rune based so
// folding never produces a lowercased byte copy whose offsets could shift.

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
	strictJSONDefaultMaxBytes = 1 << 20
	strictJSONDefaultMaxDepth = 128
)

var errStrictJSONInvalid = errors.New("invalid JSON object")

type strictJSONOptions struct {
	MaxBytes              int
	MaxDepth              int
	DisallowUnknownFields bool
	ExactKeys             bool
	Envelope              bool
}

type strictKeyMode int

const (
	strictKeyNone strictKeyMode = iota
	strictKeyExact
	strictKeyEnvelope
)

func (o strictJSONOptions) limits() (int, int) {
	maxBytes := o.MaxBytes
	if maxBytes <= 0 {
		maxBytes = strictJSONDefaultMaxBytes
	}
	maxDepth := o.MaxDepth
	if maxDepth <= 0 {
		maxDepth = strictJSONDefaultMaxDepth
	}
	return maxBytes, maxDepth
}

func (o strictJSONOptions) keyMode() strictKeyMode {
	switch {
	case o.ExactKeys:
		return strictKeyExact
	case o.Envelope:
		return strictKeyEnvelope
	default:
		return strictKeyNone
	}
}

func strictJSONDecode(raw []byte, dst any, opts strictJSONOptions) error {
	maxBytes, maxDepth := opts.limits()
	trimmed, err := strictJSONInspect(raw, maxBytes, maxDepth, dst, opts.keyMode(), false)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if opts.DisallowUnknownFields {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func strictJSONDecodeFirst(raw []byte, dst any, opts strictJSONOptions) error {
	maxBytes, maxDepth := opts.limits()
	trimmed, err := strictJSONInspect(raw, maxBytes, maxDepth, dst, opts.keyMode(), true)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if opts.DisallowUnknownFields {
		dec.DisallowUnknownFields()
	}
	return dec.Decode(dst)
}

func strictJSONDecodeEnvelope(raw []byte, dst any, maxBytes int) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return strictJSONDecode(raw, dst, strictJSONOptions{MaxBytes: maxBytes, Envelope: true})
}

func strictJSONValidateObject(raw []byte, maxBytes int) error {
	_, err := strictJSONInspect(raw, maxBytes, strictJSONDefaultMaxDepth, nil, strictKeyNone, false)
	return err
}

type strictJSONFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
}

func strictJSONInspect(raw []byte, maxBytes, maxDepth int, dst any, mode strictKeyMode, allowTrailing bool) ([]byte, error) {
	if maxBytes > 0 && len(raw) > maxBytes {
		return nil, errStrictJSONInvalid
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !utf8.Valid(trimmed) {
		return nil, errStrictJSONInvalid
	}
	known := strictJSONKnownNames(dst)
	if err := strictJSONScan(trimmed, maxDepth, known, mode, allowTrailing); err != nil {
		return nil, err
	}
	return trimmed, nil
}

func strictJSONScan(raw []byte, maxDepth int, known map[string]struct{}, mode strictKeyMode, allowTrailing bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []strictJSONFrame
	started := false
	for {
		token, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStrictJSONInvalid
			}
			return nil
		}
		if err != nil {
			return errStrictJSONInvalid
		}
		if !started {
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSONInvalid
			}
		} else if len(frames) == 0 {
			return errStrictJSONInvalid
		}
		started = true

		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxDepth {
					return errStrictJSONInvalid
				}
				frames = append(frames, strictJSONFrame{object: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxDepth {
					return errStrictJSONInvalid
				}
				frames = append(frames, strictJSONFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].object || !frames[len(frames)-1].expectKey {
					return errStrictJSONInvalid
				}
				frames = frames[:len(frames)-1]
				if len(frames) == 0 && allowTrailing {
					return nil
				}
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].object {
					return errStrictJSONInvalid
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
				return errStrictJSONInvalid
			}
			folded := strictJSONFoldKey(key)
			if _, duplicate := frames[len(frames)-1].seen[folded]; duplicate {
				return errStrictJSONInvalid
			}
			frames[len(frames)-1].seen[folded] = struct{}{}
			if len(frames) == 1 {
				if err := strictJSONTopKeyError(key, known, mode); err != nil {
					return err
				}
			}
			frames[len(frames)-1].expectKey = false
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].object {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func strictJSONTopKeyError(key string, known map[string]struct{}, mode strictKeyMode) error {
	if mode == strictKeyNone || len(known) == 0 {
		return nil
	}
	if _, exact := known[key]; exact {
		return nil
	}
	switch mode {
	case strictKeyExact:
		return errStrictJSONInvalid
	case strictKeyEnvelope:
		for name := range known {
			if strings.EqualFold(key, name) {
				return errStrictJSONInvalid
			}
		}
	}
	return nil
}

func strictJSONKnownNames(dst any) map[string]struct{} {
	t := reflect.TypeOf(dst)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil
	}
	names := make(map[string]struct{})
	strictJSONCollectNames(t.Elem(), names, 0, map[reflect.Type]bool{})
	return names
}

func strictJSONCollectNames(st reflect.Type, names map[string]struct{}, depth int, seen map[reflect.Type]bool) {
	if depth > 8 || seen[st] {
		return
	}
	seen[st] = true
	for i := 0; i < st.NumField(); i++ {
		field := st.Field(i)
		tag := field.Tag.Get("json")
		tagName, hasTag := "", tag != ""
		if hasTag {
			tagName = strings.Split(tag, ",")[0]
		}
		if field.Anonymous && (!hasTag || tagName == "") {
			inner := field.Type
			if inner.Kind() == reflect.Ptr {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				strictJSONCollectNames(inner, names, depth+1, seen)
				continue
			}
		}
		if tagName == "-" {
			continue
		}
		name := tagName
		if name == "" {
			name = field.Name
		}
		names[name] = struct{}{}
	}
}

func strictJSONFoldKey(key string) string {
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
