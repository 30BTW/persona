package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func groceryJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func groceryConnector(t *testing.T, a *app, name string, fields map[string]any) string {
	t.Helper()
	reply, err := a.connector(t.Context(), "tools.call", groceryJSON(t, map[string]any{
		"name": name, "args": fields, "contribution": "mealie",
	}))
	if err != nil {
		t.Fatal(err)
	}
	text := reply.(map[string]any)["text"].(string)
	if !json.Valid([]byte(text)) || len(text) > maxGroceryResultBytes || strings.Contains(text, "private") || strings.Contains(text, testToken) {
		t.Fatal("invalid, unbounded or private result")
	}
	return text
}

func TestPantryConnectorRechecksTheExactRecipesWithoutTransmittingCounts(t *testing.T) {
	recipes := pantryFoods()
	a, reads := groceryApp(t, func(_ *app, n int, slug string, w http.ResponseWriter) {
		i := (n - 1) % 2
		if slug != recipes[i].Slug {
			t.Error("unexpected recipe slug", slug)
		}
		_ = json.NewEncoder(w).Encode(recipes[i])
	})
	choices := []map[string]any{{"slug": "meal-1"}, {"slug": "meal-2", "batches": 1}}
	raw := groceryConnector(t, a, groceryTool, map[string]any{"recipes": choices})
	var list groceryReport
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list.Rows) != 6 || list.Rows[0].Number != 1 ||
		!list.Rows[0].CanCount || list.Rows[4].CanCount || list.Rows[5].CanCount {
		t.Fatal(err, raw)
	}
	reviewed := map[string]any{"recipes": []map[string]any{{"slug": "meal-1", "batches": 1}, {"slug": "meal-2"}},
		"revision": list.Revision, "section": "all"}
	args := map[string]any{"checklist": reviewed, "on_hand": []map[string]any{
		{"row": 1, "unit": "g", "quantity": "123.456"}, {"row": 4, "quantity": "1/2"},
	}}
	answer := groceryConnector(t, a, pantryTool, args)
	var balance pantryReport
	if err := json.Unmarshal([]byte(answer), &balance); err != nil || len(balance.Rows) != 6 || balance.SourceRevision != list.Revision ||
		balance.Rows[0].Needed != "26.544" || balance.Rows[0].Number != 1 || balance.Rows[3].Needed != "0.5" ||
		balance.Rows[1].State != "unchecked" || balance.Rows[5].State != "manual" || balance.Checked != 2 {
		t.Fatal(err, answer)
	}
	if reads.Load() != 8 {
		t.Fatal("unexpected requests", reads.Load())
	}
	if _, err := a.connector(t.Context(), "actions.describe", groceryJSON(t, map[string]any{
		"name": pantryTool, "args": args,
	})); err == nil {
		t.Fatal("balance exposed as write")
	}
	if reads.Load() != 8 || a.status()["last_sync"] == nil {
		t.Fatal(reads.Load(), a.status())
	}
}

func TestPantryConnectorKeepsNumberingAcrossBothPageTypes(t *testing.T) {
	rows := make([]groceryIngredient, groceryPageSize+5)
	for i := range rows {
		rows[i] = measured(groceryFood(i+1, fmt.Sprintf("item-%02d", i)), nil, "1")
	}
	dish := groceryTestRecipe(1, "4", rows...)
	a, reads := groceryApp(t, func(_ *app, _ int, _ string, w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(dish) })
	var first, last groceryReport
	query := map[string]any{"recipes": []map[string]any{{"slug": "meal-1"}}}
	if err := json.Unmarshal([]byte(groceryConnector(t, a, groceryTool, query)), &first); err != nil {
		t.Fatal(err)
	}
	query["recipes"] = []map[string]any{{"slug": "meal-1", "batches": 1}}
	query["revision"], query["offset"] = first.Revision, first.Next
	if err := json.Unmarshal([]byte(groceryConnector(t, a, groceryTool, query)), &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Rows) != 5 || last.Rows[4].Number != len(rows) {
		t.Fatal(last)
	}
	delete(query, "offset")
	args := map[string]any{"checklist": query, "on_hand": []pantryCount{{Row: last.Rows[4].Number, Quantity: "3/4"}}}
	var current, tail pantryReport
	if err := json.Unmarshal([]byte(groceryConnector(t, a, pantryTool, args)), &current); err != nil {
		t.Fatal(err)
	}
	if current.Short != 1 || current.Next == 0 {
		t.Fatal("earlier page lost the later count", current)
	}
	args["offset"], args["revision"] = current.Next, current.Revision
	args["on_hand"] = []pantryCount{{Row: len(rows), Quantity: "0.75"}}
	if err := json.Unmarshal([]byte(groceryConnector(t, a, pantryTool, args)), &tail); err != nil {
		t.Fatal(err)
	}
	if len(tail.Rows) != 5 || tail.Rows[4].Needed != "0.25" || tail.Next != 0 || tail.Checked != 1 || reads.Load() != 4 {
		t.Fatal(tail)
	}
	args["on_hand"] = []pantryCount{{Row: len(rows), Quantity: "0.76"}}
	if text, err := a.callTool(t.Context(), pantryTool, groceryJSON(t, args)); !errors.Is(err, errPantryChanged) || text != "" {
		t.Fatal("changed observation kept prior page", err)
	}
}

func TestPantryRejectsAmbiguousCountsBeforeNetwork(t *testing.T) {
	a, reads := groceryApp(t, func(_ *app, _ int, _ string, w http.ResponseWriter) { w.WriteHeader(500) })
	source := fmt.Sprintf(`{"recipes":[{"slug":"meal-1"}],"revision":%q}`, strings.Repeat("a", 64))
	for _, row := range []string{
		`null`, `{}`, `{"row":0,"quantity":"1"}`, `{"row":1,"quantity":1}`,
		`{"row":1,"quantity":"-1"}`, `{"row":1,"quantity":"0/0"}`, `{"row":1,"quantity":"1000000.1"}`,
		`{"row":1,"quantity":"2e100"}`, `{"row":1,"quantity":"1.0000001"}`,
		`{"row":1,"quantity":"1","unit":null}`, `{"row":1,"quantity":"1","unit":""}`,
		`{"row":1,"quantity":"1","unit":" kg"}`, `{"row":1,"quantity":"1","unit":"\u202ekg"}`,
		`{"row":1,"row":2,"quantity":"1"}`, `{"row":1,"quantity":"1","Quantity":"2"}`,
		`{"Row":1,"quantity":"0"}`, `{"row":1,"quantity":"1","ingredient_id":"private"}`,
		`{"row":1,"quantity":"1"},{"row":1,"quantity":"2"}`,
	} {
		arg := fmt.Sprintf(`{"checklist":%s,"on_hand":[%s]}`, source, row)
		if text, err := a.callTool(t.Context(), pantryTool, json.RawMessage(arg)); !errors.Is(err, errPantryInput) || text != "" {
			t.Fatal("bad quantity reached selection", row, err)
		}
	}
	for _, arg := range []string{
		`{"checklist":{"recipes":[{"slug":"meal-1"}]},"on_hand":[{"row":1,"quantity":"0"}]}`,
		fmt.Sprintf(`{"checklist":%s,"on_hand":[]}`, source),
		fmt.Sprintf(`{"checklist":%s,"on_hand":[{"row":1,"quantity":"0"}],"offset":1}`, source),
		fmt.Sprintf(`{"checklist":%s,"on_hand":[{"row":1,"quantity":"0"}],"revision":"x"}`, source),
		fmt.Sprintf(`{"checklist":%s,"on_hand":[{"row":1,"quantity":"0"}]}`, strings.Replace(source, "{", `{"offset":0,`, 1)),
		fmt.Sprintf(`{"checklist":%s,"on_hand":[{"row":1,"quantity":"0"}]}`, strings.Replace(source, "{", `{"section":"review",`, 1)),
	} {
		if _, err := a.callTool(t.Context(), pantryTool, json.RawMessage(arg)); !errors.Is(err, errPantryInput) {
			t.Fatal(arg, err)
		}
	}
	if reads.Load() != 0 {
		t.Fatal("invalid observations were transmitted")
	}
}

func TestPantryClippedLabelsAndDiscovery(t *testing.T) {
	lines := []groceryIngredient{
		measured(groceryFood(1, strings.Repeat("a", 101)), nil, "1"),
		measured(groceryFood(2, "short"), groceryFood(3, strings.Repeat("u", 61)), "1"),
		measured(groceryFood(4, "other"), nil, "1"),
	}
	lines[2].Note = strings.Repeat("x", 161)
	recipes := []groceryRecipe{groceryTestRecipe(1, "2", lines...)}
	list := mustGroceries(t, recipes, groceryRequestFor(recipes))
	for _, row := range list.Rows {
		if row.CanCount {
			t.Fatal("a shortened identity was eligible", row)
		}
	}
	a := newApp()
	for _, method := range []string{"tools.list", "actions.list"} {
		reply, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		all := reply.(map[string]any)["tools"].([]tool)
		i := slices.IndexFunc(all, func(v tool) bool { return v.Name == pantryTool })
		if (i >= 0) != (method == "tools.list") {
			t.Fatal("incorrect permission", method)
		}
	}
}
