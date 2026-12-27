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
	// maxReceiptBytes bounds the persisted write-receipt file.
	maxReceiptBytes = 2 << 20
	// maxJSONDepth bounds object/array nesting so a hostile payload cannot make
	// the tokenizer recurse without limit.
	maxJSONDepth = 64
	// maxRequestIDBytes is the hub request_id contract and the persisted map key.
	maxRequestIDBytes = 128
	// maxDraftIDBytes leaves room for the longest UI action prefix
	// ("ui-archive:") so the composed request id stays within the contract.
	maxDraftIDBytes = maxRequestIDBytes - len("ui-archive:")
)

type strictJSONOptions struct {
	// allowUnknown keeps forward-compatible unknown fields while still rejecting
	// duplicate and case-folded collisions.
	allowUnknown bool
	// exactStructKeys requires known struct fields to use their exact JSON tag.
	exactStructKeys bool
	// mapTopLevel treats the top-level object as a map whose keys are
	// case-sensitive identifiers (such as receipt request ids), not struct fields.
	mapTopLevel bool
}

// foldKey maps every rune to the smallest code point in its unicode.SimpleFold
// orbit. encoding/json matches struct fields case-insensitively, including
// non-ASCII folds such as the long s U+017F and Kelvin sign U+212A, so two keys
// that fold to the same value are ambiguous and must be rejected.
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

// decodeStrictJSONObject validates a single bounded JSON object (valid UTF-8,
// no trailing tokens, no duplicate or folded keys) and decodes it into out.
func decodeStrictJSONObject(raw []byte, out any, maxBytes int, opts strictJSONOptions) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("expected JSON object")
	}
	if !utf8.Valid(trimmed) || (maxBytes > 0 && len(trimmed) > maxBytes) {
		return errors.New("invalid JSON object")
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

// decodeEnvelope accepts additive fields from newer hubs but rejects malformed,
// duplicate or folded keys. An absent or literal null params object is skipped.
func decodeEnvelope(raw json.RawMessage, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if len(trimmed) > maxRPCParamBytes || !utf8.Valid(trimmed) {
		return errors.New("invalid connector parameters")
	}
	return decodeStrictJSONObject(trimmed, out, maxRPCParamBytes, strictJSONOptions{allowUnknown: true, exactStructKeys: true})
}

func inspectStrictObject(raw []byte, out any, opts strictJSONOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("expected JSON object")
	}

	var exactAllowed, elemExact map[string]struct{}
	var foldedAllowed, elemFolded map[string]string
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
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

func structTypeOf(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func mapValueType(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Map {
		return nil
	}
	elem := t.Elem()
	for elem != nil && elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	if elem == nil || elem.Kind() != reflect.Struct {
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
			if head, _, _ := strings.Cut(tag, ","); head != "" {
				name = head
			}
		}
		exact[name] = struct{}{}
		folded[foldKey(name)] = name
	}
	return exact, folded
}

// validRequestID enforces the connector request_id contract and keeps
// whitespace/control/bidirectional characters out of persisted map keys.
func validRequestID(id string) bool {
	return utf8.ValidString(id) &&
		len(id) > 0 && len(id) <= maxRequestIDBytes &&
		!strings.ContainsFunc(id, invalidIDRune)
}

// validDraftID bounds the page draft id so the longest "ui-*" prefix plus the
// draft stays within the request_id contract.
func validDraftID(id string) bool {
	return utf8.ValidString(id) &&
		len(id) > 0 && len(id) <= maxDraftIDBytes &&
		!strings.ContainsFunc(id, invalidIDRune)
}

// invalidIDRune rejects control bytes, any whitespace (including internal
// spaces/tabs/newlines) and bidirectional formatting controls.
func invalidIDRune(r rune) bool {
	return unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r)
}

func validDraftIDOrEmpty(id string) bool {
	return id == "" || validDraftID(id)
}

// decode parses one tool/action argument object with per-schema exact field
// matching. Unknown and folded spellings are rejected at the top level.
func decode(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = json.RawMessage(`{}`)
	}
	if err := decodeStrictJSONObject(raw, out, maxArgsBytes, strictJSONOptions{
		allowUnknown:    false,
		exactStructKeys: true,
	}); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
