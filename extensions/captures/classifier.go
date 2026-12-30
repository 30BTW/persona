package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	noteMost         = 2000 // how much of a capture the model reads, in characters
	titleMost        = 60
	maxSortJSONDepth = 32

	// sortTimeout bounds one model call on the hub; sortWait also covers a hub that never answers.
	sortTimeout = time.Minute
	sortWait    = 90 * time.Second
)

//go:embed prompts/capture_sort.md
var sortPrompt string

// The closed vocabularies of a sorting answer, the same as the built-in module's.
var (
	sortActions    = []string{"keep", "discuss", "research"}
	sortCategories = []string{"health", "finance", "relationships", "emotion", "legal_id"}
	sortSchema     = sortAnswerSchema()
)

// errClassifierUnavailable means no model can answer now: none is configured, its connection is held, or the owner took
// the permission back. The capture stays new and no try is counted.
var errClassifierUnavailable = errors.New("no model can sort captures now")

type modelCompleter interface {
	ModelComplete(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

// modelClassifier sorts a capture with one model.complete call on the model the owner picked for this extension.
type modelClassifier struct{ model modelCompleter }

func newModelClassifier(model modelCompleter) *modelClassifier { return &modelClassifier{model: model} }

type sortAnswer struct {
	Action     string   `json:"action"`
	Title      string   `json:"title"`
	Deep       bool     `json:"deep"`
	Categories []string `json:"categories"`
}

func sortAnswerSchema() json.RawMessage {
	raw, err := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"action", "title", "deep", "categories"},
		"properties": map[string]any{
			"action":     map[string]any{"enum": sortActions},
			"title":      map[string]any{"type": "string"},
			"deep":       map[string]any{"type": "boolean"},
			"categories": map[string]any{"type": "array", "items": map[string]any{"enum": sortCategories}},
		},
	})
	if err != nil {
		panic(err) // fixed literals
	}
	return raw
}

func (c *modelClassifier) Classify(ctx context.Context, capture Capture) (Classification, error) {
	if err := ctx.Err(); err != nil {
		return Classification{}, err
	}
	if c == nil || c.model == nil {
		return Classification{}, errClassifierUnavailable
	}
	note := buildSortNote(capture.Text, capture.URL, noteMost)
	var input bytes.Buffer
	encoder := json.NewEncoder(&input)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		Note   string `json:"note"`
		Source Source `json:"source"`
	}{note, capture.Source}); err != nil {
		return Classification{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, sortWait)
	defer cancel()
	result, err := c.model.ModelComplete(ctx, wire.ModelCompleteParams{
		System:         sortPrompt,
		Messages:       []wire.ModelMessage{{Role: "user", Content: strings.TrimSuffix(input.String(), "\n")}},
		JSONSchema:     sortSchema,
		TimeoutSeconds: int(sortTimeout / time.Second),
		Label:          "sort",
	})
	if err != nil {
		if modelUnavailable(err) {
			return Classification{}, fmt.Errorf("%w: %w", errClassifierUnavailable, err)
		}
		return Classification{}, err
	}
	answer, err := decodeSortAnswer(result.JSON)
	if err != nil {
		return Classification{}, err
	}
	out := Classification{Title: clipRunes(oneLine(answer.Title), titleMost), Action: answer.Action, Deep: answer.Deep, Tagged: true}
	if !slices.Contains(sortActions, out.Action) {
		out.Action = "keep"
	}
	for _, name := range answer.Categories {
		// Dropping a category this version does not know would make a sensitive capture nameable.
		if !slices.Contains(sortCategories, name) {
			return Classification{}, errors.New("the sorting answer has an unknown category")
		}
		out.Categories = append(out.Categories, Category{Name: name})
	}
	return out, nil
}

// decodeSortAnswer parses the model's JSON strictly so duplicate or case-folded keys,
// invalid UTF-8, unpaired UTF-16 surrogates, bare nulls, or trailing tokens can never
// silently clear sensitive categories and expose private captures.
func decodeSortAnswer(raw []byte) (sortAnswer, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return sortAnswer{}, errors.New("decode the sorting answer: expected a JSON object")
	}
	if !utf8.Valid(trimmed) {
		return sortAnswer{}, errors.New("decode the sorting answer: invalid UTF-8")
	}
	if hasUnpairedUTF16Surrogate(trimmed) {
		return sortAnswer{}, errors.New("decode the sorting answer: unpaired UTF-16 surrogate")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return sortAnswer{}, fmt.Errorf("decode the sorting answer: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return sortAnswer{}, errors.New("decode the sorting answer: expected a JSON object")
	}
	var answer sortAnswer
	seenFolded := make(map[string]struct{}, 8)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return sortAnswer{}, fmt.Errorf("decode the sorting answer: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return sortAnswer{}, errors.New("decode the sorting answer: expected string key")
		}
		folded := canonicalCaseFold(key)
		if _, dup := seenFolded[folded]; dup {
			return sortAnswer{}, fmt.Errorf("decode the sorting answer: duplicate key %q", key)
		}
		seenFolded[folded] = struct{}{}

		switch key {
		case "action":
			val, err := decodeStrictString(dec)
			if err != nil {
				return sortAnswer{}, fmt.Errorf("decode the sorting answer: action: %w", err)
			}
			answer.Action = val
		case "title":
			val, err := decodeStrictString(dec)
			if err != nil {
				return sortAnswer{}, fmt.Errorf("decode the sorting answer: title: %w", err)
			}
			answer.Title = val
		case "deep":
			val, err := decodeStrictBool(dec)
			if err != nil {
				return sortAnswer{}, fmt.Errorf("decode the sorting answer: deep: %w", err)
			}
			answer.Deep = val
		case "categories":
			cats, err := decodeStrictStringSlice(dec)
			if err != nil {
				return sortAnswer{}, fmt.Errorf("decode the sorting answer: categories: %w", err)
			}
			answer.Categories = cats
		default:
			if err := skipStrictJSONValue(dec, 1); err != nil {
				return sortAnswer{}, fmt.Errorf("decode the sorting answer: %w", err)
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return sortAnswer{}, fmt.Errorf("decode the sorting answer: %w", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return sortAnswer{}, errors.New("decode the sorting answer: expected object close")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return sortAnswer{}, errors.New("decode the sorting answer: trailing JSON data")
	}
	// Failing to supply a canonical categories array must fail closed; defaulting to empty would make a sensitive capture nameable.
	if answer.Categories == nil {
		return sortAnswer{}, errors.New("the sorting answer omitted categories")
	}
	return answer, nil
}

func decodeStrictString(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", errors.New("expected string")
	}
	return s, nil
}

func decodeStrictBool(dec *json.Decoder) (bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return false, err
	}
	b, ok := tok.(bool)
	if !ok {
		return false, errors.New("expected boolean")
	}
	return b, nil
}

func decodeStrictStringSlice(dec *json.Decoder) ([]string, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return nil, errors.New("expected array")
	}
	out := make([]string, 0)
	for dec.More() {
		item, err := decodeStrictString(dec)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != ']' {
		return nil, errors.New("expected array close")
	}
	return out, nil
}

func skipStrictJSONValue(dec *json.Decoder, depth int) error {
	if depth > maxSortJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return errors.New("expected string key")
			}
			folded := canonicalCaseFold(key)
			if _, dup := seen[folded]; dup {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[folded] = struct{}{}
			if err := skipStrictJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if end, ok := endTok.(json.Delim); !ok || end != '}' {
			return errors.New("expected object close")
		}
	case '[':
		for dec.More() {
			if err := skipStrictJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if end, ok := endTok.(json.Delim); !ok || end != ']' {
			return errors.New("expected array close")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

// canonicalCaseFold maps every rune to the smallest rune in its unicode.SimpleFold orbit
// so O(len(s)) map lookups catch all strings.EqualFold collisions, including Unicode pairs
// such as 's'/'ſ' and 'k'/'K'.
func canonicalCaseFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		best := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < best {
				best = next
			}
		}
		b.WriteRune(best)
	}
	return b.String()
}

// hasUnpairedUTF16Surrogate scans JSON string literals for lone \uD800-\uDFFF escapes,
// which Go's encoding/json silently converts to U+FFFD instead of rejecting.
func hasUnpairedUTF16Surrogate(raw []byte) bool {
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
			return true
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		if i+6 > len(raw) {
			return true
		}
		code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		if err != nil {
			return true
		}
		switch {
		case code >= 0xDC00 && code <= 0xDFFF:
			return true
		case code >= 0xD800 && code <= 0xDBFF:
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return true
			}
			low, err := strconv.ParseUint(string(raw[i+8:i+12]), 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 11
		default:
			i += 5
		}
	}
	return false
}

// buildSortNote bounds the prompt payload to limit runes while keeping a present URL visible to the classifier
// even when the note text itself exceeds the budget.
func buildSortNote(text, rawURL string, limit int) string {
	text = strings.TrimSpace(text)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return truncateRunes(text, limit)
	}
	if text == "" {
		return truncateRunes(rawURL, limit)
	}
	textRunes := []rune(text)
	urlRunes := []rune(rawURL)
	if len(textRunes)+1+len(urlRunes) <= limit {
		return text + "\n" + rawURL
	}
	if len(urlRunes) >= limit {
		return string(urlRunes[:limit])
	}
	textBudget := limit - 1 - len(urlRunes)
	if textBudget <= 0 {
		return rawURL
	}
	return string(textRunes[:textBudget]) + "\n" + rawURL
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// modelUnavailable tells a model that cannot be asked now from a call that failed. With several candidates it holds only
// when none of them could be asked.
func modelUnavailable(err error) bool {
	if errors.Is(err, ext.ErrClosed) {
		return true
	}
	var failure *ext.Error
	if !errors.As(err, &failure) {
		return false
	}
	if failure.Code != wire.ModelErrorCodeModelCandidatesFailed {
		return unavailableCode(failure.Code)
	}
	var data wire.ModelCandidatesFailed
	if json.Unmarshal(failure.Data, &data) != nil || len(data.Attempts) == 0 {
		return false
	}
	return !slices.ContainsFunc(data.Attempts, func(a wire.ModelAttempt) bool { return !unavailableCode(a.Code) })
}

func unavailableCode(code string) bool {
	switch code {
	case wire.ModelErrorCodeModelPaused, wire.ModelErrorCodeModelUnavailable, wire.ModelErrorCodeAssistantOffline,
		wire.ErrorCodePermissionDenied:
		return true
	}
	return false
}
