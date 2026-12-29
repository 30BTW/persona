package volc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds of every inbound JSON document. The hub fills settings with defaults,
// and the manager sends one frame per message, so these are generous upper
// bounds that still keep a malformed peer from allocating without limit.
const (
	maxConfigBytes    = 1 << 20
	maxFrameBytes     = 1 << 20
	maxSpeakBodyBytes = 64 << 10
	maxJSONDepth      = 64

	maxSecretRunes   = 4096
	maxAppIDRunes    = 64
	maxVoiceRunes    = 128
	maxModelRunes    = 128
	maxLanguageRunes = 32
)

var (
	errStrictJSON   = errors.New("invalid JSON object")
	errInvalidForm  = errors.New("invalid extension settings")
	errInvalidParam = errors.New("invalid parameter")

	// The console's App ID and the free-form voice id are restricted to the
	// characters the Volcengine schema allows; these values also become HTTP
	// headers or parts of a JSON request, so anything else is refused.
	appIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{0,64}$`)
	voiceIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{0,128}$`)
	languagePattern = regexp.MustCompile(`^([A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*)?$`)
)

// foldRune returns the smallest rune in r's Unicode simple case-folding
// orbit. encoding/json matches object keys case-insensitively through this
// orbit, so two keys that fold to one value must be rejected instead of one
// silently shadowing the other.
func foldRune(r rune) rune {
	minRune := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < minRune {
			minRune = next
		}
	}
	return minRune
}

func foldJSONKey(key string) string { return strings.Map(foldRune, key) }

// jsonFrame tracks one object or array while streaming tokens.
type jsonFrame struct {
	isObj     bool
	expectKey bool
	seen      map[string]struct{}
}

// checkStrictJSONObject verifies that raw is exactly one bounded JSON object:
// valid UTF-8, no more than maxBytes, no nesting deeper than maxJSONDepth, no
// duplicate key (compared across Unicode fold orbits) at any level and no token
// after the root object closes. Unknown keys are allowed so a newer hub can
// add fields without breaking a rolling upgrade.
func checkStrictJSONObject(raw []byte, maxBytes int) error {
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
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = false // the new object is this key's value
				}
				frames = append(frames, jsonFrame{isObj: true, expectKey: true, seen: map[string]struct{}{}})
			case '[':
				if len(frames) >= maxJSONDepth {
					return errStrictJSON
				}
				if len(frames) > 0 && frames[len(frames)-1].isObj {
					frames[len(frames)-1].expectKey = false
				}
				frames = append(frames, jsonFrame{})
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
			normalized := foldJSONKey(key)
			seen := frames[len(frames)-1].seen
			if _, duplicate := seen[normalized]; duplicate {
				return errStrictJSON
			}
			seen[normalized] = struct{}{}
			frames[len(frames)-1].expectKey = false
			continue
		}
		if len(frames) > 0 && frames[len(frames)-1].isObj {
			frames[len(frames)-1].expectKey = true
		}
	}
}

// validateExactKeys rejects a root key that is a case- or Unicode-folded
// spelling of one of known but not spelled exactly. Unknown/additive keys are
// accepted. It operates on an already structurally validated object.
func validateExactKeys(data []byte, known []string) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return errStrictJSON
	}
	folded := make(map[string]string, len(known))
	for _, key := range known {
		folded[foldJSONKey(key)] = key
	}
	for key := range root {
		if canonical, ok := folded[foldJSONKey(key)]; ok && key != canonical {
			return errStrictJSON
		}
	}
	return nil
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// validateOnlyKeys rejects every root key that is not spelled exactly as one of
// known. Unlike validateExactKeys it does not tolerate additive unknown keys:
// an endpoint with a fixed request contract (speak) must fail closed on extra
// fields and on case/Unicode-folded spellings.
func validateOnlyKeys(data []byte, known []string) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return errStrictJSON
	}
	allowed := make(map[string]struct{}, len(known))
	for _, key := range known {
		allowed[key] = struct{}{}
	}
	for key := range root {
		if _, ok := allowed[key]; !ok {
			return errStrictJSON
		}
	}
	return nil
}

// speakRequestKeys is the only accepted speak body contract.
var speakRequestKeys = []string{"text", "voice", "lang"}

// decodeSpeakRequest strictly decodes the speech read-aloud body. An empty
// body, a JSON null, a non-object, duplicate or folded keys, and any unknown or
// differently-cased key are rejected. The documented fields are optional apart
// from text, which the caller validates as non-empty.
func decodeSpeakRequest(raw json.RawMessage, out any) error {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return errStrictJSON
	}
	if err := checkStrictJSONObject(data, maxSpeakBodyBytes); err != nil {
		return err
	}
	if err := validateOnlyKeys(data, speakRequestKeys); err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errStrictJSON
	}
	return nil
}

// decodeObjectStrict validates one object envelope and decodes it into out.
// Empty input and a single JSON null both decode to the zero value (the
// documented defaults). Known keys must keep their exact spelling; additive
// unknown keys are tolerated.
func decodeObjectStrict(raw json.RawMessage, maxBytes int, out any, known ...string) error {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil
	}
	if err := checkStrictJSONObject(data, maxBytes); err != nil {
		return err
	}
	if err := validateExactKeys(data, known); err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errStrictJSON
	}
	return nil
}

// configRootKeys and advancedKeys are the settings form's exact spellings.
var (
	configRootKeys = []string{"read_answers", "voice", "advanced"}
	advancedKeys   = []string{"asr_model", "voice_id", "app_id"}
)

// decodeForm strictly reads the settings (absent fields at their defaults).
// A malformed save is rejected rather than silently becoming empty settings.
func decodeForm(raw json.RawMessage) (Form, error) {
	var f Form
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return f, nil
	}
	if err := checkStrictJSONObject(data, maxConfigBytes); err != nil {
		return f, err
	}
	if err := validateExactKeys(data, configRootKeys); err != nil {
		return f, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return f, errInvalidForm
	}
	if adv, ok := root["advanced"]; ok && !isNull(adv) {
		if err := checkStrictJSONObject(bytes.TrimSpace(adv), maxConfigBytes); err != nil {
			return f, err
		}
		if err := validateExactKeys(bytes.TrimSpace(adv), advancedKeys); err != nil {
			return f, err
		}
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, errInvalidForm
	}
	if err := f.validate(); err != nil {
		return f, err
	}
	return f, nil
}

func (f Form) validate() error {
	if f.Voice != "" && !validToken(f.Voice, maxVoiceRunes) {
		return errInvalidForm
	}
	a := f.Advanced
	if a.VoiceID != "" && (!voiceIDPattern.MatchString(a.VoiceID) || !utf8.ValidString(a.VoiceID)) {
		return errInvalidForm
	}
	if a.AppID != "" && (!appIDPattern.MatchString(a.AppID) || !utf8.ValidString(a.AppID)) {
		return errInvalidForm
	}
	if a.ASRModel != "" && !validToken(a.ASRModel, maxModelRunes) {
		return errInvalidForm
	}
	return nil
}

// validSecret validates the saved key/token. An empty value means no key yet.
func validSecret(key string) error {
	if key == "" {
		return nil
	}
	if !utf8.ValidString(key) || utf8.RuneCountInString(key) > maxSecretRunes || hasUnsafeToken(key) {
		return errInvalidParam
	}
	return nil
}

// isBiDiControl reports invisible directional formatting marks that can spoof
// the displayed direction of an identifier, URL or spoken text.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// hasUnsafeToken rejects whitespace, control and BiDi characters in
// identifiers, URLs and secrets, where any such character is invalid.
func hasUnsafeToken(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
	})
}

// hasUnsafeText rejects control and BiDi characters in free text while
// keeping the ordinary line breaks and tabs speech content may use.
func hasUnsafeText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		if r == '\t' || r == '\n' || r == '\r' {
			return false
		}
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

func validToken(s string, maxRunes int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxRunes && !hasUnsafeToken(s)
}

func validFreeText(s string, maxRunes int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxRunes && !hasUnsafeText(s)
}
