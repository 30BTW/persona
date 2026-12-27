package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

const (
	maxRPCParamBytes = 256 << 10
	maxToolArgBytes  = 64 << 10
	maxJSONNestDepth = 64
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// checkStrictJSON verifies that raw holds exactly one JSON value within maxBytes and maxJSONNestDepth,
// with no trailing tokens and no duplicate object keys at any nesting level. When caseInsensitive is true,
// object keys are normalized to lowercase to prevent Go encoding/json case-insensitive struct field shadowing.
func checkStrictJSON(raw []byte, maxBytes int, caseInsensitive bool) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) {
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
		if started && len(frames) == 0 {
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
			if caseInsensitive {
				key = strings.ToLower(key)
			}
			seen := frames[len(frames)-1].seen
			if _, dup := seen[key]; dup {
				return errStrictJSON
			}
			seen[key] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}

		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// decodeStrictEnvelope enforces bounded size, single JSON value, and unique object keys while
// preserving unknown-field tolerance for forward-compatible Hub RPC envelopes.
func decodeStrictEnvelope(raw []byte, out any, maxBytes int) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := checkStrictJSON(trimmed, maxBytes, false); err != nil {
		return err
	}
	return json.Unmarshal(trimmed, out)
}

// decodeStrictObject decodes a single bounded JSON object with unique case-insensitive keys and
// rejects unknown fields. When allowEmpty is true, empty or null payloads decode into the zero value.
func decodeStrictObject(raw []byte, out any, maxBytes int, allowEmpty bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowEmpty {
			return nil
		}
		return errStrictJSON
	}
	if trimmed[0] != '{' {
		return errStrictJSON
	}
	if err := checkStrictJSON(trimmed, maxBytes, true); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

// canonicalJSONBytes produces a deterministic compact JSON encoding with sorted object keys
// and preserved numeric literals so equivalent JSON payloads produce the same confirmation pin key.
func canonicalJSONBytes(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := writeCanonicalValue(dec, &buf, 0); err != nil {
		return trimmed
	}
	if _, err := dec.Token(); err != io.EOF {
		return trimmed
	}
	return buf.Bytes()
}

type canonicalField struct {
	key string
	val []byte
}

func writeCanonicalValue(dec *json.Decoder, buf *bytes.Buffer, depth int) error {
	if depth > maxJSONNestDepth {
		return errStrictJSON
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return writeCanonicalToken(tok, dec, buf, depth)
}

func writeCanonicalToken(tok json.Token, dec *json.Decoder, buf *bytes.Buffer, depth int) error {
	delim, ok := tok.(json.Delim)
	if !ok {
		switch v := tok.(type) {
		case json.Number:
			buf.WriteString(v.String())
			return nil
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			buf.Write(b)
			return nil
		}
	}
	switch delim {
	case '{':
		var fields []canonicalField
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kTok.(string)
			if !ok {
				return errStrictJSON
			}
			var vbuf bytes.Buffer
			if err := writeCanonicalValue(dec, &vbuf, depth+1); err != nil {
				return err
			}
			fields = append(fields, canonicalField{key: key, val: vbuf.Bytes()})
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim('}') {
			return errStrictJSON
		}
		slices.SortFunc(fields, func(a, b canonicalField) int {
			return strings.Compare(a.key, b.key)
		})
		buf.WriteByte('{')
		for i, f := range fields {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(f.key)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.Write(f.val)
		}
		buf.WriteByte('}')
		return nil
	case '[':
		buf.WriteByte('[')
		first := true
		for dec.More() {
			if !first {
				buf.WriteByte(',')
			}
			first = false
			if err := writeCanonicalValue(dec, buf, depth+1); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim(']') {
			return errStrictJSON
		}
		buf.WriteByte(']')
		return nil
	default:
		return errStrictJSON
	}
}
