package deepseekspeech

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxSpeakBodyBytes = 64 << 10
	maxParamsBytes    = 1 << 20
	maxConfigBytes    = 256 << 10
	maxFrameBytes     = 1 << 20
	maxJSONDepth      = 64
)

var errStrictJSON = errors.New("invalid JSON object")

type jsonFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
}

// foldJSONKey maps a key to the smallest rune in its unicode.SimpleFold orbit.
// The scan is rune based so byte offsets from a folded copy cannot shift when
// a rune's lowercase form changes UTF-8 byte length.
func foldJSONKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range key {
		minRune := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < minRune {
				minRune = next
			}
		}
		b.WriteRune(minRune)
	}
	return b.String()
}

// checkStrictObject validates one bounded JSON value that must be a single
// object: valid UTF-8, depth limit, no trailing token and no duplicate keys,
// including keys that collide across Unicode fold orbits.
func checkStrictObject(raw []byte, maxBytes int) error {
	if len(raw) == 0 || (maxBytes > 0 && len(raw) > maxBytes) || !utf8.Valid(raw) {
		return errStrictJSON
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var frames []jsonFrame
	started := false
	for {
		token, err := dec.Token()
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
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return errStrictJSON
			}
		} else if len(frames) == 0 {
			return errStrictJSON
		}
		started = true

		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{object: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				frames = append(frames, jsonFrame{})
			case '}':
				if len(frames) == 0 || !frames[len(frames)-1].object || !frames[len(frames)-1].expectKey {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			case ']':
				if len(frames) == 0 || frames[len(frames)-1].object {
					return errStrictJSON
				}
				frames = frames[:len(frames)-1]
				if len(frames) > 0 && frames[len(frames)-1].object {
					frames[len(frames)-1].expectKey = true
				}
			}
			continue
		}

		top := len(frames) - 1
		if top >= 0 && frames[top].object && frames[top].expectKey {
			key, ok := token.(string)
			if !ok {
				return errStrictJSON
			}
			folded := foldJSONKey(key)
			if _, duplicate := frames[top].seen[folded]; duplicate {
				return errStrictJSON
			}
			frames[top].seen[folded] = struct{}{}
			frames[top].expectKey = false
			continue
		}

		if top >= 0 && frames[top].object {
			frames[top].expectKey = true
		}
	}
}

// exactJSONNames returns the canonical JSON names of a struct's top-level
// fields.
func exactJSONNames(out any) map[string]struct{} {
	t := reflect.TypeOf(out)
	if t == nil || t.Kind() != reflect.Ptr || t.Elem().Kind() != reflect.Struct {
		return nil
	}
	names := map[string]struct{}{}
	st := t.Elem()
	for i := 0; i < st.NumField(); i++ {
		field := st.Field(i)
		name := field.Name
		if tag := field.Tag.Get("json"); tag != "" {
			name = strings.Split(tag, ",")[0]
			if name == "-" {
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		names[name] = struct{}{}
	}
	return names
}

// checkKnownSpelling rejects case/fold variants of known top-level keys while
// allowing additive keys from a newer hub.
func checkKnownSpelling(raw []byte, known map[string]struct{}) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil {
		return errStrictJSON
	}
	delim, ok := first.(json.Delim)
	if !ok || delim != '{' {
		return errStrictJSON
	}
	for {
		token, err := dec.Token()
		if err == io.EOF {
			return errStrictJSON
		}
		if err != nil {
			return errStrictJSON
		}
		if d, ok := token.(json.Delim); ok && d == '}' {
			return nil
		}
		key, ok := token.(string)
		if !ok {
			return errStrictJSON
		}
		for name := range known {
			if strings.EqualFold(key, name) && key != name {
				return errStrictJSON
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return errStrictJSON
		}
	}
}

// decodeSpeakRequest enforces this endpoint's exact three-key schema. The
// optional lang matches wire.SpeechSpeakParams; the provider ignores it, but
// its JSON type is still validated.
func decodeSpeakRequest(raw []byte) (speakRequest, error) {
	var req speakRequest
	if err := checkStrictObject(raw, maxSpeakBodyBytes); err != nil {
		return req, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return req, errStrictJSON
	}
	allowed := map[string]struct{}{"text": {}, "voice": {}, "lang": {}}
	for key := range keys {
		if _, ok := allowed[key]; !ok {
			return req, errStrictJSON
		}
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, err
	}
	return req, nil
}

// decodeSettingsParams strictly validates the settings.check envelope while
// allowing additive envelope fields.
func decodeSettingsParams(raw []byte) (wire.SettingsCheckParams, error) {
	var params wire.SettingsCheckParams
	if err := checkStrictObject(raw, maxParamsBytes); err != nil {
		return params, err
	}
	if err := checkKnownSpelling(raw, exactJSONNames(&params)); err != nil {
		return params, err
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, err
	}
	return params, nil
}

// decodeSettingsConfig validates the saved-form config. The schema carries
// fields this package does not consume (chat model/URL/headers/extra), so unknown
// keys are additive; known keys must use their exact spelling.
func decodeSettingsConfig(raw json.RawMessage) (settingsForm, error) {
	var form settingsForm
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return form, nil
	}
	if err := checkStrictObject(trimmed, maxConfigBytes); err != nil {
		return form, err
	}
	if err := checkKnownSpelling(trimmed, map[string]struct{}{"voice": {}, "advanced": {}}); err != nil {
		return form, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return form, errStrictJSON
	}
	if advanced, ok := top["advanced"]; ok {
		adv := bytes.TrimSpace(advanced)
		if len(adv) > 0 && !bytes.Equal(adv, []byte("null")) {
			if err := checkStrictObject(adv, maxConfigBytes); err != nil {
				return form, err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(adv, &fields); err != nil {
				return form, errStrictJSON
			}
			for key := range fields {
				for _, name := range []string{"vad_silence_ms", "live_window_s"} {
					if strings.EqualFold(key, name) && key != name {
						return form, errStrictJSON
					}
				}
			}
		}
	}
	if err := json.Unmarshal(trimmed, &form); err != nil {
		return form, err
	}
	return form, nil
}

// validateFrameJSON validates one WebSocket control frame: a single bounded
// object with no duplicate keys and exact spelling for known wire fields, while
// allowing additive fields.
func validateFrameJSON(raw []byte) error {
	if err := checkStrictObject(raw, maxFrameBytes); err != nil {
		return err
	}
	return checkKnownSpelling(raw, exactJSONNames(&wire.TranscriptionFrame{}))
}
