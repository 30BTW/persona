package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMenuRequiresLocalizedApprovalAndReplaysAfterRestart(t *testing.T) {
	h, dir, changes := newTestHandler(t, false)
	ids := seedMenu(t, h)
	sheet := readMenu(t, h, fmt.Sprintf(`{"recipe_id":%q}`, ids.recipe))
	if _, err := mealWrite(t, h, "do", setAmountArgs(ids, sheet.Revision, .125), "amounts"); err != nil {
		t.Fatal(err)
	}
	menu := fmt.Sprintf(`{"slots":[{"date":%q,"slot":"breakfast"},{"date":%q,"slot":"dinner"},{"date":%q,"slot":"lunch"}],"max_per_recipe":2,"recipe_ids":[%q]}`, today(), today(), today().Add(1), ids.recipe)
	raw := fmt.Sprintf(`{"menu":%s}`, menu)
	result, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_meal_suggest", Args: wire.MCPToolArguments(raw)})
	if err != nil {
		t.Fatal(err)
	}
	text := result.(wire.MCPToolCallResult).Text
	var preview struct {
		CanSave   bool   `json:"can_save"`
		Revision  string `json:"revision"`
		Proposals []struct {
			Recipe string `json:"recipe"`
		} `json:"proposals"`
	}
	if err := json.Unmarshal([]byte(text), &preview); err != nil || !preview.CanSave || len(preview.Proposals) != 2 || strings.Contains(text, "Private") {
		t.Fatal(err, text)
	}
	write := fmt.Sprintf(`{"action":"schedule","menu":%s,"revision":%q}`, menu, preview.Revision)
	if _, err := mealWrite(t, h, "call", write, ""); err == nil {
		t.Fatal("saved through read method")
	}
	for _, tc := range []struct{ locale, dinner, lunch string }{{"en", "Dinner", "Lunch"}, {"ja", "夕食", "昼食"}, {"zh-Hans", "晚餐", "午餐"}} {
		h.WithLocale(tc.locale)
		summary, err := mealWrite(t, h, "describe", write, "")
		if err != nil || !strings.Contains(summary, tc.dinner) || !strings.Contains(summary, tc.lunch) ||
			!strings.Contains(summary, string(today().Add(1))) || strings.Count(summary, "Meal {date}") != 2 ||
			strings.Contains(summary, "Private") || !strings.Contains(summary, "1") {
			t.Fatal(summary, err)
		}
	}
	if changes.Load() != 1 {
		t.Fatal("description changed the schedule")
	}
	receipt, err := mealWrite(t, h, "do", write, "menu-1")
	var saved ops.MenuResult
	if err != nil || json.Unmarshal([]byte(receipt), &saved) != nil || len(saved.Added) != 2 || saved.Skipped != 1 {
		t.Fatal(receipt, err)
	}
	h2 := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { changes.Add(1) })
	if again, err := mealWrite(t, h2, "do", write, "menu-1"); err != nil || again != receipt {
		t.Fatal(again, err)
	}
	if _, err := mealWrite(t, h2, "do", write, "menu-2"); extCode(err) != "conflict" {
		t.Fatal(err)
	}
	if changes.Load() != 2 {
		t.Fatal("unexpected notifications")
	}
	if err := h2.st.View(func(b *kernel.Base) error {
		home := model.Load(space(b), shanghai)
		if len(home.Meals) != 3 || home.Items[0].Qty != .5 || len(home.Buys) > 0 {
			t.Fatal(home)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMenuStdioRejectsMixedInputsAndLeavesNoDraft(t *testing.T) {
	s := start(t, store.Open(t.TempDir()))
	defer s.finish()
	slot := fmt.Sprintf(`{"date":%q,"slot":"dinner"}`, today())
	menu := fmt.Sprintf(`{"slots":[%s]}`, slot)
	for _, bad := range []string{
		`{"menu":null}`, `{"menu":{"slots":[]}}`, `{"menu":{"slots":[{}]}}`,
		`{"menu":{"slots":[{"slot":"lunch","slot":"dinner","date":"2028-01-03"}]}}`,
		`{"menu":{"Slot":[]}}`, `{"menu":{"slots":[` + slot + `],"max_minutes":0}}`,
		`{"menu":{"slots":[` + slot + `],"max_per_recipe":0}}`, `{"menu":{"slots":[` + slot + `],"recipe_ids":[]}}`,
		`{"menu":{"slots":[` + slot + `],"max_minutes":30,"max_minutes":15}}`,
		`{"menu":` + menu + `,"days":1}`, `{"menu":` + menu + `,"limit":0}`, `{"menu":` + menu + `,"meal_id":"id"}`,
	} {
		s.failed("household_meal_suggest", bad)
	}
	out := s.done("household_meal_suggest", `{"menu":`+menu+`}`)
	b, _ := json.Marshal(out)
	var read rules.Menu
	if err := json.Unmarshal(b, &read); err != nil || read.CanSave || len(read.Gaps) != 1 || read.Gaps[0].Reason != "no_eligible_recipe" {
		t.Fatal(err, out)
	}
	for _, bad := range []string{
		`"action":"schedule"`, `"action":"schedule","menu":` + menu, `"action":"shop","menu":` + menu + `,"days":1`,
		`"action":"schedule","menu":` + menu + `,"meal_id":"other"`,
	} {
		s.failed(mealUpdate, fmt.Sprintf(`{%s,"revision":%q}`, bad, read.Revision))
	}
}

func TestMenuStdioPersistsOnlyTheSelectedMeals(t *testing.T) {
	h, dir, _ := newTestHandler(t, false)
	ids := seedMenu(t, h)
	initial := readMenu(t, h, fmt.Sprintf(`{"recipe_id":%q}`, ids.recipe))
	if _, err := mealWrite(t, h, "do", setAmountArgs(ids, initial.Revision, .125), "set-stdio"); err != nil {
		t.Fatal(err)
	}
	s := start(t, store.Open(dir))
	defer s.finish()
	options := fmt.Sprintf(`{"slots":[{"date":%q,"slot":"snack"}]}`, today())
	out := s.done("household_meal_suggest", `{"menu":`+options+`}`)
	raw, _ := json.Marshal(out)
	var p struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf(`{"action":"schedule","revision":%q,"menu":%s}`, p.Revision, options)
	saved := s.done(mealUpdate, input)
	data, _ := json.Marshal(saved)
	var result ops.MenuResult
	if err := json.Unmarshal(data, &result); err != nil || len(result.Added) != 1 || result.Added[0].RecipeID != ids.recipe {
		t.Fatal(saved, err)
	}
	s.failed(mealUpdate, input)
	if err := h.st.View(func(b *kernel.Base) error {
		home := model.Load(space(b), shanghai)
		if len(home.Meals) != 2 || home.Meals[1].Slot != model.Slots[3] || home.Items[0].Qty != .5 {
			t.Fatal(home)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMenuApprovalNeverHidesOrTruncatesRows(t *testing.T) {
	summary := ops.MenuResult{Skipped: 2, Unscheduled: 1, SearchLimited: true}
	for i := range rules.MaxMenuSlots {
		summary.Added = append(summary.Added, ops.ScheduledMeal{MenuSlot: rules.MenuSlot{Date: today().Add(i), Slot: "lunch"}, Recipe: "Line\nwith a second line"})
	}
	text, err := mealSummary("en", summary)
	if err != nil || strings.Count(text, "• ") != rules.MaxMenuSlots || strings.Contains(text, "Line\n") ||
		!strings.Contains(text, "undated") || !strings.Contains(text, "some menu") || !strings.Contains(text, "2 meal times") {
		t.Fatal(text, err)
	}
	for i := range summary.Added {
		summary.Added[i].Recipe = strings.Repeat("\n", 200)
	}
	if text, err := mealSummary("en", summary); err == nil || text != "" {
		t.Fatal("approval left out meal details")
	}
}
