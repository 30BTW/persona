package main

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type deckQuery struct {
	section, topic, keep, language, revision string
	questions                                bool
	offset                                   int
}

func validReviewID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func reviewToken(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func readDeckQuery(raw json.RawMessage) (deckQuery, error) {
	var none deckQuery
	q := deckQuery{section: "summary", language: "en"}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	fields, err := studyFields(raw, 4096, errDeckArgs, "section", "topic", "keep_id", "language", "include_questions", "offset", "revision")
	if err != nil {
		return none, err
	}
	for field, target := range map[string]any{"section": &q.section, "topic": &q.topic, "keep_id": &q.keep, "language": &q.language,
		"include_questions": &q.questions, "offset": &q.offset, "revision": &q.revision} {
		if fields[field] != nil && json.Unmarshal(fields[field], target) != nil {
			return none, errDeckArgs
		}
	}
	switch q.section {
	case "summary":
		if q.offset != 0 || q.questions {
			return none, errDeckArgs
		}
	case "copies", "conflicts", "difficult", "paused":
	default:
		return none, errDeckArgs
	}
	if _, ok := deckMessages[q.language]; !ok {
		return none, errDeckArgs
	}
	if fields["topic"] != nil && (q.topic == "" || utf8.RuneCountInString(q.topic) > maxTopic || strings.TrimSpace(q.topic) != q.topic ||
		strings.IndexFunc(q.topic, func(r rune) bool {
			return r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
		}) >= 0) {
		return none, errDeckArgs
	}
	if fields["keep_id"] != nil && (q.section != "copies" || !validReviewID(q.keep)) {
		return none, errDeckArgs
	}
	if q.offset < 0 || q.offset >= maxCards || q.offset%deckPageSize != 0 ||
		(fields["revision"] != nil || q.offset > 0) && !reviewToken(q.revision, 64) {
		return none, errDeckArgs
	}
	return q, nil
}

type deckSelection struct {
	Preview   string   `json:"preview"`
	Operation string   `json:"operation"`
	IDs       []string `json:"card_ids"`
}

func readDeckSelection(raw json.RawMessage) (deckSelection, error) {
	var sel deckSelection
	if _, err := studyFields(raw, 4096, errDeckChoice, "preview", "operation", "card_ids"); err != nil {
		return sel, err
	}
	if json.Unmarshal(raw, &sel) != nil || !reviewToken(sel.Preview, 32) || (sel.Operation != "pause" && sel.Operation != "resume") ||
		len(sel.IDs) < 1 || len(sel.IDs) > deckPageSize {
		return deckSelection{}, errDeckChoice
	}
	slices.Sort(sel.IDs)
	for i, id := range sel.IDs {
		if !validReviewID(id) || i > 0 && sel.IDs[i-1] == id {
			return deckSelection{}, errDeckChoice
		}
	}
	return sel, nil
}
