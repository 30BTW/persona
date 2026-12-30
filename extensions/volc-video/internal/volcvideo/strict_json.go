package volcvideo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

type strictObjectOpts struct {
	allowEmpty       bool
	exactKeys        map[string]struct{}
	knownExactKeys   map[string]struct{}
	forbidNullFields bool
}

var (
	generateArgsKeys = map[string]struct{}{
		"prompt":         {},
		"model":          {},
		"resolution":     {},
		"ratio":          {},
		"duration":       {},
		"fps":            {},
		"generate_audio": {},
		"seed":           {},
	}
	checkArgsKeys = map[string]struct{}{
		"id": {},
	}
	configKnownKeys = map[string]struct{}{
		"model":          {},
		"resolution":     {},
		"ratio":          {},
		"duration":       {},
		"generate_audio": {},
		"service_url":    {},
		"wait_seconds":   {},
	}
	mcpCallKnownKeys = map[string]struct{}{
		"contribution": {},
		"args":         {},
	}
	mcpDoKnownKeys = map[string]struct{}{
		"contribution": {},
		"args":         {},
		"request_id":   {},
	}
	settingsCheckKnownKeys = map[string]struct{}{
		"config":  {},
		"secrets": {},
	}
)

// decodeStrictObject validates raw as a strict UTF-8 JSON object without bare null, trailing tokens,
// lone UTF-16 surrogates, duplicate or case-folded keys, and then decodes it into v.
func decodeStrictObject(raw json.RawMessage, v any, opts strictObjectOpts) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if opts.allowEmpty {
			trimmed = []byte("{}")
		} else {
			return errors.New("expected a JSON object")
		}
	}
	if err := validateStrictJSONObject(trimmed, opts); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if opts.exactKeys != nil {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("the JSON input has more than one value")
	}
	return nil
}

func validateStrictJSONObject(raw []byte, opts strictObjectOpts) error {
	if !utf8.Valid(raw) {
		return errors.New("JSON contains invalid UTF-8")
	}
	if err := validateJSONSurrogates(raw); err != nil {
		return err
	}
	var knownFold map[string]string
	if opts.knownExactKeys != nil {
		knownFold = make(map[string]string, len(opts.knownExactKeys))
		for k := range opts.knownExactKeys {
			knownFold[simpleFoldKey(k)] = k
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("expected a JSON object")
	}
	if err := walkStrictObject(dec, 0, opts, knownFold); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("the JSON input has more than one value")
	}
	return nil
}

func walkStrictObject(dec *json.Decoder, depth int, opts strictObjectOpts, knownFold map[string]string) error {
	seenExact := map[string]struct{}{}
	seenFold := map[string]string{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("expected a JSON object key")
		}
		if _, dup := seenExact[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		fk := simpleFoldKey(key)
		if prev, dup := seenFold[fk]; dup {
			return fmt.Errorf("case-conflicting duplicate JSON key %q and %q", prev, key)
		}
		seenExact[key] = struct{}{}
		seenFold[fk] = key

		if depth == 0 {
			if opts.exactKeys != nil {
				if _, allowed := opts.exactKeys[key]; !allowed {
					return fmt.Errorf("unknown field %q", key)
				}
			} else if knownFold != nil {
				if canonical, match := knownFold[fk]; match && canonical != key {
					return fmt.Errorf("field %q must use exact case %q", key, canonical)
				}
			}
		}

		valTok, err := dec.Token()
		if err != nil {
			return err
		}
		if depth == 0 && opts.forbidNullFields && valTok == nil {
			return fmt.Errorf("field %q must not be null", key)
		}
		if err := walkStrictValue(dec, valTok, depth+1, opts, knownFold); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return errors.New("expected end of JSON object")
	}
	return nil
}

func walkStrictValue(dec *json.Decoder, tok json.Token, depth int, opts strictObjectOpts, knownFold map[string]string) error {
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkStrictObject(dec, depth, opts, knownFold)
	case '[':
		for dec.More() {
			elemTok, err := dec.Token()
			if err != nil {
				return err
			}
			if err := walkStrictValue(dec, elemTok, depth+1, opts, knownFold); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
			return errors.New("expected end of JSON array")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

// simpleFoldKey maps every rune to the smallest rune in its unicode.SimpleFold equivalence orbit,
// matching the case-folding relation used by strings.EqualFold and encoding/json.
func simpleFoldKey(s string) string {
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

// validateJSONSurrogates scans JSON strings and rejects unpaired UTF-16 surrogate escapes (\uD800-\uDFFF)
// that encoding/json would otherwise replace silently with U+FFFD.
func validateJSONSurrogates(raw []byte) error {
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
			return errors.New("truncated JSON string escape")
		}
		next := raw[i+1]
		if next != 'u' {
			// Skip escaped character (including \\ and \").
			i++
			continue
		}
		if i+6 > len(raw) {
			return errors.New("truncated JSON unicode escape")
		}
		r1, ok := parseHex4(raw[i+2 : i+6])
		if !ok {
			return errors.New("invalid JSON unicode escape")
		}
		if r1 >= 0xD800 && r1 <= 0xDBFF {
			// High surrogate must be paired with a following low surrogate \uDC00-\uDFFF.
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return errors.New("JSON string contains unpaired UTF-16 surrogate")
			}
			r2, ok := parseHex4(raw[i+8 : i+12])
			if !ok || r2 < 0xDC00 || r2 > 0xDFFF {
				return errors.New("JSON string contains unpaired UTF-16 surrogate")
			}
			i += 11
			continue
		}
		if r1 >= 0xDC00 && r1 <= 0xDFFF {
			return errors.New("JSON string contains unpaired UTF-16 surrogate")
		}
		i += 5
	}
	return nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= uint16(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}
