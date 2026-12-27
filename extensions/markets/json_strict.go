package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// stateMaxDepth bounds nesting in persisted state. The files are flat lists, so
// this is far above any real shape while stopping a pathological nested payload.
const stateMaxDepth = 64

var errStateNotJSON = errors.New("state file is not valid JSON")

// foldKey maps each rune to the smallest code point in its Unicode simple-fold
// equivalence orbit, so keys encoding/json treats as equivalent (case variants,
// the long s, the Kelvin sign) collide when an object is checked for duplicates.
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

// rejectDuplicateKeys walks a JSON value and rejects an object that repeats a
// key exactly or only after Unicode folding. It also enforces stateMaxDepth.
func rejectDuplicateKeys(dec *json.Decoder, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil // a scalar value
	}
	switch delim {
	case '{':
		if depth+1 > stateMaxDepth {
			return errors.New("state JSON too deeply nested")
		}
		seenExact := map[string]struct{}{}
		seenFolded := map[string]struct{}{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string)
			if _, dup := seenExact[key]; dup {
				return errors.New("duplicate JSON key " + key)
			}
			seenExact[key] = struct{}{}
			folded := foldKey(key)
			if _, dup := seenFolded[folded]; dup {
				return errors.New("case-conflicting JSON key " + key)
			}
			seenFolded[folded] = struct{}{}
			if err := rejectDuplicateKeys(dec, depth+1); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil { // closing '}'
			return err
		}
	case '[':
		if depth+1 > stateMaxDepth {
			return errors.New("state JSON too deeply nested")
		}
		for dec.More() {
			if err := rejectDuplicateKeys(dec, depth+1); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil { // closing ']'
			return err
		}
	}
	return nil
}

// decodeStateJSON strictly decodes a persisted state value: valid UTF-8, bounded
// nesting, no duplicate or case-folded keys, known struct fields only, and no
// token after the root value.
func decodeStateJSON(raw []byte, dst any) error {
	if !utf8.Valid(raw) {
		return errors.New("state file is not valid UTF-8")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return errStateNotJSON
	}
	walk := json.NewDecoder(bytes.NewReader(raw))
	if err := rejectDuplicateKeys(walk, 0); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("trailing token after state value")
		}
		return err
	}
	return nil
}
