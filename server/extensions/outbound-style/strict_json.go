package outboundstyle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	// Wire JSON bounds for outbound.prepare and outbound.observe RPC params.
	// OutboundPrepareParams allows up to 100k runes each for text and ask plus
	// 64 slots (id <= 128, label <= 256) and 64 annotations (code <= 64,
	// message <= 1000). Worst-case JSON UTF-16 surrogate-pair escaping expands
	// non-BMP runes to 12 bytes/rune (~3.53 MB combined plus framing), so
	// 4 MiB admits every schema-valid escaped payload while staying far below
	// the 64 MiB RPC transport scanner ceiling.
	maxPrepareParamsBytes = 4 << 20
	maxObserveParamsBytes = 64 << 10
	maxJSONDepth          = 64
	maxJSONTokens         = 1 << 16
)

type jsonStructSchema struct {
	canonicalByFold map[string]string
	arrayChildren   map[string]*jsonStructSchema
}

func newJSONStructSchema(fields []string, arrayChildren map[string]*jsonStructSchema) *jsonStructSchema {
	byFold := make(map[string]string, len(fields))
	for _, f := range fields {
		byFold[canonicalFoldKey(f)] = f
	}
	return &jsonStructSchema{
		canonicalByFold: byFold,
		arrayChildren:   arrayChildren,
	}
}

var (
	outboundSlotSchema = newJSONStructSchema([]string{
		"id", "kind", "label",
	}, nil)

	outboundAnnotationSchema = newJSONStructSchema([]string{
		"code", "severity", "message",
	}, nil)

	prepareParamsSchema = newJSONStructSchema([]string{
		"contribution",
		"surface",
		"purpose",
		"channel",
		"origin",
		"audience",
		"privacy_scope",
		"text",
		"ask",
		"lang",
		"recipient_count",
		"is_group",
		"slots",
		"annotations_in",
	}, map[string]*jsonStructSchema{
		"slots":          outboundSlotSchema,
		"annotations_in": outboundAnnotationSchema,
	})

	observeParamsSchema = newJSONStructSchema([]string{
		"contribution",
		"surface",
		"kind",
		"channel",
		"account_hash",
		"doc_ref",
		"timestamp",
	}, nil)
)

// strictOutboundMethod validates raw JSON-RPC params before Go struct
// unmarshaling: enforcing payload/depth/token bounds, valid raw UTF-8, paired
// UTF-16 surrogates, top-level JSON object shape, single JSON value with no
// trailing tokens, canonical casing for known schema keys, and Unicode
// simple-fold duplicate-key rejection on struct-decoded objects while keeping
// additive unknown fields open for rolling-upgrade compatibility.
func strictOutboundMethod[P, R any](
	maxBytes int,
	schema *jsonStructSchema,
	st *stats,
	f func(ctx context.Context, p P) (R, error),
) ext.MethodFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if f == nil {
			return nil, ext.UnknownMethod("")
		}
		if err := validateStrictOutboundJSON(raw, maxBytes, schema); err != nil {
			st.recordInvalid()
			return nil, &ext.Error{
				Code:    "invalid_params",
				Message: "outbound-style: " + err.Error(),
			}
		}
		var p P
		if err := json.Unmarshal(raw, &p); err != nil {
			st.recordInvalid()
			return nil, &ext.Error{
				Code:    "invalid_params",
				Message: "outbound-style: invalid JSON parameters",
			}
		}
		return f(ctx, p)
	}
}

func validateStrictOutboundJSON(raw []byte, maxBytes int, schema *jsonStructSchema) error {
	if len(raw) == 0 {
		return errors.New("parameters must be a JSON object")
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		return errors.New("parameters exceed maximum size")
	}
	if err := validateJSONUTF8AndSurrogates(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return errors.New("malformed JSON parameters")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("parameters must be a JSON object")
	}
	tokens := 1
	if err := validateJSONObject(dec, 1, &tokens, schema); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func validateJSONObject(dec *json.Decoder, depth int, tokens *int, schema *jsonStructSchema) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	seenExact := make(map[string]struct{}, 8)
	var seenFolded map[string]struct{}
	if schema != nil {
		seenFolded = make(map[string]struct{}, 8)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errors.New("malformed JSON object key")
		}
		if err := spendJSONToken(tokens); err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("JSON object key must be a string")
		}
		if _, dup := seenExact[key]; dup {
			return errors.New("duplicate JSON object key")
		}
		seenExact[key] = struct{}{}

		var childArraySchema *jsonStructSchema
		if schema != nil {
			folded := canonicalFoldKey(key)
			if _, dup := seenFolded[folded]; dup {
				return errors.New("duplicate JSON object key")
			}
			seenFolded[folded] = struct{}{}
			if exact, known := schema.canonicalByFold[folded]; known {
				if key != exact {
					return errors.New("non-canonical JSON parameter key casing")
				}
				if schema.arrayChildren != nil {
					childArraySchema = schema.arrayChildren[exact]
				}
			}
		}

		if err := validateJSONValue(dec, depth+1, tokens, nil, childArraySchema); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return errors.New("unterminated JSON object")
	}
	if err := spendJSONToken(tokens); err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return errors.New("malformed JSON object")
	}
	return nil
}

func validateJSONArray(dec *json.Decoder, depth int, tokens *int, elemSchema *jsonStructSchema) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	for dec.More() {
		if err := validateJSONValue(dec, depth+1, tokens, elemSchema, nil); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return errors.New("unterminated JSON array")
	}
	if err := spendJSONToken(tokens); err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != ']' {
		return errors.New("malformed JSON array")
	}
	return nil
}

func validateJSONValue(
	dec *json.Decoder,
	depth int,
	tokens *int,
	objSchema *jsonStructSchema,
	arrayElemSchema *jsonStructSchema,
) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	tok, err := dec.Token()
	if err != nil {
		return errors.New("malformed JSON value")
	}
	if err := spendJSONToken(tokens); err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateJSONObject(dec, depth, tokens, objSchema)
	case '[':
		return validateJSONArray(dec, depth, tokens, arrayElemSchema)
	default:
		return errors.New("malformed JSON delimiter")
	}
}

func spendJSONToken(tokens *int) error {
	*tokens++
	if *tokens > maxJSONTokens {
		return errors.New("JSON token count exceeds limit")
	}
	return nil
}

// canonicalFoldKey maps each rune to the minimum rune in its Unicode simple
// case-folding orbit, producing exact equivalence classes matching Go's
// encoding/json strings.EqualFold field matching.
func canonicalFoldKey(s string) string {
	var b strings.Builder
	for i, r := range s {
		folded := canonicalFoldRune(r)
		if folded == r && b.Len() == 0 {
			continue
		}
		if b.Len() == 0 {
			b.Grow(len(s))
			b.WriteString(s[:i])
		}
		b.WriteRune(folded)
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func canonicalFoldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	minR := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < minR {
			minR = f
		}
	}
	return minR
}

func validateJSONUTF8AndSurrogates(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("JSON must be valid UTF-8")
	}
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
			return errors.New("unterminated JSON escape sequence")
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		code, ok := parseHex4(raw[i+2:])
		if !ok {
			return errors.New("invalid JSON unicode escape")
		}
		switch {
		case code >= 0xD800 && code <= 0xDBFF:
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return errors.New("JSON string contains unpaired UTF-16 surrogate")
			}
			low, ok := parseHex4(raw[i+8 : i+12])
			if !ok || low < 0xDC00 || low > 0xDFFF {
				return errors.New("JSON string contains unpaired UTF-16 surrogate")
			}
			i += 11
		case code >= 0xDC00 && code <= 0xDFFF:
			return errors.New("JSON string contains unpaired UTF-16 surrogate")
		default:
			i += 5
		}
	}
	if inString {
		return errors.New("unterminated JSON string")
	}
	return nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v uint16
	for i := range 4 {
		c := b[i]
		var d uint16
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}
