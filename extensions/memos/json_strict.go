package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

const (
	maxJSONInputBytes = 1 << 20
	maxJSONDepth      = 64
)

type strictJSONOpts struct {
	maxBytes        int
	allowNull       bool
	allowUnknown    bool
	caseFoldTopKeys bool
}

// decodeStrictObject validates that raw is a single bounded JSON object with no trailing tokens,
// no duplicate keys, and (unless configured otherwise) exact-case field matching against out.
func decodeStrictObject(raw json.RawMessage, out any, opts strictJSONOpts) error {
	limit := opts.maxBytes
	if limit <= 0 {
		limit = maxJSONInputBytes
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > limit {
		return inputError{msg: "invalid arguments: JSON payload exceeds maximum size"}
	}
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if !opts.allowNull {
			return inputError{msg: "invalid arguments: expected a JSON object"}
		}
		trimmed = []byte("{}")
	}

	knownExact, knownFold := structJSONKeys(out)
	if err := validateStrictJSON(trimmed, knownExact, knownFold, opts); err != nil {
		return err
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if !opts.allowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
	}
	if _, err := dec.Token(); err != io.EOF {
		return inputError{msg: "invalid arguments: trailing JSON token"}
	}
	return nil
}

func structJSONKeys(out any) (exact map[string]bool, folded map[string]string) {
	if out == nil {
		return nil, nil
	}
	t := reflect.TypeOf(out)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, nil
	}
	exact = make(map[string]bool, t.NumField())
	folded = make(map[string]string, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" {
			name = f.Name
		}
		exact[name] = true
		folded[strings.ToLower(name)] = name
	}
	return exact, folded
}

func validateStrictJSON(data []byte, knownExact map[string]bool, knownFold map[string]string, opts strictJSONOpts) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return inputError{msg: "invalid arguments: expected a JSON object"}
	}
	if err := validateObjectBody(dec, 1, true, knownExact, knownFold, opts); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return inputError{msg: "invalid arguments: trailing JSON token"}
	}
	return nil
}

func validateObjectBody(dec *json.Decoder, depth int, top bool, knownExact map[string]bool, knownFold map[string]string, opts strictJSONOpts) error {
	if depth > maxJSONDepth {
		return inputError{msg: "invalid arguments: JSON nesting limit exceeded"}
	}
	seenExact := map[string]bool{}
	seenFold := map[string]bool{}
	checkFold := !top || opts.caseFoldTopKeys
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
		}
		key, ok := tok.(string)
		if !ok {
			return inputError{msg: "invalid arguments: expected object key"}
		}
		if seenExact[key] {
			return inputError{msg: fmt.Sprintf("invalid arguments: duplicate key %q", key)}
		}
		seenExact[key] = true
		lower := strings.ToLower(key)
		if checkFold {
			if seenFold[lower] {
				return inputError{msg: fmt.Sprintf("invalid arguments: conflicting key %q", key)}
			}
			seenFold[lower] = true
		}
		if top && len(knownExact) > 0 {
			if !knownExact[key] {
				if !opts.allowUnknown {
					return inputError{msg: fmt.Sprintf("invalid arguments: unknown field %q", key)}
				}
				if canonical, shadowed := knownFold[lower]; shadowed && canonical != key {
					return inputError{msg: fmt.Sprintf("invalid arguments: invalid casing for field %q", canonical)}
				}
			}
		}
		if err := validateValue(dec, depth+1, opts); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return inputError{msg: "invalid arguments: expected end of object"}
	}
	return nil
}

func validateValue(dec *json.Decoder, depth int, opts strictJSONOpts) error {
	if depth > maxJSONDepth {
		return inputError{msg: "invalid arguments: JSON nesting limit exceeded"}
	}
	tok, err := dec.Token()
	if err != nil {
		return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateObjectBody(dec, depth, false, nil, nil, opts)
	case '[':
		for dec.More() {
			if err := validateValue(dec, depth+1, opts); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return inputError{msg: fmt.Sprintf("invalid arguments: %v", err)}
		}
		if d, ok := endTok.(json.Delim); !ok || d != ']' {
			return inputError{msg: "invalid arguments: expected end of array"}
		}
		return nil
	default:
		return errors.New("invalid arguments: unexpected JSON delimiter")
	}
}
