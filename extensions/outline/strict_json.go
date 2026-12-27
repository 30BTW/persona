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

const maxJSONDepth = 64

type strictJSONOptions struct {
	allowEmpty         bool
	allowNullAsEmpty   bool
	allowUnknown       bool
	topLevelExactMap   bool
	exactTopLevelNames []string
}

func decodeStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if opts.allowEmpty {
			return nil
		}
		return errors.New("expected JSON object")
	}
	if bytes.Equal(trimmed, []byte("null")) {
		if opts.allowNullAsEmpty {
			return nil
		}
		return errors.New("expected JSON object")
	}

	exactNames := opts.exactTopLevelNames
	if len(exactNames) == 0 && !opts.topLevelExactMap && out != nil {
		exactNames = structJSONFieldNames(out)
	}
	exactByLower := make(map[string]string, len(exactNames))
	for _, name := range exactNames {
		exactByLower[strings.ToLower(name)] = name
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("expected JSON object")
	}
	if err := validateJSONObjectBody(dec, 0, opts, exactByLower); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}

	if out == nil {
		return nil
	}
	d2 := json.NewDecoder(bytes.NewReader(trimmed))
	if !opts.allowUnknown {
		d2.DisallowUnknownFields()
	}
	if err := d2.Decode(out); err != nil {
		return err
	}
	if _, err := d2.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func validateJSONObjectBody(dec *json.Decoder, depth int, opts strictJSONOptions, topExactByLower map[string]string) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	exactKeys := make(map[string]struct{})
	foldedKeys := make(map[string]string)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invalid JSON: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected JSON field name")
		}
		if depth == 0 && opts.topLevelExactMap {
			if _, exists := exactKeys[key]; exists {
				return errors.New("duplicate JSON field")
			}
			exactKeys[key] = struct{}{}
		} else {
			lower := strings.ToLower(key)
			if _, exists := foldedKeys[lower]; exists {
				return errors.New("duplicate or case-conflicting JSON field")
			}
			foldedKeys[lower] = key
			if depth == 0 && len(topExactByLower) > 0 {
				if want, known := topExactByLower[lower]; known {
					if key != want {
						return errors.New("JSON field name must use exact case")
					}
				} else if !opts.allowUnknown {
					return errors.New("unknown JSON field")
				}
			}
		}
		if err := validateJSONValue(dec, depth+1); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return errors.New("expected JSON object end")
	}
	return nil
}

func validateJSONValue(dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateJSONObjectBody(dec, depth, strictJSONOptions{}, nil)
	case '[':
		for dec.More() {
			if err := validateJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invalid JSON: %w", err)
		}
		if d, ok := end.(json.Delim); !ok || d != ']' {
			return errors.New("expected JSON array end")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func structJSONFieldNames(out any) []string {
	t := reflect.TypeOf(out)
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	names := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	return names
}

func isBidiControl(r rune) bool {
	return r == 0x061C ||
		r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func isLineSeparator(r rune) bool {
	return r == '\r' || r == '\n' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func isForbiddenSingleLineRune(r rune) bool {
	return unicode.IsControl(r) || isLineSeparator(r) || isBidiControl(r)
}

func isForbiddenBodyControl(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t'
}

func sanitizeSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isBidiControl(r):
			continue
		case isLineSeparator(r) || unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isBidiControl(r):
			continue
		case r == '\u2028' || r == '\u2029' || r == '\u0085':
			b.WriteByte('\n')
		case r == '\r':
			continue
		case unicode.IsControl(r) && r != '\n' && r != '\t':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func validRequestID(id string) bool {
	return len(id) > 0 && len(id) <= maxRequestIDBytes && strings.TrimSpace(id) != "" && !strings.ContainsFunc(id, isForbiddenSingleLineRune)
}

func parseToken(raw string) (string, error) {
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || isBidiControl(r) }) {
		return "", errInvalidToken
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return "", errInvalidToken
	}
	return trimmed, nil
}
