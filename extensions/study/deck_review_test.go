package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func reviewCard(t *testing.T, a *app, front, back, topic string) *Card {
	t.Helper()
	c, ok := a.st.addCard(front, back, topic, Source{Kind: srcManual, Title: "Private collection", Ref: fmt.Sprintf("private-note-%d", len(a.st.Cards)), URL: "https://example.com/private"}, a.now())
	if !ok {
		t.Fatal("could not prepare card")
	}
	return c
}

func readDeck(t *testing.T, a *app, args map[string]any) deckReport {
	t.Helper()
	raw, err := a.callTool(t.Context(), deckReviewTool, sheetJSON(t, args))
	if err != nil {
		t.Fatal(err)
	}
	var report deckReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "Private answer") || strings.Contains(raw, "private-note") || strings.Contains(raw, "example.com") {
		t.Fatal("private answer or source material in deck report")
	}
	return report
}

func TestDeckReviewUsesExactQuestionAnswerAndEffectiveTopic(t *testing.T) {
	a := sheetLearner(t, "")
	keep := reviewCard(t, a, "Private question", "Private answer", "Algebra")
	keep.FSRS.Reps = 5
	copy := reviewCard(t, a, "Private question", "Private answer", "Algebra")
	other := reviewCard(t, a, "Private question", "Private answer", "History")
	reviewCard(t, a, "private question", "Private answer", "Algebra")
	reviewCard(t, a, "Private  question", "Private answer", "Algebra")
	reviewCard(t, a, "Different answers", "Answer one", "Algebra")
	reviewCard(t, a, "Different answers", "Answer one", "Algebra")
	reviewCard(t, a, "Different answers", "Answer two", "Algebra").Suspended = true
	reviewCard(t, a, "Same fallback", "Private answer", "")
	reviewCard(t, a, "Same fallback", "Private answer", "Private collection")
	before := a.st.clone()
	summary := readDeck(t, a, map[string]any{})
	if summary.Counts.Cards != 10 || summary.Counts.Paused != 1 || summary.Counts.CopyGroups != 2 ||
		summary.Counts.Copies != 2 || summary.Counts.ConflictGroups != 1 || summary.Counts.Conflicts != 3 ||
		summary.Preview != "" || len(summary.Rows) != 0 || len(summary.Revision) != 64 {
		t.Fatal(summary)
	}
	copies := readDeck(t, a, map[string]any{"section": "copies", "topic": "Algebra"})
	if len(copies.Rows) != 1 || copies.Operation != "pause" || len(copies.Preview) != 32 || copies.Rows[0].ID != copy.ID ||
		copies.Rows[0].Keep != keep.ID || copies.Rows[0].KeepReviews != 5 || copies.Rows[0].Front != "" ||
		copies.Rows[0].Topic != "" || copies.Counts.CopyGroups != 1 {
		t.Fatal(copies)
	}
	changed := readDeck(t, a, map[string]any{"section": "copies", "keep_id": copy.ID, "include_questions": true})
	if len(changed.Rows) != 1 || changed.Rows[0].Keep != copy.ID || changed.Rows[0].ID != keep.ID || changed.Rows[0].Front != "Private question" {
		t.Fatal(changed)
	}
	conflicts := readDeck(t, a, map[string]any{"section": "conflicts"})
	if conflicts.Matches != 3 || conflicts.Operation != "" || conflicts.Preview != "" || len(conflicts.Rows) != 3 {
		t.Fatal(conflicts)
	}
	variants := map[int]int{}
	for _, row := range conflicts.Rows {
		variants[row.Variant]++
		if row.Variants != 2 || row.Keep != "" || row.Group != conflicts.Rows[0].Group {
			t.Fatal(row)
		}
	}
	if len(variants) != 2 || variants[1]+variants[2] != 3 {
		t.Fatal(variants)
	}
	if _, err := a.callTool(t.Context(), deckReviewTool, sheetJSON(t, map[string]any{"section": "copies", "keep_id": other.ID})); err == nil {
		t.Fatal("accepted a retained card from another topic")
	}
	if !reflect.DeepEqual(a.st, before) {
		t.Fatal("deck review changed stored state")
	}
}

func TestOnlyLastFiveRetainedGradesContributeToRepeatedMisses(t *testing.T) {
	a := sheetLearner(t, "")
	first := reviewCard(t, a, "Frequent", "Answer", "Topic")
	second := reviewCard(t, a, "Recovered", "Answer", "Topic")
	paused := reviewCard(t, a, "Paused", "Answer", "Topic")
	paused.Suspended = true
	for i, rating := range []fsrs.Rating{fsrs.Again, fsrs.Again, fsrs.Again, fsrs.Good, fsrs.Hard, fsrs.Easy, fsrs.Good} {
		a.st.Reviews = append(a.st.Reviews, Review{Card: second.ID, Rating: rating, At: t0.Add(time.Minute * time.Duration(i))})
	}
	for _, card := range []*Card{first, paused} {
		for range 2 {
			a.st.Reviews = append(a.st.Reviews, Review{Card: card.ID, Rating: fsrs.Again, At: t0})
		}
	}
	a.st.Attempts = []Attempt{{Card: second.ID, Rated: true, Verdict: "wrong", At: t0}}
	got := readDeck(t, a, map[string]any{"section": "difficult"})
	if got.Matches != 1 || got.Counts.Difficult != 1 || got.Rows[0].ID != first.ID || got.Rows[0].Recent != 2 ||
		got.Rows[0].Again != 2 || got.Preview != "" || got.Operation != "" {
		t.Fatal(got)
	}
	a.st.Reviews = append(a.st.Reviews, Review{Card: first.ID, Rating: fsrs.Good, At: t0})
	if _, err := a.callTool(t.Context(), deckReviewTool, sheetJSON(t, map[string]any{"section": "difficult", "revision": got.Revision})); !errors.Is(err, errDeckStale) {
		t.Fatal("continued after a grade", err)
	}
}

func TestDeckPagesPinScopeAndRetainedIDsWithoutRetainingContent(t *testing.T) {
	a := sheetLearner(t, "")
	first := reviewCard(t, a, "Question", "Private answer", "Topic")
	first.Created = t0.Add(-time.Hour)
	for range 16 {
		reviewCard(t, a, "Question", "Private answer", "Topic")
	}
	initial := readDeck(t, a, map[string]any{"section": "copies", "topic": "Topic"})
	if initial.Next != 8 || initial.Matches != 16 || initial.Counts.Copies != 16 || len(initial.Rows) != 8 {
		t.Fatal(initial)
	}
	reviewCard(t, a, "Question", "Another answer", "Different topic")
	args := map[string]any{"section": "copies", "topic": "Topic", "offset": initial.Next, "revision": initial.Revision}
	later := readDeck(t, a, args)
	if later.Next != 0 || later.Revision != initial.Revision || later.Preview == initial.Preview || len(later.Rows) != 8 {
		t.Fatal(later)
	}
	var all []string
	for _, r := range append(initial.Rows, later.Rows...) {
		if r.Keep != first.ID || r.ID == first.ID || r.Front != "" {
			t.Fatal(r)
		}
		all = append(all, r.ID)
	}
	if !slices.IsSorted(all) || len(slices.Compact(all)) != 16 {
		t.Fatal(all)
	}
	for _, change := range []map[string]any{
		{"section": "copies", "offset": 8, "revision": initial.Revision},
		{"section": "copies", "topic": "Topic", "offset": 8, "revision": initial.Revision, "include_questions": true},
		{"section": "paused", "topic": "Topic", "revision": initial.Revision},
	} {
		if _, err := a.callTool(t.Context(), deckReviewTool, sheetJSON(t, change)); !errors.Is(err, errDeckStale) {
			t.Fatal(err, change)
		}
	}
	first.FSRS.Reps++
	if _, err := a.callTool(t.Context(), deckReviewTool, sheetJSON(t, args)); !errors.Is(err, errDeckStale) {
		t.Fatal(err)
	}
}

func TestReviewRejectsInvalidOrAmbiguousInputsWithoutStoringPreviews(t *testing.T) {
	a := sheetLearner(t, "")
	for _, raw := range []string{
		`null`, `[]`, `{}{}`, `{"section":"wrong"}`, `{"section":"copies","section":"summary"}`,
		`{"Section":"copies"}`, `{"section":null}`, `{"language":"other"}`, `{"topic":" "}`, `{"topic":"hidden\nline"}`,
		`{"keep_id":"outside"}`, `{"offset":-1}`, `{"offset":8,"section":"copies"}`, `{"section":"paused","offset":1}`,
		`{"section":"copies","keep_id":"one/two"}`, `{"revision":""}`, `{"include_questions":true}`, `{"include_answers":true}`,
	} {
		if text, err := a.callTool(t.Context(), deckReviewTool, []byte(raw)); err == nil || text != "" {
			t.Error(raw, text)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, deckReviewTool, json.RawMessage("{}")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(a.deckPreviews) > 0 {
		t.Fatal("preview issued on failed read")
	}
	if _, err := readDeckQuery([]byte(fmt.Sprintf(`{"topic":%q}`, strings.Repeat("x", maxTopic+1)))); err == nil {
		t.Fatal("accepted oversized topic")
	}
}
