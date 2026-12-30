package imessage

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var rapidStrictAllowedKeys = []string{"id", "chat", "before", "limit", "cursor", "query", "days", "keep"}

var rapidEnvelopeAllowedKeys = []string{"contribution", "source", "machine", "keep"}

type strictJSONCoverage struct {
	validObjects         int
	nestedObjects        int
	arrayValues          int
	unknownObjects       int
	emptyObjects         int
	truncated            int
	badTokens            int
	invalidUTF8          int
	trailing             int
	nonObject            int
	depthOver            int
	depthUnder           int
	sizeOver             int
	sizeUnder            int
	dupExact             int
	dupFold              int
	dupNested            int
	nullAccepted         int
	nullRejected         int
	nullMalformed        int
	nullTrailing         int
	emptyAccepted        int
	emptyRejected        int
	randomBytes          int
	escapedStrings       int
	surrogatePairs       int
	loneHighRejected     int
	loneLowRejected      int
	escapedBackslash     int
	nonSurrogateEscaped  int
	randomEscapePayloads int
}

func rapidJSONValue(rt *rapid.T, depth int) any {
	if depth >= 3 {
		return rapid.String().Draw(rt, "text")
	}
	switch rapid.IntRange(0, 5).Draw(rt, "kind") {
	case 0:
		return rapid.String().Draw(rt, "text")
	case 1:
		return rapid.IntRange(-1000000, 1000000).Draw(rt, "number")
	case 2:
		return rapid.Bool().Draw(rt, "bool")
	case 3:
		return nil
	case 4:
		obj := map[string]any{}
		n := rapid.IntRange(0, 4).Draw(rt, "object-size")
		for i := 0; i < n; i++ {
			obj[fmt.Sprintf("k%d", i)] = rapidJSONValue(rt, depth+1)
		}
		return obj
	default:
		arr := []any{}
		n := rapid.IntRange(0, 4).Draw(rt, "array-size")
		for i := 0; i < n; i++ {
			arr = append(arr, rapidJSONValue(rt, depth+1))
		}
		return arr
	}
}

func assertCoverage(t *testing.T, cov strictJSONCoverage, want map[string]int) {
	t.Helper()
	for name, min := range want {
		got := 0
		switch name {
		case "validObjects":
			got = cov.validObjects
		case "nestedObjects":
			got = cov.nestedObjects
		case "arrayValues":
			got = cov.arrayValues
		case "unknownObjects":
			got = cov.unknownObjects
		case "emptyObjects":
			got = cov.emptyObjects
		case "truncated":
			got = cov.truncated
		case "badTokens":
			got = cov.badTokens
		case "invalidUTF8":
			got = cov.invalidUTF8
		case "trailing":
			got = cov.trailing
		case "nonObject":
			got = cov.nonObject
		case "depthOver":
			got = cov.depthOver
		case "depthUnder":
			got = cov.depthUnder
		case "sizeOver":
			got = cov.sizeOver
		case "sizeUnder":
			got = cov.sizeUnder
		case "dupExact":
			got = cov.dupExact
		case "dupFold":
			got = cov.dupFold
		case "dupNested":
			got = cov.dupNested
		case "nullAccepted":
			got = cov.nullAccepted
		case "nullRejected":
			got = cov.nullRejected
		case "nullMalformed":
			got = cov.nullMalformed
		case "nullTrailing":
			got = cov.nullTrailing
		case "emptyAccepted":
			got = cov.emptyAccepted
		case "emptyRejected":
			got = cov.emptyRejected
		case "randomBytes":
			got = cov.randomBytes
		case "escapedStrings":
			got = cov.escapedStrings
		case "surrogatePairs":
			got = cov.surrogatePairs
		case "loneHighRejected":
			got = cov.loneHighRejected
		case "loneLowRejected":
			got = cov.loneLowRejected
		case "escapedBackslash":
			got = cov.escapedBackslash
		case "nonSurrogateEscaped":
			got = cov.nonSurrogateEscaped
		case "randomEscapePayloads":
			got = cov.randomEscapePayloads
		default:
			t.Fatalf("unknown coverage field %q", name)
		}
		if got < min {
			t.Fatalf("anti-vacuity: %s = %d, want >= %d (coverage=%+v)", name, got, min, cov)
		}
	}
}

// rapidMultiSeed runs prop under several independent rapid seeds (when -rapid.seed is unset each rapid.Check
// derives a fresh seed), so the properties do not depend on one PRNG stream.
func rapidMultiSeed(t *testing.T, prop func(*rapid.T)) {
	t.Helper()
	for i := range 3 {
		t.Run(fmt.Sprintf("seed-%d", i), func(t *testing.T) {
			rapid.Check(t, prop)
		})
	}
}

// TestStrictJSONRapidValidObjects generates schema-conformant objects with random scalar, nested and array
// values, and asserts validation accepts them and decoding matches encoding/json.
func TestStrictJSONRapidValidObjects(t *testing.T) {
	var cov strictJSONCoverage
	opts := strictOptions{AllowEmpty: true, AllowedTopLevel: rapidStrictAllowedKeys}
	envelope := strictOptions{AllowEmpty: true, AllowUnknown: true, AllowedTopLevel: rapidEnvelopeAllowedKeys}

	rapidMultiSeed(t, func(rt *rapid.T) {
		// A flat object using a random subset of canonical keys.
		flat := map[string]any{}
		for _, key := range rapidStrictAllowedKeys {
			if rapid.Bool().Draw(rt, "include") {
				flat[key] = rapidJSONValue(rt, 0)
			}
		}
		if len(flat) == 0 {
			flat["id"] = rapid.String().Draw(rt, "id")
		}
		raw, err := json.Marshal(flat)
		if err != nil {
			rt.Fatalf("marshal flat: %v", err)
		}
		var got map[string]any
		if err := strictDecodeObject(raw, &got, opts); err != nil {
			rt.Fatalf("valid flat object rejected: %v (%s)", err, raw)
		}
		var want map[string]any
		if err := json.Unmarshal(raw, &want); err != nil {
			rt.Fatalf("reference unmarshal: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("decoded %#v != reference %#v", got, want)
		}
		cov.validObjects++

		// A nested object value with unique nested keys.
		nested := map[string]any{"chat": map[string]any{"a": rapidJSONValue(rt, 1)}}
		if b, err := json.Marshal(nested); err != nil {
			rt.Fatal(err)
		} else if err := strictValidateObject(b, opts); err != nil {
			rt.Fatalf("nested object rejected: %v (%s)", err, b)
		}
		cov.nestedObjects++

		// An array value.
		array := map[string]any{"before": []any{rapidJSONValue(rt, 1), rapidJSONValue(rt, 1)}}
		if b, err := json.Marshal(array); err != nil {
			rt.Fatal(err)
		} else if err := strictValidateObject(b, opts); err != nil {
			rt.Fatalf("array object rejected: %v (%s)", err, b)
		}
		cov.arrayValues++

		// Additive envelope with an unknown top-level key that does not fold-collide with known keys.
		additive := map[string]any{
			"contribution": "imessage",
			"machine":      rapid.String().Draw(rt, "machine"),
			"z" + rapid.StringMatching("[a-z]{1,6}").Draw(rt, "unknown"): rapidJSONValue(rt, 1),
		}
		if b, err := json.Marshal(additive); err != nil {
			rt.Fatal(err)
		} else if err := strictValidateObject(b, envelope); err != nil {
			rt.Fatalf("additive envelope rejected: %v (%s)", err, b)
		}
		cov.unknownObjects++

		if err := strictValidateObject([]byte(`{}`), opts); err != nil {
			rt.Fatalf("empty object rejected: %v", err)
		}
		cov.emptyObjects++
	})

	assertCoverage(t, cov, map[string]int{
		"validObjects": 10, "nestedObjects": 10, "arrayValues": 10,
		"unknownObjects": 10, "emptyObjects": 10,
	})
}

// TestStrictJSONRapidMalformedInputs feeds truncated objects, invalid tokens, non-objects, trailing tokens and
// random bytes, asserting each class is rejected with a sentinel error and no panic.
func TestStrictJSONRapidMalformedInputs(t *testing.T) {
	var cov strictJSONCoverage
	opts := strictOptions{AllowEmpty: true, AllowedTopLevel: rapidStrictAllowedKeys}

	badTokens := []string{"nul", "tru", "fals", "01", "1.2.3", `"unterminated`, "[}", `{"chat":{}`, `,`, `:`}
	trailingValues := []string{"1", `"x"`, "true", "null", "[]", "{}"}
	nonObjects := []string{"[1,2]", `"hello"`, "123", "true", "false"}

	rapidMultiSeed(t, func(rt *rapid.T) {
		// Truncated valid object: any non-empty prefix before the final brace is malformed.
		base, _ := json.Marshal(map[string]any{"chat": rapid.String().Draw(rt, "chat")})
		cut := rapid.IntRange(1, len(base)-1).Draw(rt, "cut")
		if err := strictValidateObject(base[:cut], opts); !errors.Is(err, strictErrInvalidJSON) {
			rt.Fatalf("truncated %q = %v, want invalid JSON", base[:cut], err)
		}
		cov.truncated++

		token := badTokens[rapid.IntRange(0, len(badTokens)-1).Draw(rt, "token")]
		malformed := `{"chat":` + token + `}`
		if err := strictValidateObject([]byte(malformed), opts); !errors.Is(err, strictErrInvalidJSON) {
			rt.Fatalf("bad token %q = %v, want invalid JSON", malformed, err)
		}
		cov.badTokens++

		// Invalid UTF-8 byte inside a string value.
		raw := []byte(`{"chat":"`)
		raw = append(raw, rapid.SliceOfN(rapid.Byte(), 1, 8).Draw(rt, "bytes")...)
		raw = append(raw, 0xff, 0xfe)
		raw = append(raw, []byte(`"}`)...)
		if err := strictValidateObject(raw, opts); !errors.Is(err, strictErrInvalidJSON) {
			rt.Fatalf("invalid utf8 %q = %v, want invalid JSON", raw, err)
		}
		cov.invalidUTF8++

		// A complete extra value after the object is a trailing token.
		suffix := trailingValues[rapid.IntRange(0, len(trailingValues)-1).Draw(rt, "suffix")]
		trailing := append([]byte(`{"chat":"x"}`), suffix...)
		if err := strictValidateObject(trailing, opts); !errors.Is(err, strictErrTrailingToken) {
			rt.Fatalf("trailing %q = %v, want trailing token", trailing, err)
		}
		cov.trailing++

		// Top-level values other than an object are rejected (null is not allowed here).
		for _, raw := range nonObjects {
			if err := strictValidateObject([]byte(raw), opts); !errors.Is(err, strictErrNotObject) {
				rt.Fatalf("non-object %q = %v, want not object", raw, err)
			}
		}
		cov.nonObject++

		// Random bytes must never panic and may only produce one of the declared sentinels (or nil).
		rb := rapid.SliceOfN(rapid.Byte(), 0, 64).Draw(rt, "random-bytes")
		err := strictValidateObject(rb, strictOptions{
			AllowEmpty:      rapid.Bool().Draw(rt, "allow-empty"),
			AllowNull:       rapid.Bool().Draw(rt, "allow-null"),
			AllowUnknown:    true,
			AllowedTopLevel: rapidEnvelopeAllowedKeys,
		})
		if err != nil {
			switch {
			case errors.Is(err, strictErrInvalidJSON), errors.Is(err, strictErrNotObject),
				errors.Is(err, strictErrTooLarge), errors.Is(err, strictErrDuplicateKey),
				errors.Is(err, strictErrUnknownField), errors.Is(err, strictErrNonCanonicalKey),
				errors.Is(err, strictErrTrailingToken):
			default:
				rt.Fatalf("random bytes %q returned undeclared error %v", rb, err)
			}
		}
		cov.randomBytes++
	})

	assertCoverage(t, cov, map[string]int{
		"truncated": 10, "badTokens": 10, "invalidUTF8": 10, "trailing": 10,
		"nonObject": 10, "randomBytes": 10,
	})
}

// TestStrictJSONRapidDuplicateKeys generates exact, ASCII-case and Unicode simple-fold collisions at root and
// nested levels; every variant must be rejected as a duplicate key.
func TestStrictJSONRapidDuplicateKeys(t *testing.T) {
	var cov strictJSONCoverage
	envelope := strictOptions{AllowEmpty: true, AllowUnknown: true, AllowedTopLevel: rapidEnvelopeAllowedKeys}
	foldPairs := [][2]string{
		{"keep", string(rune(0x212A)) + "eep"},     // Kelvin sign K
		{"source", string(rune(0x017F)) + "ource"}, // Latin long s
		{"source", "SOURCE"},
		{"machine", "MACHINE"},
		{"contribution", "Contribution"},
	}

	rapidMultiSeed(t, func(rt *rapid.T) {
		value := rapidJSONValue(rt, 1)
		valueJSON, err := json.Marshal(value)
		if err != nil {
			rt.Fatal(err)
		}

		key := rapidEnvelopeAllowedKeys[rapid.IntRange(0, len(rapidEnvelopeAllowedKeys)-1).Draw(rt, "key")]
		exact := fmt.Sprintf(`{%q:%s,%q:%s}`, key, valueJSON, key, valueJSON)
		if err := strictValidateObject([]byte(exact), envelope); !errors.Is(err, strictErrDuplicateKey) {
			rt.Fatalf("exact duplicate %s = %v, want duplicate key", exact, err)
		}
		cov.dupExact++

		pair := foldPairs[rapid.IntRange(0, len(foldPairs)-1).Draw(rt, "fold-pair")]
		collision := fmt.Sprintf(`{%q:%s,%q:%s}`, pair[0], valueJSON, pair[1], valueJSON)
		if err := strictValidateObject([]byte(collision), envelope); !errors.Is(err, strictErrDuplicateKey) {
			rt.Fatalf("fold collision %s = %v, want duplicate key", collision, err)
		}
		cov.dupFold++

		nested := fmt.Sprintf(`{"contribution":"imessage","extra":{"a":%s,"A":%s}}`, valueJSON, valueJSON)
		if err := strictValidateObject([]byte(nested), envelope); !errors.Is(err, strictErrDuplicateKey) {
			rt.Fatalf("nested duplicate %s = %v, want duplicate key", nested, err)
		}
		cov.dupNested++
	})

	assertCoverage(t, cov, map[string]int{"dupExact": 10, "dupFold": 10, "dupNested": 10})
}

// TestStrictJSONRapidDepthAndSize checks the nesting and byte limits at random distances around their bounds.
func TestStrictJSONRapidDepthAndSize(t *testing.T) {
	var cov strictJSONCoverage
	envelope := strictOptions{AllowUnknown: true, AllowedTopLevel: rapidEnvelopeAllowedKeys}

	rapidMultiSeed(t, func(rt *rapid.T) {
		// Randomized depth on both sides of the fixed limit in every iteration.
		underDepth := rapid.IntRange(1, maxNestDepth).Draw(rt, "depth-under")
		overDepth := maxNestDepth + rapid.IntRange(1, 6).Draw(rt, "depth-over")
		for _, depth := range []int{underDepth, overDepth} {
			payload := strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth)
			err := strictValidateObject([]byte(payload), envelope)
			if depth > maxNestDepth {
				if !errors.Is(err, strictErrInvalidJSON) {
					rt.Fatalf("depth %d (%d nested levels) = %v, want invalid JSON", depth, depth, err)
				}
				cov.depthOver++
			} else {
				if err != nil {
					rt.Fatalf("depth %d within limit rejected: %v", depth, err)
				}
				cov.depthUnder++
			}
		}

		padding := strings.Repeat("a", rapid.IntRange(0, 200).Draw(rt, "padding"))
		raw := `{"chat":"` + padding + `"}`
		// One limit below the payload and one at/above it.
		tooSmallLimit := len(raw) - rapid.IntRange(1, 20).Draw(rt, "limit-small")
		if tooSmallLimit < 1 {
			tooSmallLimit = 1
		}
		enoughLimit := len(raw) + rapid.IntRange(0, 20).Draw(rt, "limit-enough")
		for _, maxBytes := range []int{tooSmallLimit, enoughLimit} {
			err := strictValidateObject([]byte(raw), strictOptions{
				MaxBytes: maxBytes, AllowedTopLevel: []string{"chat"},
			})
			if maxBytes < len(raw) {
				if !errors.Is(err, strictErrTooLarge) {
					rt.Fatalf("len %d > max %d = %v, want too large", len(raw), maxBytes, err)
				}
				cov.sizeOver++
			} else {
				if err != nil {
					rt.Fatalf("len %d <= max %d rejected: %v", len(raw), maxBytes, err)
				}
				cov.sizeUnder++
			}
		}
	})

	assertCoverage(t, cov, map[string]int{
		"depthOver": 5, "depthUnder": 5, "sizeOver": 5, "sizeUnder": 5,
	})
}

// TestStrictJSONRapidNullAndEmptyVariants exercises AllowNull/AllowEmpty acceptance, casing, trailing tokens
// and non-mutation of the destination struct.
func TestStrictJSONRapidNullAndEmptyVariants(t *testing.T) {
	var cov strictJSONCoverage
	wsChars := []string{" ", "\t", "\n", "\r\n"}
	nullCasings := []string{"NULL", "Null", "nuLL", "nul", "nullx"}
	trailingValues := []string{"1", `"x"`, "{}", "[]", "true"}

	rapidMultiSeed(t, func(rt *rapid.T) {
		ws := wsChars[rapid.IntRange(0, len(wsChars)-1).Draw(rt, "ws")]
		nullRaw := ws + "null" + ws
		nullOpts := strictOptions{AllowEmpty: true, AllowNull: true, AllowUnknown: true}
		var zero struct {
			ID string `json:"id"`
		}
		if err := strictDecodeObject([]byte(nullRaw), &zero, nullOpts); err != nil {
			rt.Fatalf("allowed null rejected: %v (%q)", err, nullRaw)
		}
		if zero.ID != "" {
			rt.Fatalf("null mutated destination: %+v", zero)
		}
		cov.nullAccepted++

		noNull := strictOptions{AllowEmpty: true, AllowNull: false, AllowUnknown: true}
		if err := strictValidateObject([]byte(nullRaw), noNull); !errors.Is(err, strictErrNotObject) {
			rt.Fatalf("null without AllowNull = %v, want not object", err)
		}
		cov.nullRejected++

		casing := nullCasings[rapid.IntRange(0, len(nullCasings)-1).Draw(rt, "casing")]
		if err := strictValidateObject([]byte(casing), nullOpts); !errors.Is(err, strictErrInvalidJSON) {
			rt.Fatalf("cased null %q = %v, want invalid JSON", casing, err)
		}
		cov.nullMalformed++

		suffix := trailingValues[rapid.IntRange(0, len(trailingValues)-1).Draw(rt, "suffix")]
		if err := strictValidateObject([]byte("null "+suffix), nullOpts); !errors.Is(err, strictErrTrailingToken) {
			rt.Fatalf("null trailing %q = %v, want trailing token", suffix, err)
		}
		cov.nullTrailing++

		emptyRaw := strings.Repeat(ws, rapid.IntRange(0, 4).Draw(rt, "empty-ws"))
		if err := strictValidateObject([]byte(emptyRaw), strictOptions{AllowEmpty: true}); err != nil {
			rt.Fatalf("empty with AllowEmpty rejected: %v", err)
		}
		cov.emptyAccepted++
		if err := strictValidateObject([]byte(emptyRaw), strictOptions{AllowEmpty: false}); !errors.Is(err, strictErrNotObject) {
			rt.Fatalf("empty without AllowEmpty = %v, want not object", err)
		}
		cov.emptyRejected++
	})

	assertCoverage(t, cov, map[string]int{
		"nullAccepted": 10, "nullRejected": 10, "nullMalformed": 10,
		"nullTrailing": 10, "emptyAccepted": 10, "emptyRejected": 10,
	})
}

// TestStrictJSONRapidUnicodeEscapes checks that valid \uXXXX and surrogate-pair escapes are accepted and decoded
// correctly, while every unpaired surrogate escape (high or low, key or value, nested) is rejected.
func TestStrictJSONRapidUnicodeEscapes(t *testing.T) {
	var cov strictJSONCoverage
	backslash := string(rune(0x5C))
	uEscape := func(r rune) string { return fmt.Sprintf(backslash+"u%04x", r) }
	pairEscape := func(r rune) string {
		v := r - 0x10000
		return uEscape(0xD800+(v>>10)) + uEscape(0xDC00+(v&0x3FF))
	}
	alphabet := []rune{'a', 'Z', '0', '_', rune(0x4E2D), rune(0xE9), rune(0x1F600), rune(0x20000)}
	opts := strictOptions{AllowEmpty: true, AllowedTopLevel: []string{"chat", "query"}}

	rapidMultiSeed(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "length")
		var rawJSON, want strings.Builder
		for i := 0; i < n; i++ {
			r := alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, "rune")]
			mode := rapid.IntRange(0, 2).Draw(rt, "mode")
			switch {
			case r > 0xFFFF && mode != 0:
				rawJSON.WriteString(pairEscape(r))
				cov.surrogatePairs++
			case r <= 0xFFFF && mode == 1:
				rawJSON.WriteString(uEscape(r))
				cov.nonSurrogateEscaped++
			default:
				rawJSON.WriteString(string(r))
			}
			want.WriteRune(r)
		}
		raw := `{"chat":"` + rawJSON.String() + `"}`
		var dst struct {
			Chat string `json:"chat"`
		}
		if err := strictDecodeObject([]byte(raw), &dst, opts); err != nil {
			rt.Fatalf("valid escaped string rejected: %v (%s)", err, raw)
		}
		if dst.Chat != want.String() {
			rt.Fatalf("decoded %q, want %q (%s)", dst.Chat, want.String(), raw)
		}
		cov.escapedStrings++

		// A lone high or low surrogate escape is rejected wherever it appears.
		high := uEscape(0xD800 + rune(rapid.IntRange(0, 0x3FF).Draw(rt, "high")))
		low := uEscape(0xDC00 + rune(rapid.IntRange(0, 0x3FF).Draw(rt, "low")))
		for _, raw := range []string{
			`{"chat":"a` + high + `b"}`,
			`{"chat":["` + high + `"]}`,
			`{"` + high + `":1}`,
			`{"chat":"` + high + high + `"}`,
		} {
			if err := strictValidateObject([]byte(raw), opts); !errors.Is(err, strictErrInvalidJSON) {
				rt.Fatalf("unpaired high surrogate %s = %v, want invalid JSON", raw, err)
			}
			cov.loneHighRejected++
		}
		for _, raw := range []string{
			`{"chat":"a` + low + `b"}`,
			`{"chat":["` + low + `"]}`,
			`{"` + low + `":1}`,
			`{"chat":"` + low + high + `"}`,
		} {
			if err := strictValidateObject([]byte(raw), opts); !errors.Is(err, strictErrInvalidJSON) {
				rt.Fatalf("unpaired low surrogate %s = %v, want invalid JSON", raw, err)
			}
			cov.loneLowRejected++
		}

		// An escaped backslash followed by "uD800" is literal text, not an escape.
		escaped := `{"chat":"` + backslash + backslash + `uD800"}`
		var lit struct {
			Chat string `json:"chat"`
		}
		if err := strictDecodeObject([]byte(escaped), &lit, opts); err != nil {
			rt.Fatalf("escaped backslash string rejected: %v (%s)", err, escaped)
		}
		if lit.Chat != backslash+"uD800" {
			rt.Fatalf("escaped backslash decoded %q, want %q", lit.Chat, backslash+"uD800")
		}
		cov.escapedBackslash++

		// Random payloads mixing valid and lone escapes never panic and only return declared sentinels.
		var b strings.Builder
		b.WriteString(`{"chat":"`)
		for i := 0; i < rapid.IntRange(0, 6).Draw(rt, "escapes"); i++ {
			switch rapid.IntRange(0, 4).Draw(rt, "escape-kind") {
			case 0:
				b.WriteString(uEscape(rune(rapid.IntRange(0, 0xFFFF).Draw(rt, "code-unit"))))
			case 1:
				b.WriteString(uEscape(rune(rapid.IntRange(0xD800, 0xDFFF).Draw(rt, "surrogate"))))
			case 2:
				b.WriteString(backslash + backslash)
			case 3:
				b.WriteString(backslash + `"`)
			default:
				b.WriteString("x")
			}
		}
		b.WriteString(`"}`)
		payload := []byte(b.String())
		err := strictValidateObject(payload, opts)
		if err != nil && !errors.Is(err, strictErrInvalidJSON) && !errors.Is(err, strictErrDuplicateKey) {
			rt.Fatalf("random escape payload %s returned undeclared error %v", payload, err)
		}
		cov.randomEscapePayloads++
	})

	assertCoverage(t, cov, map[string]int{
		"escapedStrings": 10, "surrogatePairs": 5, "loneHighRejected": 20,
		"loneLowRejected": 20, "escapedBackslash": 10, "nonSurrogateEscaped": 5,
		"randomEscapePayloads": 10,
	})
}
