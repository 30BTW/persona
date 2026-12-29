package deployreleasefile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxLedgerBytes bounds the release ledger JSON file read to prevent OOM.
	maxLedgerBytes = 4 << 20
	// maxRPCParamsBytes bounds a single deploy.check RPC params payload.
	maxRPCParamsBytes = 64 << 10
	// maxConfigBytes bounds the initialize config payload.
	maxConfigBytes = 64 << 10
	// maxJSONDepth bounds nested container validation to prevent stack/CPU exhaustion.
	maxJSONDepth = 64
)

var (
	errMalformedJSON = errors.New("malformed json")
	errNullValue     = errors.New("unexpected null value")
	errPayloadTooBig = errors.New("payload exceeds size limit")
)

var knownDeployCheckParamFields = map[string]struct{}{
	"contribution": {},
	"environment":  {},
	"repository":   {},
	"commit":       {},
	"pr_url":       {},
}

var knownConfigFields = map[string]struct{}{
	"ledger_path": {},
}

var knownLedgerFields = map[string]struct{}{
	"releases": {},
}

var knownReleaseEntryFields = map[string]struct{}{
	"environment":      {},
	"repository":       {},
	"running_commit":   {},
	"running_version":  {},
	"included_commits": {},
	"target_url":       {},
}

func decodeDeployCheckParams(ctx context.Context, raw json.RawMessage) (wire.DeployCheckParams, bool, error) {
	var params wire.DeployCheckParams
	if err := checkContext(ctx); err != nil {
		return params, false, err
	}
	if len(raw) > maxRPCParamsBytes {
		return params, false, errPayloadTooBig
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return params, false, errMalformedJSON
	}
	// DeployCheckParams declares additionalProperties: false in deployment.schema.json.
	fields, err := decodeStrictObject(ctx, raw, knownDeployCheckParamFields, false, "", 1)
	if err != nil {
		return params, false, err
	}
	rawContrib, hasContrib := fields["contribution"]
	if !hasContrib {
		return params, false, nil
	}
	contrib, err := decodeNonNullString(rawContrib)
	if err != nil {
		return params, false, err
	}
	params.Contribution = wire.DeploymentVerifierContributionID(contrib)
	if contrib != contributionID {
		return params, true, nil
	}
	rawEnv, hasEnv := fields["environment"]
	rawRepo, hasRepo := fields["repository"]
	rawCommit, hasCommit := fields["commit"]
	if !hasEnv || !hasRepo || !hasCommit {
		return params, true, errMalformedJSON
	}
	env, err := decodeNonNullString(rawEnv)
	if err != nil {
		return params, true, err
	}
	repo, err := decodeNonNullString(rawRepo)
	if err != nil {
		return params, true, err
	}
	commit, err := decodeNonNullString(rawCommit)
	if err != nil {
		return params, true, err
	}
	params.Environment = env
	params.Repository = repo
	params.Commit = commit
	if rawPRURL, ok := fields["pr_url"]; ok {
		prURL, err := decodeNonNullString(rawPRURL)
		if err != nil {
			return params, true, err
		}
		params.PrURL = prURL
	}
	return params, true, nil
}

func decodeConfig(ctx context.Context, raw json.RawMessage) (ledgerPath string, hasPath bool, err error) {
	if err := checkContext(ctx); err != nil {
		return "", false, err
	}
	if len(raw) > maxConfigBytes {
		return "", false, errPayloadTooBig
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false, nil
	}
	fields, err := decodeStrictObject(ctx, raw, knownConfigFields, true, "", 1)
	if err != nil {
		return "", false, err
	}
	rawPath, ok := fields["ledger_path"]
	if !ok {
		return "", false, nil
	}
	path, err := decodeNonNullString(rawPath)
	if err != nil {
		return "", false, err
	}
	return path, true, nil
}

func decodeLedger(ctx context.Context, raw []byte) (ledgerDoc, error) {
	doc := ledgerDoc{Releases: []releaseEntry{}}
	err := decodeLedgerStream(ctx, raw, func(entry releaseEntry) error {
		doc.Releases = append(doc.Releases, entry)
		return nil
	})
	if err != nil {
		return ledgerDoc{}, err
	}
	return doc, nil
}

func decodeLedgerStream(ctx context.Context, raw []byte, onEntry func(releaseEntry) error) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if len(raw) > maxLedgerBytes {
		return errPayloadTooBig
	}
	if !utf8.Valid(raw) || hasLoneSurrogateEscape(raw) {
		return errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errMalformedJSON
	}
	var (
		hasReleases bool
		seenUnknown map[string]struct{}
	)
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return err
		}
		ktok, err := dec.Token()
		if err != nil {
			return errMalformedJSON
		}
		key, ok := ktok.(string)
		if !ok {
			return errMalformedJSON
		}
		if key == "releases" {
			if hasReleases {
				return errMalformedJSON
			}
			hasReleases = true
			if err := decodeReleaseEntriesStreamFromDecoder(ctx, dec, 2, onEntry); err != nil {
				return err
			}
			continue
		}
		if matchesAnyFold(key, knownLedgerFields) {
			return errMalformedJSON
		}
		if seenUnknown == nil {
			seenUnknown = make(map[string]struct{}, 4)
		} else if _, dup := seenUnknown[key]; dup {
			return errMalformedJSON
		}
		seenUnknown[key] = struct{}{}
		if err := walkJSONValue(ctx, dec, 2); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return errMalformedJSON
	}
	if !hasReleases {
		return errMalformedJSON
	}
	return nil
}

func decodeReleaseEntries(ctx context.Context, raw json.RawMessage, depth int) ([]releaseEntry, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) || hasLoneSurrogateEscape(raw) {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	entries := []releaseEntry{}
	err := decodeReleaseEntriesStreamFromDecoder(ctx, dec, depth, func(entry releaseEntry) error {
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return entries, nil
}

func decodeReleaseEntriesStreamFromDecoder(ctx context.Context, dec *json.Decoder, depth int, onEntry func(releaseEntry) error) error {
	if depth > maxJSONDepth {
		return errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return errMalformedJSON
	}
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return err
		}
		entry, err := decodeReleaseEntryFromDecoder(ctx, dec, depth+1)
		if err != nil {
			return err
		}
		if onEntry != nil {
			if err := onEntry(entry); err != nil {
				return err
			}
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return errMalformedJSON
	}
	return nil
}

const (
	releaseFieldEnv uint8 = 1 << iota
	releaseFieldRepo
	releaseFieldRunningCommit
	releaseFieldRunningVersion
	releaseFieldTargetURL
	releaseFieldIncludedCommits
)

func decodeReleaseEntryFromDecoder(ctx context.Context, dec *json.Decoder, depth int) (releaseEntry, error) {
	var entry releaseEntry
	if depth > maxJSONDepth {
		return entry, errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return entry, err
	}
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return entry, errMalformedJSON
	}
	var (
		seenKnown   uint8
		seenUnknown map[string]struct{}
	)
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return entry, err
		}
		ktok, err := dec.Token()
		if err != nil {
			return entry, errMalformedJSON
		}
		key, ok := ktok.(string)
		if !ok {
			return entry, errMalformedJSON
		}
		switch key {
		case "environment":
			if seenKnown&releaseFieldEnv != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldEnv
			s, err := decodeNonNullStringFromDecoder(dec)
			if err != nil {
				return entry, err
			}
			entry.Environment = s
		case "repository":
			if seenKnown&releaseFieldRepo != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldRepo
			s, err := decodeNonNullStringFromDecoder(dec)
			if err != nil {
				return entry, err
			}
			entry.Repository = s
		case "running_commit":
			if seenKnown&releaseFieldRunningCommit != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldRunningCommit
			s, err := decodeNonNullStringFromDecoder(dec)
			if err != nil {
				return entry, err
			}
			entry.RunningCommit = s
		case "running_version":
			if seenKnown&releaseFieldRunningVersion != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldRunningVersion
			s, err := decodeNonNullStringFromDecoder(dec)
			if err != nil {
				return entry, err
			}
			entry.RunningVersion = s
		case "target_url":
			if seenKnown&releaseFieldTargetURL != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldTargetURL
			s, err := decodeNonNullStringFromDecoder(dec)
			if err != nil {
				return entry, err
			}
			entry.TargetURL = s
		case "included_commits":
			if seenKnown&releaseFieldIncludedCommits != 0 {
				return entry, errMalformedJSON
			}
			seenKnown |= releaseFieldIncludedCommits
			commits, err := decodeNonNullStringSliceFromDecoder(ctx, dec, depth+1)
			if err != nil {
				return entry, err
			}
			entry.IncludedCommits = commits
		default:
			if matchesAnyFold(key, knownReleaseEntryFields) {
				return entry, errMalformedJSON
			}
			if seenUnknown == nil {
				seenUnknown = make(map[string]struct{}, 4)
			} else if _, dup := seenUnknown[key]; dup {
				return entry, errMalformedJSON
			}
			seenUnknown[key] = struct{}{}
			if err := walkJSONValue(ctx, dec, depth+1); err != nil {
				return entry, err
			}
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return entry, errMalformedJSON
	}
	return entry, nil
}

// decodeStrictObject parses a single JSON object with no trailing data. It
// rejects invalid UTF-8, duplicate keys at any depth, case/Unicode-folded
// collisions against knownFields, excessive nesting depth, and (when
// allowUnknown is false) any unknown top-level field.
func decodeStrictObject(ctx context.Context, data []byte, knownFields map[string]struct{}, allowUnknown bool, deferKey string, depth int) (map[string]json.RawMessage, error) {
	if depth > maxJSONDepth {
		return nil, errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !utf8.Valid(data) || hasLoneSurrogateEscape(data) {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(data)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errMalformedJSON
	}
	seen := make(map[string]struct{})
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		ktok, err := dec.Token()
		if err != nil {
			return nil, errMalformedJSON
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, errMalformedJSON
		}
		if _, dup := seen[key]; dup {
			return nil, errMalformedJSON
		}
		seen[key] = struct{}{}

		if _, known := knownFields[key]; known {
			var rawVal json.RawMessage
			if err := dec.Decode(&rawVal); err != nil {
				return nil, errMalformedJSON
			}
			if key != deferKey {
				if err := validateRawJSON(ctx, rawVal, depth+1); err != nil {
					return nil, err
				}
			}
			fields[key] = rawVal
			continue
		}
		if !allowUnknown || matchesAnyFold(key, knownFields) {
			return nil, errMalformedJSON
		}
		if err := walkJSONValue(ctx, dec, depth+1); err != nil {
			return nil, err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return fields, nil
}

func newStrictDecoder(data []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec
}

func matchesAnyFold(key string, known map[string]struct{}) bool {
	for k := range known {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

func validateRawJSON(ctx context.Context, raw json.RawMessage, depth int) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if !utf8.Valid(raw) || hasLoneSurrogateEscape(raw) {
		return errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	if err := walkJSONValue(ctx, dec, depth); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errMalformedJSON
	}
	return nil
}

func walkJSONValue(ctx context.Context, dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err != nil {
		return errMalformedJSON
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		var (
			firstKey string
			hasFirst bool
			seen     map[string]struct{}
		)
		for dec.More() {
			if err := checkContext(ctx); err != nil {
				return err
			}
			ktok, err := dec.Token()
			if err != nil {
				return errMalformedJSON
			}
			key, ok := ktok.(string)
			if !ok {
				return errMalformedJSON
			}
			if !hasFirst {
				firstKey = key
				hasFirst = true
			} else {
				if seen == nil {
					if key == firstKey {
						return errMalformedJSON
					}
					seen = make(map[string]struct{}, 4)
					seen[firstKey] = struct{}{}
				} else if _, dup := seen[key]; dup {
					return errMalformedJSON
				}
				seen[key] = struct{}{}
			}
			if err := walkJSONValue(ctx, dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errMalformedJSON
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(ctx, dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errMalformedJSON
		}
	default:
		return errMalformedJSON
	}
	return nil
}

func decodeNonNullString(raw json.RawMessage) (string, error) {
	if !utf8.Valid(raw) || hasLoneSurrogateEscape(raw) {
		return "", errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	s, err := decodeNonNullStringFromDecoder(dec)
	if err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errMalformedJSON
	}
	return s, nil
}

func decodeNonNullStringFromDecoder(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", errMalformedJSON
	}
	if tok == nil {
		return "", errNullValue
	}
	s, ok := tok.(string)
	if !ok {
		return "", errMalformedJSON
	}
	return s, nil
}

func decodeNonNullStringSlice(ctx context.Context, raw json.RawMessage, depth int) ([]string, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) || hasLoneSurrogateEscape(raw) {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	out, err := decodeNonNullStringSliceFromDecoder(ctx, dec, depth)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return out, nil
}

func decodeNonNullStringSliceFromDecoder(ctx context.Context, dec *json.Decoder, depth int) ([]string, error) {
	if depth > maxJSONDepth {
		return nil, errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, errMalformedJSON
	}
	if tok == nil {
		return nil, errNullValue
	}
	if tok != json.Delim('[') {
		return nil, errMalformedJSON
	}
	out := []string{}
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		etok, err := dec.Token()
		if err != nil {
			return nil, errMalformedJSON
		}
		if etok == nil {
			return nil, errNullValue
		}
		s, ok := etok.(string)
		if !ok {
			return nil, errMalformedJSON
		}
		out = append(out, s)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return nil, errMalformedJSON
	}
	return out, nil
}

// hasLoneSurrogateEscape reports whether data contains an unpaired UTF-16
// surrogate escape (\uD800-\uDFFF) inside a JSON string literal. Go's
// encoding/json silently replaces lone surrogates with U+FFFD instead of
// rejecting them.
func hasLoneSurrogateEscape(data []byte) bool {
	if bytes.IndexByte(data, '\\') < 0 {
		return false
	}
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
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
		if i+1 >= len(data) {
			return false
		}
		if data[i+1] != 'u' {
			i++
			continue
		}
		code, ok := parseHex4(data, i+2)
		if !ok {
			i++
			continue
		}
		i += 5
		if code >= 0xDC00 && code <= 0xDFFF {
			return true
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return true
			}
			low, ok := parseHex4(data, i+3)
			if !ok || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 6
		}
	}
	return false
}

func parseHex4(data []byte, start int) (uint16, bool) {
	if start+4 > len(data) {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := data[start+i]
		var digit uint16
		switch {
		case c >= '0' && c <= '9':
			digit = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			digit = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | digit
	}
	return v, true
}
