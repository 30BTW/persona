package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func readExam(t *testing.T, a *app, raw string) examPlan {
	t.Helper()
	result, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	var plan examPlan
	if err := json.Unmarshal([]byte(result), &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func examAnswerArgs(t *testing.T, q examQuestion) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"card": q.Card, "revision": q.Revision})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestExamRehearsalKeepsAnswersSeparateAndDoesNotGrade(t *testing.T) {
	a := examLearner(t)
	if err := saveState(a.path, a.st); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	const request = `{"exam_date":"2026-11-27","topics":["Physics","Geometry"],"rehearse":10,"minutes":1,"seconds_per_answer":60}`
	p := readExam(t, a, request)
	if len(p.Questions) != 3 || p.Questions[0].Topic != "Physics" || p.Questions[1].Topic != "Geometry" {
		t.Fatal(p.Questions)
	}
	if again := readExam(t, a, request); !slices.Equal(again.Questions, p.Questions) {
		t.Fatal("unstable rehearsal")
	}
	encoded, _ := json.Marshal(p)
	if strings.Contains(string(encoded), "Private") || strings.Contains(string(encoded), "exam-e") || strings.Contains(string(encoded), "exam-a") {
		t.Fatal("answer, source or unrelated question exposed")
	}
	first := p.Questions[0]
	if first.Prompt != "Question exam-d" || len(first.Revision) != 64 || first.Reason != "new" {
		t.Fatal(first)
	}
	args := examAnswerArgs(t, first)
	answer, err := a.callTool(t.Context(), "study_exam_answer", args)
	if err != nil || !strings.Contains(answer, "Private answer exam-d") || strings.Contains(answer, "Private material") || strings.Contains(answer, "exam-b") {
		t.Fatal(answer, err)
	}
	if after, err := os.ReadFile(a.path); err != nil || string(before) != string(after) || len(a.st.Reviews) != 0 || len(a.st.Attempts) != 0 {
		t.Fatal("answer lookup changed saved reviews")
	}
	wrong := first
	wrong.Card = p.Questions[1].Card
	if out, err := a.callTool(t.Context(), "study_exam_answer", examAnswerArgs(t, wrong)); err == nil || out != "" {
		t.Fatal("accepted another question's revision")
	}
	for _, field := range []string{"question", "answer", "topic", "suspended", "removed"} {
		t.Run(field, func(t *testing.T) {
			card := a.st.Cards[first.Card]
			original := *card
			defer func() { a.st.Cards[first.Card] = &original }()
			switch field {
			case "question":
				card.Front = "Edited"
			case "answer":
				card.Back = "New answer"
			case "topic":
				card.Topic = "Other topic"
			case "suspended":
				card.Suspended = true
			case "removed":
				delete(a.st.Cards, first.Card)
			}
			if out, err := a.callTool(t.Context(), "study_exam_answer", args); err == nil || out != "" || strings.Contains(err.Error(), "Private") {
				t.Fatal("accepted a stale question", out, err)
			}
		})
	}
}

func TestExamRehearsalBalancesTopicsAndPrioritizesGaps(t *testing.T) {
	a := examLearner(t)
	for i, topic := range []string{"Geometry", "Geometry", "Physics"} {
		c := dueCard("due-"+string(rune('a'+i)), t0.Add(time.Duration(i-4)*time.Hour))
		c.Topic = topic
		c.Front = "Front " + c.ID
		c.Back = "Answer"
		a.st.Cards[c.ID] = c
	}
	p := readExam(t, a, `{"exam_date":"2026-11-27","topics":["Geometry","Physics"],"rehearse":4,"minutes":1,"seconds_per_answer":60}`)
	var order []string
	for _, q := range p.Questions {
		order = append(order, q.Card)
	}
	// The oldest question was already covered. The next overdue card
	// from each topic comes first, followed by a new card from each.
	if !slices.Equal(order, []string{"due-b", "due-c", "exam-b", "exam-d"}) || p.Questions[0].Reason != "missed_review" {
		t.Fatal(order, p.Questions)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := a.callTool(ctx, "study_exam_answer", examAnswerArgs(t, p.Questions[0])); !errors.Is(err, context.Canceled) || out != "" {
		t.Fatal(out, err)
	}
}
