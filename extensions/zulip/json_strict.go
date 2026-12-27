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

const (
	maxArgsBytes           = 256 << 10
	maxConnectorParamBytes = maxArgsBytes + 16<<10
	maxJSONNestDepth       = 64
	maxResponseBytes       = 4 << 20
)

var errStrictJSON = errors.New("invalid JSON")

type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// canonicalKey returns the smallest rune in the Unicode SimpleFold orbit. Go's
// encoding/json matches object keys case-insensitively, so folded spellings can
// otherwise shadow one another while the decoder keeps only the last value.
func canonicalKey(key string) string {
	var b strings.Builder
	for _, r := range key {
		smallest := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < smallest {
				smallest = f
			}
		}
		b.WriteRune(smallest)
	}
	return b.String()
}

// validateSingleObject verifies one JSON object, no trailing value, bounded
// depth, and no duplicate keys at any nesting level.
func validateSingleObject(raw []byte, maxBytes int) error {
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
			delim, ok := tok.(json.Delim)
			if !ok || delim != '{' {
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
			folded := canonicalKey(key)
			seen := frames[len(frames)-1].seen
			if _, dup := seen[folded]; dup {
				return errStrictJSON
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

// validateTopLevelKeys checks only the root object. When exact is true, every
// root key must be one of allowed; otherwise unknown additive hub fields are
// tolerated while known keys must use their exact spelling. Nested business
// objects are never checked against this allowlist.
func validateTopLevelKeys(raw []byte, exact bool, allowed ...string) error {
	exactSet := make(map[string]struct{}, len(allowed))
	folded := make(map[string]string, len(allowed))
	for _, key := range allowed {
		exactSet[key] = struct{}{}
		folded[canonicalKey(key)] = key
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errStrictJSON
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errStrictJSON
		}
		key, ok := keyTok.(string)
		if !ok {
			return errStrictJSON
		}
		if exact {
			if _, ok := exactSet[key]; !ok {
				return errStrictJSON
			}
		} else if canonical, known := folded[canonicalKey(key)]; known && key != canonical {
			return errStrictJSON
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
	return nil
}

func strictObjectBytes(raw json.RawMessage, maxBytes int) ([]byte, error) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		data = []byte(`{}`)
	}
	if err := validateSingleObject(data, maxBytes); err != nil {
		return nil, err
	}
	return data, nil
}

func decodeStrictObject(raw json.RawMessage, maxBytes int, out any, exact bool, allowed ...string) error {
	data, err := strictObjectBytes(raw, maxBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, exact, allowed...); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if exact {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

func decodeConnectorObject(raw json.RawMessage, out any) error {
	data, err := strictObjectBytes(raw, maxConnectorParamBytes)
	if err != nil {
		return err
	}
	if err := validateTopLevelKeys(data, false, "contribution", "name", "args"); err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func validateAPIReceipt(data []byte, required ...string) error {
	if err := validateSingleObject(data, maxResponseBytes); err != nil {
		return errors.New("Zulip returned an invalid JSON response")
	}
	if err := validateTopLevelKeys(data, false, append([]string{"result"}, required...)...); err != nil {
		return errors.New("Zulip returned an invalid response field")
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(data, &head); err != nil {
		return errors.New("Zulip returned an invalid JSON response")
	}
	resultRaw, ok := head["result"]
	if !ok {
		return errors.New("Zulip response is missing the result field")
	}
	var result string
	if err := json.Unmarshal(resultRaw, &result); err != nil || result != "success" {
		return errors.New("Zulip returned an unsuccessful or invalid JSON response")
	}
	for _, key := range required {
		raw, ok := head[key]
		if !ok {
			return errors.New("Zulip response is missing the required list field")
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' {
			return errors.New("Zulip response has an invalid list field")
		}
	}
	return nil
}
