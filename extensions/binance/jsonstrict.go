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
	maxJSONDepth      = 64
	maxArgsBytes      = 64 << 10
	maxConnectorBytes = 128 << 10
	maxLedgerBytes    = 8 << 20
)

type strictJSONOptions struct {
	// allowUnknown keeps additive fields while still rejecting duplicate and
	// case-folded key collisions.
	allowUnknown bool
	// exactStructKeys requires known struct fields to use their exact JSON tag.
	exactStructKeys bool
}

// foldJSONKey maps every rune to the smallest code point in its
// unicode.SimpleFold orbit. encoding/json matches struct fields case
// insensitively, including non-ASCII folds such as U+017F and U+212A, so two
// keys that fold together are ambiguous and must be rejected. The scan is rune
// based, never a lowercased byte copy whose offsets could shift.
func foldJSONKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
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

// decodeStrictJSONObject validates one bounded JSON object, then decodes it.
// Input must be valid UTF-8, within maxBytes, with no trailing tokens, no
// duplicate keys and no case-fold collisions among struct fields.
func decodeStrictJSONObject(raw []byte, out any, maxBytes int, opts strictJSONOptions) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("expected JSON object")
	}
	if maxBytes > 0 && len(trimmed) > maxBytes {
		return errors.New("JSON payload exceeds the size limit")
	}
	if !utf8.Valid(trimmed) {
		return errors.New("invalid JSON: invalid UTF-8")
	}
	if err := inspectStrictObject(trimmed, out, opts); err != nil {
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

// decodeArgsObject decodes a tool or action argument object. Empty input and a
// single JSON null mean "no arguments" and become an empty object.
func decodeArgsObject(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte(`{}`)
	}
	if err := decodeStrictJSONObject(trimmed, out, maxArgsBytes, strictJSONOptions{exactStructKeys: true}); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// decodeEnvelopeObject decodes the connector envelope. Empty input and a
// single null mean zero values; additive fields are allowed, but duplicate,
// folded or non-object values are rejected.
func decodeEnvelopeObject(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := decodeStrictJSONObject(trimmed, out, maxConnectorBytes,
		strictJSONOptions{allowUnknown: true, exactStructKeys: true}); err != nil {
		return fmt.Errorf("invalid connector parameters: %w", err)
	}
	return nil
}

var jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()

func derefReflectType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// opaqueJSONType reports types whose JSON value is decoded by their own
// UnmarshalJSON (time.Time, json.RawMessage, ...); their internals are not
// inspected against struct/map schemas.
func opaqueJSONType(t reflect.Type) bool {
	if t == nil {
		return true
	}
	t = derefReflectType(t)
	if t == nil {
		return true
	}
	if t.Implements(jsonUnmarshalerType) {
		return true
	}
	return reflect.PointerTo(t).Implements(jsonUnmarshalerType)
}

// structSchema maps exact JSON field names to their Go field type and folded
// keys to the exact name, flattening anonymous embedded structs.
type structSchema struct {
	exact  map[string]reflect.Type
	folded map[string]string
}

func buildStructSchema(t reflect.Type) *structSchema {
	s := &structSchema{exact: map[string]reflect.Type{}, folded: map[string]string{}}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		t = derefReflectType(t)
		if t == nil || t.Kind() != reflect.Struct {
			return
		}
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
				if head, _, _ := strings.Cut(tag, ","); head != "" {
					name = head
				}
			}
			// An anonymous embedded field with no JSON rename promotes its
			// fields, exactly as encoding/json does.
			if f.Anonymous && name == f.Name {
				ft := derefReflectType(f.Type)
				if ft != nil && ft.Kind() == reflect.Struct {
					walk(ft)
					continue
				}
			}
			s.exact[name] = f.Type
			s.folded[foldJSONKey(name)] = name
		}
	}
	walk(t)
	return s
}

type strictValidator struct {
	dec  *json.Decoder
	opts strictJSONOptions
}

func inspectStrictObject(raw []byte, out any, opts strictJSONOptions) error {
	v := &strictValidator{dec: json.NewDecoder(bytes.NewReader(raw)), opts: opts}
	v.dec.UseNumber()
	tok, err := v.dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("expected JSON object")
	}
	root := derefReflectType(reflect.TypeOf(out))
	return v.objectBody(root, 1)
}

// objectBody consumes the contents of an object whose opening '{' was already
// read. The Go type decides whether keys are struct fields (exact spelling,
// folded collisions rejected) or map keys (case sensitive: only an exact
// duplicate is rejected).
func (v *strictValidator) objectBody(t reflect.Type, depth int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	t = derefReflectType(t)
	if opaqueJSONType(t) {
		t = nil
	}
	switch {
	case t != nil && t.Kind() == reflect.Map:
		return v.mapBody(t.Elem(), depth)
	case t != nil && t.Kind() == reflect.Struct && v.opts.exactStructKeys:
		return v.structBody(buildStructSchema(t), depth)
	default:
		// Interface, raw JSON or a type mismatch: accept arbitrary keys.
		return v.genericObjectBody(depth)
	}
}

func (v *strictValidator) structBody(schema *structSchema, depth int) error {
	seenExact := make(map[string]struct{})
	seenFolded := make(map[string]struct{})
	for v.dec.More() {
		tok, err := v.dec.Token()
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
		folded := foldJSONKey(key)
		if _, dup := seenFolded[folded]; dup {
			return fmt.Errorf("case-conflicting JSON key %q", key)
		}
		seenFolded[folded] = struct{}{}

		var fieldType reflect.Type
		if ft, known := schema.exact[key]; known {
			fieldType = ft
		} else if canonical, matchesFolded := schema.folded[folded]; matchesFolded {
			return fmt.Errorf("JSON field %q must match exact key %q", key, canonical)
		} else if !v.opts.allowUnknown {
			return fmt.Errorf("unknown JSON field %q", key)
		}
		if err := v.value(fieldType, depth+1); err != nil {
			return err
		}
	}
	return expectClosing(v.dec, '}')
}

func (v *strictValidator) mapBody(elemType reflect.Type, depth int) error {
	seen := make(map[string]struct{})
	for v.dec.More() {
		tok, err := v.dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected object field name")
		}
		// Map keys are case sensitive: "reqA" and "reqa" are distinct ids.
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seen[key] = struct{}{}
		if err := v.value(elemType, depth+1); err != nil {
			return err
		}
	}
	return expectClosing(v.dec, '}')
}

func (v *strictValidator) genericObjectBody(depth int) error {
	seen := make(map[string]struct{})
	for v.dec.More() {
		tok, err := v.dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected object field name")
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seen[key] = struct{}{}
		if err := v.value(nil, depth+1); err != nil {
			return err
		}
	}
	return expectClosing(v.dec, '}')
}

func (v *strictValidator) arrayBody(elemType reflect.Type, depth int) error {
	for v.dec.More() {
		if err := v.value(elemType, depth+1); err != nil {
			return err
		}
	}
	return expectClosing(v.dec, ']')
}

func expectClosing(dec *json.Decoder, want json.Delim) error {
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if endTok != json.Delim(want) {
		return fmt.Errorf("expected closing %q", string(want))
	}
	return nil
}

// value consumes one JSON value and validates its nested shape against t.
func (v *strictValidator) value(t reflect.Type, depth int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	tok, err := v.dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	t = derefReflectType(t)
	if opaqueJSONType(t) {
		t = nil
	}
	switch delim {
	case '{':
		return v.objectBody(t, depth)
	case '[':
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		return v.arrayBody(elem, depth)
	default:
		return errors.New("unexpected JSON delimiter")
	}
}
