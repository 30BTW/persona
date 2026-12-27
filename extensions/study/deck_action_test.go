package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func deckPair(t *testing.T, a *app) (*Card, *Card) {
	t.Helper()
	keep := reviewCard(t, a, "Private question", "Private answer", "Topic")
	keep.FSRS.Reps = 5
	keep.FSRS.Due = t0.Add(24 * time.Hour)
	extra := reviewCard(t, a, "Private question", "Private answer", "Topic")
	extra.FSRS.Reps = 3
	extra.FSRS.State = fsrs.Review
	extra.FSRS.LastReview = t0.Add(-72 * time.Hour)
	extra.FSRS.Due = t0.Add(-24 * time.Hour)
	a.st.Reviews = []Review{{Card: extra.ID, Rating: fsrs.Good, At: extra.FSRS.LastReview, Due: extra.FSRS.Due}}
	return keep, extra
}

func deckArgs(t *testing.T, report deckReport, ids ...string) json.RawMessage {
	t.Helper()
	return sheetJSON(t, deckSelection{Preview: report.Preview, Operation: report.Operation, IDs: ids})
}

func TestPauseAndResumeKeepSchedulesSourceAndHistoryAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	a := sheetLearner(t, dir)
	keep, extra := deckPair(t, a)
	other := reviewCard(t, a, "Private question", "Private answer", "Topic")
	a.st.addDrafts([]cardText{{Front: "Draft", Back: "Pending"}}, Source{Kind: srcManual}, t0)
	before := a.st.clone()
	report := readDeck(t, a, map[string]any{"section": "copies", "language": "zh-Hans"})
	if report.Matches != 2 || len(report.Rows) != 2 || report.Expires == nil || !report.Expires.Equal(t0.Add(15*time.Minute)) {
		t.Fatal(report)
	}
	args := deckArgs(t, report, extra.ID)
	desc, err := a.describeAction(deckChangeAction, args)
	if err != nil {
		t.Fatal(err)
	}
	summary := desc["summary"].(string)
	if !strings.Contains(summary, "暂停") || !strings.Contains(summary, keep.ID) || !strings.Contains(summary, extra.ID) ||
		strings.Contains(summary, other.ID) || strings.Contains(summary, "Private") {
		t.Fatal(summary)
	}
	text, err := a.doAction(t.Context(), "pause", deckChangeAction, args)
	if err != nil || !strings.Contains(text, "已暂停") || strings.Contains(text, "Private") {
		t.Fatal(text, err)
	}
	replay, err := a.doAction(t.Context(), "pause", deckChangeAction, args)
	if err != nil || replay != text {
		t.Fatal(err, replay)
	}
	if _, err := a.doAction(t.Context(), "different", deckChangeAction, args); !errors.Is(err, errDeckStale) {
		t.Fatal(err)
	}
	expected := before.clone()
	expected.Cards[extra.ID].Suspended = true
	if !reflect.DeepEqual(expected, a.st) {
		t.Fatal("unexpected state change")
	}
	reloaded := sheetLearner(t, dir)
	if !reflect.DeepEqual(reloaded.st, expected) {
		t.Fatal("saved collection changed")
	}
	if slices.ContainsFunc(queue(reloaded.st, t0, time.UTC, 20), func(c *Card) bool { return c.ID == extra.ID }) {
		t.Fatal("paused card still due")
	}
	if _, err := reloaded.describeAction(deckChangeAction, args); !errors.Is(err, errDeckStale) {
		t.Fatal(err)
	}
	paused := readDeck(t, reloaded, map[string]any{"section": "paused", "language": "ja"})
	if paused.Matches != 1 || paused.Rows[0].ID != extra.ID || paused.Operation != "resume" {
		t.Fatal(paused)
	}
	resume := deckArgs(t, paused, extra.ID)
	receipt, err := reloaded.doAction(t.Context(), "resume", deckChangeAction, resume)
	if err != nil || !strings.Contains(receipt, "再開") || !reflect.DeepEqual(reloaded.st, before) {
		t.Fatal(receipt, err)
	}
	if !slices.ContainsFunc(queue(reloaded.st, t0, time.UTC, 20), func(c *Card) bool { return c.ID == extra.ID }) {
		t.Fatal("resumed card lost its due time")
	}
	if after := sheetLearner(t, dir); !reflect.DeepEqual(after.st, before) {
		t.Fatal("history changed on disk")
	}
}

func TestDeckChangeIsAllOrNothingForStaleAndMixedSelections(t *testing.T) {
	for _, mode := range []string{"keep", "other", "twice", "operation", "new_answer", "question", "topic", "paused", "grade", "expired", "clock_back", "restart", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			a := sheetLearner(t, "")
			keep, copy := deckPair(t, a)
			unrelated := reviewCard(t, a, "Different", "Private answer", "Other")
			r := readDeck(t, a, map[string]any{"section": "copies"})
			input := deckArgs(t, r, copy.ID)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "keep":
				input = deckArgs(t, r, copy.ID, keep.ID)
			case "other":
				input = deckArgs(t, r, copy.ID, unrelated.ID)
			case "twice":
				input = deckArgs(t, r, copy.ID, copy.ID)
			case "operation":
				r.Operation = "resume"
				input = deckArgs(t, r, copy.ID)
			case "new_answer":
				reviewCard(t, a, copy.Front, "Alternative", "Topic")
			case "question":
				keep.Front += " edited"
			case "topic":
				copy.Topic = "Different topic"
			case "paused":
				keep.Suspended = true
			case "grade":
				a.st.Reviews = append(a.st.Reviews, Review{Card: copy.ID, Rating: fsrs.Again, At: t0})
			case "expired":
				a.now = func() time.Time { return t0.Add(deckPreviewLifetime) }
			case "clock_back":
				a.now = func() time.Time { return t0.Add(-time.Second) }
			case "restart":
				a.deckPreviews = nil
			case "cancel":
				cancel()
			}
			before := a.st.clone()
			if mode != "cancel" {
				if _, err := a.describeAction(deckChangeAction, input); err == nil {
					t.Fatal("described invalid choice")
				}
			}
			if text, err := a.doAction(ctx, "test", deckChangeAction, input); err == nil || text != "" || !reflect.DeepEqual(before, a.st) {
				t.Fatal(err, text)
			}
		})
	}
}

func TestPreviewRetentionAndOneShotConsumption(t *testing.T) {
	a := sheetLearner(t, "")
	_, extra := deckPair(t, a)
	first := readDeck(t, a, map[string]any{"section": "copies"})
	var latest deckReport
	for range deckPreviewLimit {
		latest = readDeck(t, a, map[string]any{"section": "copies"})
	}
	if len(a.deckPreviews) != deckPreviewLimit {
		t.Fatal(len(a.deckPreviews))
	}
	if _, err := a.describeAction(deckChangeAction, deckArgs(t, first, extra.ID)); !errors.Is(err, errDeckStale) {
		t.Fatal(err)
	}
	earlier := deckArgs(t, latest, extra.ID)
	last := readDeck(t, a, map[string]any{"section": "copies"})
	if _, err := a.doAction(t.Context(), "a", deckChangeAction, deckArgs(t, last, extra.ID)); err != nil {
		t.Fatal(err)
	}
	r := readDeck(t, a, map[string]any{"section": "paused"})
	if _, err := a.doAction(t.Context(), "b", deckChangeAction, deckArgs(t, r, extra.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.doAction(t.Context(), "c", deckChangeAction, earlier); !errors.Is(err, errDeckStale) {
		t.Fatal("old approval revived after resume", err)
	}
}

func TestConcurrentRetryAndInvalidDuplicateFieldsCannotReuseReceipt(t *testing.T) {
	a := sheetLearner(t, "")
	_, extra := deckPair(t, a)
	r := readDeck(t, a, map[string]any{"section": "copies"})
	input := deckArgs(t, r, extra.ID)
	var wg sync.WaitGroup
	var outputs [5]string
	var failures [5]error
	for i := range outputs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outputs[i], failures[i] = a.doAction(t.Context(), "one", deckChangeAction, input)
		}()
	}
	wg.Wait()
	for i, text := range outputs {
		if failures[i] != nil || text == "" || text != outputs[0] {
			t.Fatal(failures, outputs)
		}
	}
	if !a.st.Cards[extra.ID].Suspended || len(a.done) != 1 {
		t.Fatal("wrong number of writes")
	}
	for _, raw := range []string{
		strings.Replace(string(input), `"operation":"pause"`, `"operation":"resume","operation":"pause"`, 1),
		strings.Replace(string(input), "preview", "Preview", 1),
		fmt.Sprintf(`{"preview":%q,"card_ids":[%q],"operation":"pause","other":1}`, r.Preview, extra.ID),
		string(input) + "{}",
		`{"preview":null,"card_ids":[],"operation":"pause"}`,
	} {
		if text, err := a.doAction(t.Context(), "one", deckChangeAction, []byte(raw)); err == nil || text != "" {
			t.Fatal("invalid retry", text, err)
		}
	}
}

func TestDeckStorageFailureCanRetryWithoutExposingThePath(t *testing.T) {
	a := sheetLearner(t, "")
	_, copy := deckPair(t, a)
	r := readDeck(t, a, map[string]any{"section": "copies"})
	input := deckArgs(t, r, copy.ID)
	container := filepath.Join(t.TempDir(), "private-missing-directory")
	if err := os.WriteFile(container, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	a.path = filepath.Join(container, "study.json")
	before := a.st.clone()
	if text, err := a.doAction(t.Context(), "one", deckChangeAction, input); !errors.Is(err, errDeckSave) || strings.Contains(err.Error(), container) ||
		text != "" || !reflect.DeepEqual(a.st, before) || len(a.done) != 0 {
		t.Fatal(text, err)
	}
	a.path = ""
	if _, err := a.doAction(t.Context(), "one", deckChangeAction, input); err != nil || !a.st.Cards[copy.ID].Suspended {
		t.Fatal(err)
	}
}

func TestDeckChangeAtHostOnlyTouchesApprovedIDs(t *testing.T) {
	dir := t.TempDir()
	a := sheetLearner(t, dir)
	keep, extra := deckPair(t, a)
	if err := saveState(a.path, a.st); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	h := newSheetHost(t, dir)
	var result wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: deckReviewTool,
		Args: sheetJSON(t, map[string]any{"section": "copies", "language": "en"})}, &result); err != nil {
		t.Fatal(err)
	}
	var report deckReport
	if err := json.Unmarshal([]byte(result.Text), &report); err != nil || report.Matches != 1 || strings.Contains(result.Text, "Private") {
		t.Fatal(result, err)
	}
	input := deckArgs(t, report, extra.ID)
	var desc wire.ConnectorDescribeResult
	if err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: connectorID, Name: deckChangeAction, Args: input}, &desc); err != nil {
		t.Fatal(err)
	}
	if desc.Action.Name != deckChangeAction || desc.Action.Visible != "owner" || !strings.Contains(desc.Summary, extra.ID) ||
		!strings.Contains(desc.Summary, keep.ID) || strings.Contains(desc.Summary, "Private") {
		t.Fatal(desc)
	}
	if after, err := os.ReadFile(a.path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("approval preview changed disk")
	}
	params := wire.ConnectorDoParams{Contribution: connectorID, Name: deckChangeAction, RequestID: "pause-reviewed", Args: input}
	var receipt wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", params, &receipt); err != nil || receipt.Text == "" || strings.Contains(receipt.Text, "Private") {
		t.Fatal(err, receipt)
	}
	got, err := loadState(a.path)
	if err != nil || got.Cards[keep.ID].Suspended || !got.Cards[extra.ID].Suspended || !reflect.DeepEqual(got.Reviews, a.st.Reviews) {
		t.Fatal(err)
	}
}
