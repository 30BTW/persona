package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCommitTodoDecisionAnswer(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "todo_round"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	key := decisionAskPrefix + at.Format(time.RFC3339Nano)
	row := TodoDecisionRow{ID: "first", TodoID: id, AskID: key, Question: longCardQuestion(), Choice: "A", Source: DecisionCard, SourceMessage: key, CreatedAt: at}
	receipt := map[string]string{"choice": "A", "answer": "A", "relay_text": "Selected A", "delivery": "pending"}
	answer := map[string]any{"asked_at": at, "accepted_at": at, "chosen": "A", "answer_receipt": receipt}
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("missing card: %v, %v", ok, err)
	}
	asks := map[string]any{id: map[string]any{"asked_at": at.Add(time.Second)}, "other": map[string]any{"chosen": "keep"}}
	if err := d.PutAcceptanceSettings(ctx, asks, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("stale round: %v, %v", ok, err)
	}
	if rows, err := d.ListTodoDecisions(ctx, id, true); err != nil || len(rows) != 0 {
		t.Fatalf("partial decision after refused card update: %+v, %v", rows, err)
	}
	asks[id] = map[string]any{"asked_at": at}
	if err := d.PutAcceptanceSettings(ctx, asks, nil); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"B", ""} {
		receipt["answer"], receipt["relay_text"] = other, "Selected B"
		if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("inconsistent payload: %v, %v", ok, err)
		}
	}
	receipt["answer"], receipt["relay_text"] = "A", "Selected A"
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); !ok || err != nil {
		t.Fatalf("commit: %v, %v", ok, err)
	}
	if rows, err := d.ListTodoDecisions(ctx, id, true); err != nil || len(rows) != 1 || rows[0].Question != row.Question {
		t.Fatalf("expected the complete card question, got %d rows, err=%v", len(rows), err)
	}
	row.ID = "retry"
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("overwrote an answered round: %v, %v", ok, err)
	}
	var saved map[string]struct{ Chosen string }
	if _, err := d.Setting(ctx, "assistant.acceptance", &saved); err != nil || saved[id].Chosen != "A" || saved["other"].Chosen != "keep" {
		t.Fatalf("saved cards: %+v, %v", saved, err)
	}
}

func TestValidateDecisionAnswerCommitWithImages(t *testing.T) {
	at := time.Date(2026, 12, 28, 12, 0, 0, 123456000, time.UTC)
	key := decisionAskPrefix + at.Format(time.RFC3339Nano)
	askKey := "reply:" + at.Format(time.RFC3339Nano)

	marshal := func(t *testing.T, v any) []byte {
		t.Helper()
		b, err := marshalSettingJSONB("assistant.acceptance", v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return b
	}

	t.Run("accepts image-only reply with empty relay_text and digest", func(t *testing.T) {
		row := TodoDecisionRow{ID: "d-img", TodoID: "t1", AskID: key, Choice: "[1 image]", Source: DecisionManual, CreatedAt: at}
		raw := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "[1 image]",
			"answer_receipt": map[string]any{
				"choice": "[1 image]", "answer": "", "relay_text": "", "image_count": 1, "image_digest": "abc123", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, raw, askKey, 1); err != nil {
			t.Fatalf("expected valid image-only commit, got %v", err)
		}
	})

	t.Run("accepts text+image reply where choice has image tag", func(t *testing.T) {
		row := TodoDecisionRow{ID: "d-mix", TodoID: "t1", AskID: key, Choice: "Use blue header [2 images]", Source: DecisionManual, CreatedAt: at}
		raw := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "Use blue header [2 images]",
			"answer_receipt": map[string]any{
				"choice": "Use blue header [2 images]", "answer": "", "relay_text": "Use blue header", "image_count": 2, "image_digest": "def456", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, raw, askKey, 2); err != nil {
			t.Fatalf("expected valid text+image commit, got %v", err)
		}
	})

	t.Run("rejects image reply missing digest or with non-empty option answer", func(t *testing.T) {
		row := TodoDecisionRow{ID: "d-bad", TodoID: "t1", AskID: key, Choice: "[1 image]", Source: DecisionManual, CreatedAt: at}
		noDigest := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "[1 image]",
			"answer_receipt": map[string]any{
				"choice": "[1 image]", "answer": "", "relay_text": "", "image_count": 1, "image_digest": "", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, noDigest, askKey, 1); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("missing digest: got %v, want ErrTodoStateConflict", err)
		}
		withOption := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "[1 image]",
			"answer_receipt": map[string]any{
				"choice": "[1 image]", "answer": "Option A", "relay_text": "", "image_count": 1, "image_digest": "abc123", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, withOption, askKey, 1); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("option+images: got %v, want ErrTodoStateConflict", err)
		}
		if _, err := validateDecisionAnswerCommit(row, marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "[1 image]",
			"answer_receipt": map[string]any{
				"choice": "[1 image]", "answer": "", "relay_text": "", "image_count": 1, "image_digest": "abc123", "delivery": "pending",
			},
		}), askKey, 2); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("mismatched ctx image count: got %v, want ErrTodoStateConflict", err)
		}
		if _, err := validateDecisionAnswerCommit(row, marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "[1 image]",
			"answer_receipt": map[string]any{
				"choice": "[1 image]", "answer": "", "relay_text": "", "image_count": 1, "image_digest": "abc123", "delivery": "pending",
			},
		}), "", 0); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("missing ctx reply images when image_count > 0: got %v, want ErrTodoStateConflict", err)
		}
	})

	t.Run("keeps image-less validation strict", func(t *testing.T) {
		row := TodoDecisionRow{ID: "d-plain", TodoID: "t1", AskID: key, Choice: "A", Source: DecisionManual, CreatedAt: at}
		emptyRelay := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "A",
			"answer_receipt": map[string]any{
				"choice": "A", "answer": "", "relay_text": "", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, emptyRelay, "", 0); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("image-less empty relay: got %v, want ErrTodoStateConflict", err)
		}
		strayDigest := marshal(t, map[string]any{
			"asked_at": at, "accepted_at": at, "chosen": "A",
			"answer_receipt": map[string]any{
				"choice": "A", "answer": "A", "relay_text": "Selected A", "image_digest": "stray", "delivery": "pending",
			},
		})
		if _, err := validateDecisionAnswerCommit(row, strayDigest, "", 0); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("stray digest without image_count: got %v, want ErrTodoStateConflict", err)
		}
	})
}

func TestTodoDecisions(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_a", "todo_b"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(r TodoDecisionRow) bool {
		t.Helper()
		ok, err := d.InsertTodoDecision(ctx, r)
		if err != nil {
			t.Fatalf("insert %s: %v", r.ID, err)
		}
		return ok
	}
	add(TodoDecisionRow{ID: "d1", TodoID: "todo_a", Question: "用哪个库？", Choice: "pgx", Reason: "已经在用", Source: DecisionManual, CreatedAt: base.Add(time.Minute)})
	add(TodoDecisionRow{ID: "d2", TodoID: "todo_a", Question: "迁移号", Choice: "0311", Source: DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(2 * time.Minute)})
	// The same card's answer again is not a second decision.
	if add(TodoDecisionRow{ID: "d2b", TodoID: "todo_a", Question: "迁移号", Choice: "0311", Source: DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(3 * time.Minute)}) {
		t.Fatal("a card's answer was written twice")
	}
	// Manual decisions with the same question are separate decisions.
	add(TodoDecisionRow{ID: "d3", TodoID: "todo_a", Question: "用哪个库？", Choice: "database/sql", Reason: "少一个依赖",
		Source: DecisionManual, SupersedesID: "d1", CreatedAt: base.Add(4 * time.Minute)})

	live, err := d.ListTodoDecisions(ctx, "todo_a", false)
	if err != nil {
		t.Fatal(err)
	}
	if ids(live) != "d2,d3" {
		t.Fatalf("in effect = %s, want d2,d3", ids(live))
	}
	if live[1].SupersedesID != "d1" || live[0].SourceMessage != "ix1" || live[0].SourceMachine != "box" {
		t.Fatalf("rows = %+v", live)
	}
	all, err := d.ListTodoDecisions(ctx, "todo_a", true)
	if err != nil {
		t.Fatal(err)
	}
	if ids(all) != "d1,d2,d3" || all[0].SupersededBy != "d3" || all[2].SupersededBy != "" {
		t.Fatalf("all = %+v", all)
	}
	if got, _ := d.GetTodo(ctx, "todo_a"); !got.UpdatedAt.Equal(base.Add(4 * time.Minute)) {
		t.Fatalf("todo updated_at = %v", got.UpdatedAt)
	}

	// Only an earlier decision of the same todo can be superseded.
	add(TodoDecisionRow{ID: "e1", TodoID: "todo_b", Question: "q", Choice: "c", Source: DecisionManual, CreatedAt: base.Add(time.Minute)})
	for name, r := range map[string]TodoDecisionRow{
		"other todo's": {ID: "x1", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "e1", CreatedAt: base.Add(time.Hour)},
		"missing":      {ID: "x2", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "nope", CreatedAt: base.Add(time.Hour)},
		"later":        {ID: "x3", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "d3", CreatedAt: base},
	} {
		if _, err := d.InsertTodoDecision(ctx, r); !errors.Is(err, ErrDecisionSupersede) {
			t.Fatalf("%s: err = %v, want ErrDecisionSupersede", name, err)
		}
	}
	if _, err := d.InsertTodoDecision(ctx, TodoDecisionRow{ID: "x4", TodoID: "gone", Question: "q", Choice: "c", CreatedAt: base}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing todo: err = %v", err)
	}

	// Marking afterwards: d2 superseded by d3 too; then d3 no longer supersedes anything and d1 is back in effect.
	if _, _, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d2", "d3", base.Add(time.Hour)); !errors.Is(err, ErrDecisionSupersede) {
		t.Fatalf("superseding a later one: err = %v", err)
	}
	if _, _, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d2", "d2", base.Add(time.Hour)); !errors.Is(err, ErrDecisionSupersede) {
		t.Fatalf("superseding itself: err = %v", err)
	}
	if _, _, err := d.SetTodoDecisionSupersedes(ctx, "todo_b", "d2", "", base.Add(time.Hour)); !errors.Is(err, ErrDecisionNotFound) {
		t.Fatalf("another todo's decision: err = %v", err)
	}
	got, updatedAt, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d3", "d2", base.Add(time.Hour))
	if err != nil || got.SupersedesID != "d2" || !updatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("set = %+v, updatedAt=%v, %v", got, updatedAt, err)
	}
	live, _ = d.ListTodoDecisions(ctx, "todo_a", false)
	if ids(live) != "d1,d3" {
		t.Fatalf("after re-marking, in effect = %s, want d1,d3", ids(live))
	}
	if _, clearedAt, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d3", "", base.Add(time.Hour)); err != nil || !clearedAt.Equal(base.Add(time.Hour).Add(time.Microsecond)) {
		t.Fatalf("clear = %v, %v", clearedAt, err)
	}
	live, _ = d.ListTodoDecisions(ctx, "todo_a", false)
	if ids(live) != "d1,d2,d3" {
		t.Fatalf("after clearing, in effect = %s", ids(live))
	}

	// Deleting the todo takes its decisions.
	if err := d.DeleteTodo(ctx, "todo_a"); err != nil {
		t.Fatal(err)
	}
	if left, _ := d.ListTodoDecisions(ctx, "todo_a", true); len(left) != 0 {
		t.Fatalf("left after delete: %+v", left)
	}
}

func ids(rows []TodoDecisionRow) string {
	s := ""
	for i, r := range rows {
		if i > 0 {
			s += ","
		}
		s += r.ID
	}
	return s
}

// TodoDecisionsSince is every todo's decisions in effect written inside the window, oldest first.
func TestTodoDecisionsSince(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_a", "todo_b"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []TodoDecisionRow{
		{ID: "old", TodoID: "todo_a", Question: "Merge the PR now?", Choice: "Yes", Source: DecisionCard, SourceMessage: "ix0", CreatedAt: base.Add(-time.Minute)},
		{ID: "d1", TodoID: "todo_a", Question: "What next?", Choice: "Wait", Source: DecisionManual, CreatedAt: base},
		{ID: "d2", TodoID: "todo_b", Question: "Merge the PR now?", Choice: "Yes", Source: DecisionCard,
			SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(time.Minute)},
		{ID: "d3", TodoID: "todo_a", Question: "What next?", Choice: "Merge", Source: DecisionManual, SupersedesID: "d1", CreatedAt: base.Add(2 * time.Minute)},
		{ID: "d4", TodoID: "todo_b", Question: "Push?", Choice: "Yes", Source: DecisionAgent, CreatedAt: base.Add(3 * time.Minute)},
	} {
		if ok, err := d.InsertTodoDecision(ctx, r); err != nil || !ok {
			t.Fatalf("insert %s: %v %v", r.ID, ok, err)
		}
	}
	rows, err := d.TodoDecisionsSince(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	// Not the one from before the window, nor the one a later decision replaced; both todos', in the order written.
	if ids(rows) != "d2,d3,d4" {
		t.Fatalf("since = %s, want d2,d3,d4", ids(rows))
	}
	if r := rows[0]; r.TodoID != "todo_b" || r.Source != DecisionCard || r.SourceMessage != "ix1" || r.SourceMachine != "box" ||
		r.Choice != "Yes" || !r.CreatedAt.Equal(base.Add(time.Minute)) || rows[1].SupersedesID != "d1" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows, err := d.TodoDecisionsSince(ctx, base.Add(time.Hour)); err != nil || len(rows) != 0 {
		t.Fatalf("after the last: %+v, %v", rows, err)
	}
}

// Vary the CJK characters so compression cannot hide an oversized B-tree key.
func longCardQuestion() string {
	chars := make([]rune, 2048)
	for i := range chars {
		chars[i] = '\u4e00' + rune(i)
	}
	return "Which sample should we keep? " + string(chars)
}

func TestInsertTodoDecisionLongCardQuestions(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC()
	const id = "long_card"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Choose", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	first := TodoDecisionRow{ID: "first", TodoID: id, Question: longCardQuestion(), Choice: "A",
		Source: DecisionCard, SourceMessage: "card:first", CreatedAt: at}
	if ok, err := d.InsertTodoDecision(ctx, first); err != nil || !ok {
		t.Fatalf("insert: %v, %v", ok, err)
	}
	retry := first
	retry.ID = "retry"
	if ok, err := d.InsertTodoDecision(ctx, retry); err != nil || ok {
		t.Fatalf("duplicate: %v, %v", ok, err)
	}
	second := first
	second.ID, second.Source, second.Question = "second", DecisionManual, first.Question+" Why?"
	_, inserted, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{second}, nil, at)
	if err != nil || len(inserted) != 1 {
		t.Fatalf("second question: inserted %d, err=%v", len(inserted), err)
	}
	retry = second
	retry.ID = "another_retry"
	if _, inserted, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{retry}, nil, at); err != nil || len(inserted) != 0 {
		t.Fatalf("duplicate answer: inserted %d, err=%v", len(inserted), err)
	}
	rows, err := d.ListTodoDecisions(ctx, id, true)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected two questions, got %d, err=%v", len(rows), err)
	}
	want := map[string]string{first.ID: first.Question, second.ID: second.Question}
	for _, row := range rows {
		if row.SourceMessage != first.SourceMessage || row.Question != want[row.ID] {
			t.Fatalf("unexpected card or question for %s", row.ID)
		}
	}
}

func TestInsertTodoDecisionConcurrentLongCardRetry(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC()
	const id = "concurrent_card"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Choose", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	card := TodoDecisionRow{ID: "card", TodoID: id, Question: longCardQuestion(), Choice: "A",
		Source: DecisionCard, SourceMessage: "same:message", CreatedAt: at}
	manual := card
	manual.ID, manual.Source = "manual", DecisionManual
	type result struct {
		inserted bool
		err      error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	go func() {
		<-start
		ok, err := d.InsertTodoDecision(ctx, card)
		results <- result{ok, err}
	}()
	go func() {
		<-start
		_, rows, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{manual}, nil, at)
		results <- result{len(rows) == 1, err}
	}()
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.inserted == b.inserted {
		t.Fatalf("expected one writer to insert: %+v, %+v", a, b)
	}
	rows, err := d.ListTodoDecisions(ctx, id, true)
	if err != nil || len(rows) != 1 || rows[0].Question != card.Question || rows[0].SourceMessage != card.SourceMessage {
		t.Fatalf("expected one complete decision, got %d rows, err=%v", len(rows), err)
	}
}

func TestSetTodoDecisionSupersedesAndOwnerCancelIntentConcurrentNoDeadlock(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	base := time.Now().UTC().Truncate(time.Microsecond)
	const parentID = "todo_parent_lock"
	const childID = "todo_child_lock"
	if err := d.CreateTodo(ctx, TodoRow{ID: parentID, Title: "Parent", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	invRaw, err := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"summary":     "Finding 1",
			"next":        "Child work",
			"source":      "audit#1",
			"reported_at": base,
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": childID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: parentID, Supervisor: "owner", State: "pending_review",
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: invRaw, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: childID, Title: "Child work", PartOf: parentID, CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	for i, did := range []string{"dec_1", "dec_2"} {
		if ok, err := d.InsertTodoDecision(ctx, TodoDecisionRow{
			ID: did, TodoID: childID, Question: "Q", Choice: "C",
			Source: DecisionManual, CreatedAt: base.Add(time.Duration(i+1) * time.Second),
		}); err != nil || !ok {
			t.Fatalf("seed %s: ok=%v err=%v", did, ok, err)
		}
	}

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers*4)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			for round := range 4 {
				if idx%2 == 0 {
					sup := "dec_1"
					if round%2 == 1 {
						sup = ""
					}
					if _, _, err := d.SetTodoDecisionSupersedes(ctx, childID, "dec_2", sup, base.Add(time.Duration(10+round)*time.Second)); err != nil {
						errCh <- fmt.Errorf("supersede worker %d round %d: %w", idx, round, err)
						return
					}
				} else {
					id := fmt.Sprintf("dec_intent_%d_%d", idx, round)
					_, _, err := d.IssueOwnerCancelIntent(ctx, childID, nil, func(cur TodoRow, decisions []TodoDecisionRow, sources []TodoSupervisionRow) (TodoDecisionRow, bool, error) {
						if len(sources) != 1 || sources[0].TodoID != parentID {
							return TodoDecisionRow{}, false, fmt.Errorf("unexpected sources: %+v", sources)
						}
						at := cur.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
						for _, row := range decisions {
							if dAt := row.CreatedAt.UTC().Truncate(time.Microsecond); !at.After(dAt) {
								at = dAt.Add(time.Microsecond)
							}
						}
						return TodoDecisionRow{
							ID:            id,
							TodoID:        childID,
							Question:      "owner_cancel_intent",
							Choice:        "cancel_follow_up",
							Source:        DecisionManual,
							SourceMessage: "owner-cancel-intent:" + id + ":scope:" + strings.Repeat("a", 64),
							CreatedAt:     at,
						}, true, nil
					})
					if err != nil {
						errCh <- fmt.Errorf("issue worker %d round %d: %w", idx, round, err)
						return
					}
				}
			}
		}(i)
	}
	close(start)
	waitGroupBoundedDB(t, &wg, 10*time.Second, "concurrent supersede and owner_cancel_intent")
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestIssueOwnerCancelIntentRejectsReviewedWithLeftoverStartError(t *testing.T) {
	d, ctx := open(t), t.Context()
	base := time.Now().UTC().Truncate(time.Microsecond)
	const parentID = "todo_parent_legacy_done"
	const childID = "todo_child_legacy_done"
	if err := d.CreateTodo(ctx, TodoRow{ID: parentID, Title: "Parent", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	invRaw, _ := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"summary":     "Finding 1",
			"next":        "Child work",
			"source":      "audit#1",
			"reported_at": base,
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": childID},
		}},
	})
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: parentID, Supervisor: "owner", State: "pending_review",
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: invRaw, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	doneAt := base.Add(time.Second)
	if err := d.CreateTodo(ctx, TodoRow{
		ID: childID, Title: "Child work", PartOf: parentID,
		DoneAt: &doneAt, DoneBy: DoneByReview, StartError: "stale launch failure",
		CreatedAt: base, UpdatedAt: doneAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.IssueOwnerCancelIntent(ctx, childID, nil, func(cur TodoRow, _ []TodoDecisionRow, _ []TodoSupervisionRow) (TodoDecisionRow, bool, error) {
		return TodoDecisionRow{ID: "dec_should_not_mint", TodoID: cur.ID, Source: DecisionManual, CreatedAt: doneAt.Add(time.Second)}, true, nil
	}); !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("IssueOwnerCancelIntent on reviewed todo with leftover start_error = %v, want ErrTodoStateConflict", err)
	}
}

func TestMonotonicSupersedeStamp(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 123456789, time.UTC)
	baseTrunc := base.Truncate(time.Microsecond)
	nonUTC := time.FixedZone("UTC+8", 8*3600)

	cases := []struct {
		name         string
		at           time.Time
		curUpdatedAt time.Time
		want         time.Time
	}{
		{
			name:         "later_timestamp_truncated_to_utc_microsecond",
			at:           base.Add(5 * time.Second).In(nonUTC),
			curUpdatedAt: baseTrunc,
			want:         baseTrunc.Add(5 * time.Second),
		},
		{
			name:         "same_microsecond_clamps_plus_one_microsecond",
			at:           baseTrunc.Add(999 * time.Nanosecond),
			curUpdatedAt: baseTrunc,
			want:         baseTrunc.Add(time.Microsecond),
		},
		{
			name:         "earlier_timestamp_clamps_plus_one_microsecond",
			at:           baseTrunc.Add(-2 * time.Minute),
			curUpdatedAt: baseTrunc,
			want:         baseTrunc.Add(time.Microsecond),
		},
		{
			name:         "zero_input_with_existing_updated_at_clamps",
			at:           time.Time{},
			curUpdatedAt: baseTrunc,
			want:         baseTrunc.Add(time.Microsecond),
		},
		{
			name:         "zero_existing_updated_at_uses_input",
			at:           base.In(nonUTC),
			curUpdatedAt: time.Time{},
			want:         baseTrunc,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := monotonicSupersedeStamp(tc.at, tc.curUpdatedAt)
			if !got.Equal(tc.want) || got.Location() != time.UTC {
				t.Fatalf("monotonicSupersedeStamp(%v, %v) = %v (%s), want %v (UTC)", tc.at, tc.curUpdatedAt, got, got.Location(), tc.want)
			}
		})
	}
}

func TestSetTodoDecisionSupersedesReturnsPersistedUpdatedAt(t *testing.T) {
	d, ctx := open(t), t.Context()
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	const todoID = "todo_supersede_stamp"
	if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Supersede stamp", CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	for i, did := range []string{"dec_1", "dec_2"} {
		if ok, err := d.InsertTodoDecision(ctx, TodoDecisionRow{
			ID: did, TodoID: todoID, Question: "Q", Choice: "C",
			Source: DecisionManual, CreatedAt: base.Add(time.Duration(i+1) * time.Second),
		}); err != nil || !ok {
			t.Fatalf("seed %s: ok=%v err=%v", did, ok, err)
		}
	}

	// 1. Forward timestamp: returned updated_at equals truncated input and matches stored row.
	forwardAt := base.Add(10 * time.Second).Add(789 * time.Nanosecond)
	got, updatedAt, err := d.SetTodoDecisionSupersedes(ctx, todoID, "dec_2", "dec_1", forwardAt)
	if err != nil || got.SupersedesID != "dec_1" {
		t.Fatalf("forward supersede: got=%+v err=%v", got, err)
	}
	want1 := forwardAt.UTC().Truncate(time.Microsecond)
	if !updatedAt.Equal(want1) {
		t.Fatalf("forward returned updatedAt = %v, want %v", updatedAt, want1)
	}
	row1, err := d.GetTodo(ctx, todoID)
	if err != nil || !row1.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("forward persisted updated_at = %v (err=%v), want %v", row1, err, updatedAt)
	}

	// 2. Same-microsecond input: clamped to prev + 1us and returned identically.
	got2, updatedAt2, err := d.SetTodoDecisionSupersedes(ctx, todoID, "dec_2", "", want1)
	if err != nil || got2.SupersedesID != "" {
		t.Fatalf("same-microsecond clear: got=%+v err=%v", got2, err)
	}
	want2 := want1.Add(time.Microsecond)
	if !updatedAt2.Equal(want2) {
		t.Fatalf("same-microsecond returned updatedAt = %v, want %v", updatedAt2, want2)
	}
	row2, err := d.GetTodo(ctx, todoID)
	if err != nil || !row2.UpdatedAt.Equal(updatedAt2) {
		t.Fatalf("same-microsecond persisted updated_at = %v (err=%v), want %v", row2, err, updatedAt2)
	}

	// 3. Rolled-back timestamp (< prev): clamped to prev + 1us and returned identically.
	got3, updatedAt3, err := d.SetTodoDecisionSupersedes(ctx, todoID, "dec_2", "dec_1", base.Add(-time.Minute))
	if err != nil || got3.SupersedesID != "dec_1" {
		t.Fatalf("rollback supersede: got=%+v err=%v", got3, err)
	}
	want3 := want2.Add(time.Microsecond)
	if !updatedAt3.Equal(want3) {
		t.Fatalf("rollback returned updatedAt = %v, want %v", updatedAt3, want3)
	}
	row3, err := d.GetTodo(ctx, todoID)
	if err != nil || !row3.UpdatedAt.Equal(updatedAt3) {
		t.Fatalf("rollback persisted updated_at = %v (err=%v), want %v", row3, err, updatedAt3)
	}
}
