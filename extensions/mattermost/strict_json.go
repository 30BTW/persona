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
	maxJSONDepth           = 64
	maxConnectorParamBytes = 64 << 10
	maxToolArgBytes        = 64 << 10
	maxConfigBytes         = 64 << 10
)

type strictJSONOptions struct {
	maxBytes           int
	allowEmpty         bool
	allowNullAsEmpty   bool
	allowUnknown       bool
	exactTopLevelNames []string
}

// foldRune returns the smallest rune in r's Unicode simple case-folding orbit
// so keys equivalent under encoding/json (unicode.SimpleFold / strings.EqualFold)
// map to the exact same canonical key.
func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		m = min(m, f)
	}
	return m
}

func foldJSONKey(key string) string {
	return strings.Map(foldRune, key)
}

func decodeStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	if opts.maxBytes > 0 && len(raw) > opts.maxBytes {
		return errors.New("JSON payload exceeds size limit")
	}
	if !utf8.Valid(raw) {
		return errors.New("invalid UTF-8 JSON")
	}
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
	if len(exactNames) == 0 && out != nil {
		exactNames = structJSONFieldNames(out)
	}
	exactByFold := make(map[string]string, len(exactNames))
	for _, name := range exactNames {
		exactByFold[foldJSONKey(name)] = name
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("expected JSON object")
	}
	if err := validateJSONObjectBody(dec, 0, opts, exactByFold); err != nil {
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

func validateJSONObjectBody(dec *json.Decoder, depth int, opts strictJSONOptions, topExactByFold map[string]string) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	foldedKeys := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invalid JSON: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected JSON field name")
		}
		folded := foldJSONKey(key)
		if _, exists := foldedKeys[folded]; exists {
			return errors.New("duplicate or case-conflicting JSON field")
		}
		foldedKeys[folded] = struct{}{}
		if depth == 0 {
			if want, known := topExactByFold[folded]; known {
				if key != want {
					return errors.New("JSON field name must use exact case")
				}
			} else if !opts.allowUnknown {
				return errors.New("unknown JSON field")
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
		return validateJSONObjectBody(dec, depth, strictJSONOptions{allowUnknown: true}, nil)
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

func isBiDiControl(r rune) bool {
	return r == 0x061C ||
		r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func isLineSeparator(r rune) bool {
	return r == '\r' || r == '\n' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

func parseToken(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !utf8.ValidString(trimmed) {
		return "", errInvalidToken
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r)
	}) {
		return "", errInvalidToken
	}
	return trimmed, nil
}

func stripTerminalEscapes(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	noMoreOSCTerm := false
	for i := 0; i < len(s); {
		if s[i] != '\x1b' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
				j++
			}
			for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
				j++
			}
			if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
				i = j + 1
				continue
			}
		} else if i+1 < len(s) && s[i+1] == ']' && !noMoreOSCTerm {
			j := i + 2
			terminated := false
			for j < len(s) {
				if s[j] == '\x07' {
					j++
					terminated = true
					break
				}
				if s[j] == '\x1b' && j+1 < len(s) && s[j+1] == '\\' {
					j += 2
					terminated = true
					break
				}
				j++
			}
			if terminated {
				i = j
				continue
			}
			noMoreOSCTerm = true
		}
		i++
	}
	return b.String()
}

func sanitizeSingleLine(s string) string {
	s = stripTerminalEscapes(s)
	var b strings.Builder
	b.Grow(len(s))
	lastReplaced := false
	for _, r := range s {
		switch {
		case isBiDiControl(r):
			continue
		case isLineSeparator(r) || unicode.IsControl(r):
			if !lastReplaced {
				b.WriteByte(' ')
				lastReplaced = true
			}
		default:
			b.WriteRune(r)
			lastReplaced = false
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeMultiline(s string) string {
	s = stripTerminalEscapes(s)
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := range runes {
		r := runes[i]
		switch {
		case isBiDiControl(r):
			continue
		case r == '\r':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				continue
			}
			b.WriteByte('\n')
		case r == '\u2028' || r == '\u2029' || r == '\u0085':
			b.WriteByte('\n')
		case unicode.IsControl(r) && r != '\n' && r != '\t':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
