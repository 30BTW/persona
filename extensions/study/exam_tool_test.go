package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExamToolsUseOnlyReadConnectorMethods(t *testing.T) {
	a := examLearner(t)
	for _, name := range []string{"study_exam_plan", "study_exam_answer"} {
		for _, method := range []string{"tools.list", "actions.list"} {
			out, err := a.connector(t.Context(), method, nil)
			if err != nil {
				t.Fatal(err)
			}
			entries := out.(map[string]any)["tools"].([]tool)
			i := slices.IndexFunc(entries, func(tool tool) bool { return tool.Name == name })
			if (i >= 0) != (method == "tools.list") {
				t.Fatalf("%s on %s", name, method)
			}
			if i >= 0 {
				schema := entries[i].InputSchema
				if schema["additionalProperties"] != false || len(schema["required"].([]string)) != 2 {
					t.Fatal(schema)
				}
			}
		}
		for _, method := range []string{"actions.describe", "actions.do"} {
			if _, err := a.connector(t.Context(), method, json.RawMessage(fmt.Sprintf(`{"name":%q,"args":{},"request_id":"exam-1"}`, name))); err == nil {
				t.Fatal(method, name)
			}
		}
	}
	call := func(name string, args json.RawMessage) string {
		t.Helper()
		raw := json.RawMessage(fmt.Sprintf(`{"name":%q,"contribution":"study","args":%s}`, name, args))
		out, err := a.connector(t.Context(), "tools.call", raw)
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["text"].(string)
	}
	text := call("study_exam_plan", json.RawMessage(`{"exam_date":"2026-11-28","topics":["Physics"],"rehearse":1}`))
	var p examPlan
	if err := json.Unmarshal([]byte(text), &p); err != nil || len(p.Questions) != 1 || strings.Contains(text, "Private") {
		t.Fatal(err, text)
	}
	answer := call("study_exam_answer", examAnswerArgs(t, p.Questions[0]))
	if !strings.Contains(answer, "Private answer exam-d") || !strings.Contains(answer, `"graded":false`) {
		t.Fatal(answer)
	}
}

func TestExamBoundsPracticeWithoutCuttingQuestions(t *testing.T) {
	a := examLearner(t)
	a.st.Cards = map[string]*Card{}
	for i := range 10 {
		id := fmt.Sprint(i)
		a.st.Cards[id] = &Card{ID: id, Topic: "Geometry", Front: strings.Repeat("<", maxFront), Back: "Secret", Created: t0.Add(-time.Hour)}
	}
	text, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(`{"exam_date":"2026-12-24","topics":["Geometry"],"rehearse":10}`))
	var r examPlan
	if err != nil || json.Unmarshal([]byte(text), &r) != nil || len(text) > 32<<10 || len(r.Days) != 28 || len(r.Questions) == 0 || !r.PracticeLimited {
		t.Fatal(err, len(text), len(r.Questions))
	}
	for _, q := range r.Questions {
		if q.Prompt != strings.Repeat("<", maxFront) {
			t.Fatal("truncated question")
		}
	}
	for _, bad := range []string{`{}`, `{"card":"1","revision":null}`, `{"card":"1","revision":"broken"}`,
		`{"card":"1","card":"2","revision":"broken"}`, `{"card":"1","revision":"broken","unknown":1}`} {
		if text, err := a.callTool(t.Context(), "study_exam_answer", json.RawMessage(bad)); err == nil || text != "" {
			t.Fatal("accepted", bad)
		}
	}
}
