// Package strictjson provides strict single-object JSON validation and decoding for the imessage extension.
//
// It rejects non-object values, trailing tokens, excessive nesting or payload sizes, invalid UTF-8,
// and duplicate object keys at any nesting level using Unicode simple case folding (unicode.SimpleFold),
// matching Go's encoding/json struct field matching so alternate case or Unicode-folded variants
// (such as U+017F Latin small letter long s or U+212A Kelvin sign) cannot duplicate or shadow keys.
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	defaultMaxBytes = 2 << 20 // 2 MiB
	maxNestDepth    = 64
)

var (
	// ErrInvalidJSON reports malformed JSON, invalid UTF-8, or nesting depth overflow.
	ErrInvalidJSON = errors.New("invalid JSON")
	// ErrNotObject reports a JSON value whose top-level token is not an object.
	ErrNotObject = errors.New("JSON value must be an object")
	// ErrTooLarge reports a JSON payload exceeding the configured byte limit.
	ErrTooLarge = errors.New("JSON payload too large")
	// ErrDuplicateKey reports duplicate or Unicode simple-case-fold colliding keys in an object.
	ErrDuplicateKey = errors.New("duplicate JSON object key")
	// ErrUnknownField reports a top-level field outside the declared schema allowlist.
	ErrUnknownField = errors.New("unknown JSON field")
	// ErrNonCanonicalKey reports a known protocol field spelled with a non-canonical case or Unicode-folded variant.
	ErrNonCanonicalKey = errors.New("non-canonical JSON key")
	// ErrTrailingToken reports unexpected trailing data after the top-level JSON object.
	ErrTrailingToken = errors.New("trailing data after JSON object")
)

// Options configures strict single-object JSON validation and decoding.
type Options struct {
	// MaxBytes caps the raw input size; non-positive values default to 2 MiB.
	MaxBytes int
	// AllowEmpty accepts empty or whitespace-only input as an empty object without decoding into out.
	AllowEmpty bool
	// AllowNull accepts a single top-level JSON null as an empty object without decoding into out.
	AllowNull bool
	// AllowUnknown permits additive unknown top-level keys (rolling-upgrade compatibility) while still
	// rejecting duplicate/folded keys and non-canonical spellings of AllowedTopLevel keys.
	AllowUnknown bool
	// AllowedTopLevel lists the canonical top-level keys. When AllowUnknown is false, every top-level key
	// must exactly match an entry here. When AllowUnknown is true, any top-level key whose Unicode
	// simple-folded form matches an entry here must equal that canonical entry exactly.
	AllowedTopLevel []string
}

// FoldRune returns the smallest rune in r's Unicode simple case-folding orbit so keys that match
// under Go encoding/json (unicode.SimpleFold / strings.EqualFold) map to the same canonical rune.
func FoldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	return m
}

// FoldKey maps every rune in key to the smallest code point in its Unicode simple case-folding orbit.
func FoldKey(key string) string {
	return strings.Map(FoldRune, key)
}

type frame struct {
	isObject  bool
	expectKey bool
	seen      map[string]struct{}
}

// ValidateObject verifies that raw contains a single JSON object adhering to opts.
func ValidateObject(raw []byte, opts Options) error {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	if len(raw) > maxBytes {
		return ErrTooLarge
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if opts.AllowEmpty {
			return nil
		}
		return ErrNotObject
	}
	if !utf8.Valid(raw) {
		return ErrInvalidJSON
	}

	knownByFolded := make(map[string]string, len(opts.AllowedTopLevel))
	for _, k := range opts.AllowedTopLevel {
		knownByFolded[FoldKey(k)] = k
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var frames []frame
	done := false

	for {
		tok, err := dec.Token()
		if len(frames) == 0 {
			if done {
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return ErrInvalidJSON
				}
				return ErrTrailingToken
			}
			if err != nil {
				return ErrInvalidJSON
			}
			if tok == nil && opts.AllowNull {
				done = true
				continue
			}
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
				return ErrNotObject
			}
			frames = append(frames, frame{
				isObject:  true,
				expectKey: true,
				seen:      map[string]struct{}{},
			})
			continue
		}

		if err != nil {
			return ErrInvalidJSON
		}

		top := &frames[len(frames)-1]
		if top.isObject && top.expectKey {
			if delim, ok := tok.(json.Delim); ok && delim == '}' {
				frames = frames[:len(frames)-1]
				if len(frames) == 0 {
					done = true
				}
				continue
			}
			key, ok := tok.(string)
			if !ok {
				return ErrInvalidJSON
			}
			folded := FoldKey(key)
			if _, dup := top.seen[folded]; dup {
				return ErrDuplicateKey
			}
			top.seen[folded] = struct{}{}

			if len(frames) == 1 {
				canonical, known := knownByFolded[folded]
				if !opts.AllowUnknown {
					if !known {
						return ErrUnknownField
					}
					if key != canonical {
						return ErrNonCanonicalKey
					}
				} else if known && key != canonical {
					return ErrNonCanonicalKey
				}
			}

			top.expectKey = false
			continue
		}

		if !top.isObject {
			if delim, ok := tok.(json.Delim); ok && delim == ']' {
				frames = frames[:len(frames)-1]
				continue
			}
		}

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if top.isObject {
					top.expectKey = true
				}
				if len(frames) >= maxNestDepth {
					return ErrInvalidJSON
				}
				frames = append(frames, frame{
					isObject:  true,
					expectKey: true,
					seen:      map[string]struct{}{},
				})
			case '[':
				if top.isObject {
					top.expectKey = true
				}
				if len(frames) >= maxNestDepth {
					return ErrInvalidJSON
				}
				frames = append(frames, frame{isObject: false})
			default:
				return ErrInvalidJSON
			}
			continue
		}

		if top.isObject {
			top.expectKey = true
		}
	}
}

// DecodeObject validates raw with ValidateObject and, when non-empty and out is non-nil,
// decodes the JSON object into out.
func DecodeObject(raw []byte, out any, opts Options) error {
	if err := ValidateObject(raw, opts); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (opts.AllowNull && bytes.Equal(trimmed, []byte("null"))) || out == nil {
		return nil
	}
	return json.Unmarshal(trimmed, out)
}
