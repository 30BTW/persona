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
)

const (
	maxJSONDepth      = 64
	maxRequestIDBytes = 128
	maxDraftIDBytes   = 116 // leaves room for "ui-complete:" (12 bytes) within maxRequestIDBytes
)

type strictJSONOptions struct {
	allowUnknown    bool
	exactStructKeys bool
	mapTopLevel     bool
}

func isBiDiRune(r rune) bool {
	return r == '\u061C' ||
		r == '\u200E' || r == '\u200F' ||
		(r >= '\u202A' && r <= '\u202E') ||
		(r >= '\u2066' && r <= '\u2069')
}

func isLineBreakRune(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func isForbiddenSingleLineRune(r rune) bool {
	return r == 0 || unicode.IsControl(r) || isLineBreakRune(r) || isBiDiRune(r)
}

func isForbiddenMultilineRune(r rune) bool {
	return r == 0 || isBiDiRune(r) || r == '\u2028' || r == '\u2029' || (unicode.IsControl(r) && r != '\n' && r != '\t')
}

func sanitizeSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t' || isLineBreakRune(r):
			b.WriteByte(' ')
		case r == 0 || unicode.IsControl(r) || isBiDiRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\r':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			b.WriteByte('\n')
		case r == '\u0085' || r == '\u2028' || r == '\u2029':
			b.WriteByte('\n')
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == 0 || unicode.IsControl(r) || isBiDiRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func validRequestID(id string) bool {
	return len(id) > 0 && len(id) <= maxRequestIDBytes && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, isForbiddenSingleLineRune)
}

func validDraftID(id string) bool {
	return len(id) > 0 && len(id) <= maxDraftIDBytes && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, isForbiddenSingleLineRune)
}

// foldKey maps each rune to the smallest code point in its unicode.SimpleFold
// equivalence orbit so any two keys that encoding/json considers equivalent
// (including ASCII case, U+017F long s, and U+212A Kelvin sign) collide.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

func decodeStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("expected JSON object")
	}
	if err := inspectStrictJSONObject(trimmed, out, opts); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if !opts.allowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func inspectStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("expected JSON object")
	}

	var exactAllowed map[string]struct{}
	var foldedAllowed map[string]string
	var elemExact map[string]struct{}
	var elemFolded map[string]string
	if opts.exactStructKeys {
		if opts.mapTopLevel {
			elemExact, elemFolded = structFieldTagSets(mapValueType(out))
		} else {
			exactAllowed, foldedAllowed = structFieldTagSets(structTypeOf(out))
		}
	}

	if err := walkStrictObject(dec, 1, opts.mapTopLevel, opts.allowUnknown, exactAllowed, foldedAllowed, elemExact, elemFolded); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func walkStrictObject(
	dec *json.Decoder,
	depth int,
	isMapLevel bool,
	allowUnknown bool,
	exactAllowed map[string]struct{},
	foldedAllowed map[string]string,
	childExact map[string]struct{},
	childFolded map[string]string,
) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	seenExact := make(map[string]struct{})
	seenFolded := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected object field name")
		}
		if _, dup := seenExact[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seenExact[key] = struct{}{}
		if !isMapLevel {
			folded := foldKey(key)
			if _, dup := seenFolded[folded]; dup {
				return fmt.Errorf("case-conflicting JSON key %q", key)
			}
			seenFolded[folded] = struct{}{}
			if exactAllowed != nil {
				if _, exact := exactAllowed[key]; !exact {
					if canonical, matchesFolded := foldedAllowed[folded]; matchesFolded {
						return fmt.Errorf("JSON field %q must match exact key %q", key, canonical)
					}
					if !allowUnknown {
						return fmt.Errorf("unknown JSON field %q", key)
					}
				}
			}
		}
		if err := walkStrictValue(dec, depth+1, isMapLevel, allowUnknown, childExact, childFolded); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if endTok != json.Delim('}') {
		return errors.New("expected closing brace")
	}
	return nil
}

func walkStrictValue(
	dec *json.Decoder,
	depth int,
	parentWasMap bool,
	allowUnknown bool,
	exactAllowed map[string]struct{},
	foldedAllowed map[string]string,
) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		if parentWasMap {
			return errors.New("expected JSON object entry")
		}
		return nil
	}
	switch delim {
	case '{':
		if parentWasMap {
			return walkStrictObject(dec, depth, false, allowUnknown, exactAllowed, foldedAllowed, nil, nil)
		}
		return walkStrictObject(dec, depth, false, true, nil, nil, nil, nil)
	case '[':
		if parentWasMap {
			return errors.New("expected JSON object entry")
		}
		for dec.More() {
			if err := walkStrictValue(dec, depth+1, false, true, nil, nil); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if endTok != json.Delim(']') {
			return errors.New("expected closing bracket")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func structTypeOf(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func mapValueType(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Map {
		return nil
	}
	elem := t.Elem()
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	if elem.Kind() != reflect.Struct {
		return nil
	}
	return elem
}

func structFieldTagSets(t reflect.Type) (map[string]struct{}, map[string]string) {
	if t == nil {
		return nil, nil
	}
	exact := make(map[string]struct{}, t.NumField())
	folded := make(map[string]string, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag, ok := f.Tag.Lookup("json"); ok {
			if tag == "-" {
				continue
			}
			head, _, _ := strings.Cut(tag, ",")
			if head != "" {
				name = head
			}
		}
		exact[name] = struct{}{}
		folded[foldKey(name)] = name
	}
	return exact, folded
}
