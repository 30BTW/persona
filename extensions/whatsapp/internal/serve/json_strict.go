package serve

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxEnvelopeBytes = 4 << 20
	maxJSONNestDepth = 64
	maxRequestIDLen  = 256
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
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

func makeKnownFields(names ...string) map[string]string {
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[foldJSONKey(name)] = name
	}
	return out
}

// checkStrictJSONObject verifies that raw contains exactly one JSON object within
// maxBytes and maxJSONNestDepth, with valid UTF-8, no trailing tokens, and no
// duplicate object keys at any nesting level under Unicode simple case folding.
// Top-level keys whose folded form matches knownLower must match the canonical
// lowercase spelling exactly so uppercase or Unicode-folded keys cannot shadow
// struct fields while preserving additive unknown top-level fields.
func checkStrictJSONObject(raw []byte, maxBytes int, knownLower map[string]string) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !started || len(frames) != 0 {
				return errStrictJSON
			}
			return nil
		}
		if err != nil {
			return errStrictJSON
		}
		if !started {
			if delim, ok := tok.(json.Delim); !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: make(map[string]struct{})})
			case '[':
				if len(frames) >= maxJSONNestDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{isObj: false})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].isObj || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].isObj {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj && frames[len(frames)-1].expectKey {
			key, ok := tok.(string)
			if !ok {
				return errStrictJSON
			}
			folded := foldJSONKey(key)
			if len(frames) == 1 && knownLower != nil {
				if canon, known := knownLower[folded]; known && key != canon {
					return fmt.Errorf("%w: non-canonical field %q", errStrictJSON, key)
				}
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[folded]; dup {
				return fmt.Errorf("%w: duplicate field %q", errStrictJSON, key)
			}
			seen[folded] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

func decodeEnvelope(raw json.RawMessage, knownLower map[string]string, allowEmpty bool, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return nil
		}
		return errStrictJSON
	}
	if err := checkStrictJSONObject(trimmed, maxEnvelopeBytes, knownLower); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errStrictJSON
	}
	return nil
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func isLineBreakControl(r rune) bool {
	return r == 0x0085 || r == 0x2028 || r == 0x2029
}

func validRequestID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || len(id) > maxRequestIDLen || !utf8.ValidString(id) {
		return errors.New("actions.do requires a valid request_id")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return errors.New("actions.do request_id contains invalid characters")
		}
	}
	return nil
}

// canonicalJSONValue encodes a JSON value into deterministic compact form with
// lexicographically sorted object keys using typed nodes.
type canonField struct {
	key string
	val string
}

func actionFingerprint(name string, args json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		return name + "\x00{}", nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	canon, err := readCanonicalJSON(dec, 0)
	if err != nil {
		return "", err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errStrictJSON
	}
	return name + "\x00" + canon, nil
}

func readCanonicalJSON(dec *json.Decoder, depth int) (string, error) {
	if depth > maxJSONNestDepth {
		return "", errStrictJSON
	}
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	return encodeCanonicalToken(dec, tok, depth)
}

func encodeCanonicalToken(dec *json.Decoder, tok json.Token, depth int) (string, error) {
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			var fields []canonField
			for dec.More() {
				ktok, err := dec.Token()
				if err != nil {
					return "", err
				}
				k, ok := ktok.(string)
				if !ok {
					return "", errStrictJSON
				}
				v, err := readCanonicalJSON(dec, depth+1)
				if err != nil {
					return "", err
				}
				fields = append(fields, canonField{key: k, val: v})
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return "", errStrictJSON
			}
			sort.Slice(fields, func(i, j int) bool { return fields[i].key < fields[j].key })
			var b strings.Builder
			b.WriteByte('{')
			for i, f := range fields {
				if i > 0 {
					b.WriteByte(',')
				}
				kb, err := json.Marshal(f.key)
				if err != nil {
					return "", err
				}
				b.Write(kb)
				b.WriteByte(':')
				b.WriteString(f.val)
			}
			b.WriteByte('}')
			return b.String(), nil
		case '[':
			var items []string
			for dec.More() {
				v, err := readCanonicalJSON(dec, depth+1)
				if err != nil {
					return "", err
				}
				items = append(items, v)
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return "", errStrictJSON
			}
			return "[" + strings.Join(items, ",") + "]", nil
		default:
			return "", errStrictJSON
		}
	}
	switch v := tok.(type) {
	case nil:
		return "null", nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	case json.Number:
		return v.String(), nil
	case string:
		b, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return string(b), nil
	default:
		return "", errStrictJSON
	}
}
