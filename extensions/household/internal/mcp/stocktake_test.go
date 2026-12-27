package mcp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func countArgs(t *testing.T, counts []rules.StockCount, revision string, selected ...string) wire.MCPToolArguments {
	t.Helper()
	fields := map[string]any{"counts": counts}
	if revision != "" {
		fields["revision"], fields["selected_ids"] = revision, selected
	}
	raw, err := json.Marshal(map[string]any{"stocktake": fields})
	if err != nil {
		t.Fatal(err)
	}
	return wire.MCPToolArguments(raw)
}

func countItem(t *testing.T, h *ExtHandler, name string, qty *float64) string {
	t.Helper()
	var id string
	err := h.st.Update(func(b *kernel.Base, now time.Time) error {
		v := map[string]any{"unit": "kg", "note": "private note", "daily": 0.1}
		if qty != nil {
			v["qty"] = *qty
			v["counted"] = string(model.DayOf(now, h.loc).Add(-2))
		}
		item, err := ops.Save(b, kernel.EntityInput{Type: model.TItem, Title: &name, Values: v}, now, h.loc)
		if err == nil {
			id = item.ID
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Quantities on the wire are units, while the domain keeps thousandths.
type countWireRow struct {
	Count    *float64 `json:"count"`
	Recorded *float64 `json:"recorded_quantity"`
	Estimate *float64 `json:"estimated_today"`
}
type countWireReport struct {
	Date      model.Day      `json:"date"`
	First     int            `json:"first_counts"`
	CanRecord int            `json:"recordable"`
	Matched   int            `json:"matched"`
	Revision  string         `json:"revision"`
	Rows      []countWireRow `json:"rows"`
}

func previewCounts(t *testing.T, h *ExtHandler, counts []rules.StockCount) countWireReport {
	t.Helper()
	args := countArgs(t, counts, "")
	out, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_status", Args: args})
	if err != nil {
		t.Fatal(err)
	}
	text := out.(wire.MCPToolCallResult).Text
	var report countWireReport
	if json.Unmarshal([]byte(text), &report) != nil || strings.Contains(text, "private note") {
		t.Fatal(text)
	}
	return report
}

func TestCountSelectionSurvivesReopenAndReplayButNeverReceivesPurchases(t *testing.T) {
	h, dir, notifications := newTestHandler(t, false)
	previous := 1.2
	first := countItem(t, h, "Flour {date}", &previous)
	next := countItem(t, h, "Beans", nil)
	ignored := countItem(t, h, "Other item", &previous)
	counts := []rules.StockCount{
		{ID: first, Unit: "kg", Quantity: 0.875}, {ID: next, Unit: "kg", Quantity: 0}, {ID: ignored, Unit: "kg", Quantity: 10},
	}
	report := previewCounts(t, h, counts)
	if report.CanRecord != 3 || report.First != 1 || report.Rows[0].Estimate == nil || *report.Rows[0].Estimate != 1 {
		t.Fatal(report)
	}
	args := countArgs(t, counts, report.Revision, next, first)
	describe := wire.MCPToolCallParams{Contribution: "household_save", Args: args}
	if _, err := callExt(t, h, "call", describe); err == nil {
		t.Fatal("write through read channel")
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		h.WithLocale(lang)
		out, err := callExt(t, h, "describe", describe)
		if err != nil {
			t.Fatal(err)
		}
		text := out.(wire.MCPToolDescribeResult).Summary
		for _, want := range []string{string(report.Date), first, next, "Flour {date}", "Beans", "1 kg", "0.875 kg", "0 kg",
			model.MealText(lang, "stocktake_untracked"), model.MealText(lang, "stocktake_effect")} {
			if !strings.Contains(text, want) {
				t.Fatal(lang, want, text)
			}
		}
		if strings.Contains(text, "private note") || strings.Contains(text, "Other item") || strings.Contains(text, "10 kg") {
			t.Fatal("approval revealed an unselected count", text)
		}
	}
	if notifications.Load() != 0 || previewCounts(t, h, counts).Revision != report.Revision {
		t.Fatal("preview wrote data")
	}
	params := wire.MCPToolDoParams{RequestID: "counts-1", Contribution: "household_save", Args: args}
	saved, err := callExt(t, h, "do", params)
	if err != nil || notifications.Load() != 1 {
		t.Fatal(err)
	}
	var receipt struct {
		Recorded []countWireRow `json:"recorded"`
	}
	original := saved.(wire.MCPToolCallResult).Text
	if err := json.Unmarshal([]byte(original), &receipt); err != nil || len(receipt.Recorded) != 2 || receipt.Recorded[0].Count == nil || *receipt.Recorded[0].Count != 0.875 || receipt.Recorded[1].Count == nil || *receipt.Recorded[1].Count != 0 {
		t.Fatal("receipt changed the submitted quantities", original, err)
	}
	reopened := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { notifications.Add(1) })
	again, err := callExt(t, reopened, "do", params)
	if err != nil || again.(wire.MCPToolCallResult).Text != original || notifications.Load() != 1 {
		t.Fatal("incorrect persistent replay", err)
	}
	duplicate := strings.Replace(string(args), `"quantity":0.875`, `"quantity":7,"quantity":0.875`, 1)
	params.Args = wire.MCPToolArguments(duplicate)
	if _, err := callExt(t, reopened, "do", params); extCode(err) != "invalid_params" {
		t.Fatal("duplicate hit a canonical receipt", err)
	}
	params.Args = args
	params.RequestID = "counts-2"
	if _, err := callExt(t, reopened, "do", params); extCode(err) != "conflict" {
		t.Fatal("stale save", err)
	}
	fresh := previewCounts(t, reopened, counts)
	if fresh.Matched != 2 || fresh.CanRecord != 1 || fresh.Rows[0].Recorded == nil || *fresh.Rows[0].Recorded != 0.875 || fresh.Rows[2].Recorded == nil || *fresh.Rows[2].Recorded != 1.2 ||
		notifications.Load() != 1 {
		t.Fatal("selected records or notifications changed twice", fresh)
	}
}

func TestStocktakeRejectsAmbiguousAndMixedWritesBeforeApproval(t *testing.T) {
	h, _, notifications := newTestHandler(t, false)
	id := countItem(t, h, "Grain", nil)
	counts := []rules.StockCount{{ID: id, Unit: "kg", Quantity: 3}}
	r := previewCounts(t, h, counts)
	raw := string(countArgs(t, counts, r.Revision, id))
	cases := []string{
		strings.Replace(raw, `"stocktake"`, `"Stocktake"`, 1),
		strings.Replace(raw, `"stocktake"`, `"title":"Other","stocktake"`, 1),
		strings.Replace(raw, `"stocktake"`, `"roster":{},"stocktake"`, 1),
		strings.Replace(raw, `"stocktake"`, `"values":{"qty":0},"stocktake"`, 1),
		strings.Replace(raw, `"stocktake"`, `"stocktake":{},"stocktake"`, 1),
		strings.Replace(raw, `"unit":"kg"`, `"unit":null`, 1),
		strings.Replace(raw, `"item_id"`, `"Item_ID"`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":7,"quantity":3`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":null`, 1),
		strings.Replace(raw, `"quantity":3`, `"Quantity":3`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":1e-99`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":0.0001`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":"3"`, 1),
		strings.Replace(raw, `"quantity":3`, `"quantity":1000001`, 1),
		string(countArgs(t, counts, r.Revision, id, id)), string(countArgs(t, counts, r.Revision, "other")),
		string(countArgs(t, counts, "")),
	}
	for i, bad := range cases {
		if bad == raw {
			t.Fatal("test input was not altered", i)
		}
		req := wire.MCPToolCallParams{Contribution: "household_save", Args: wire.MCPToolArguments(bad)}
		if _, err := callExt(t, h, "describe", req); err == nil {
			t.Fatal("described invalid selection", i)
		}
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: req.Contribution, Args: req.Args, RequestID: "same-count-id"}); err == nil {
			t.Fatal("saved invalid selection", i)
		}
	}
	if notifications.Load() != 0 || previewCounts(t, h, counts).Revision != r.Revision {
		t.Fatal("rejections changed data")
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_save", Args: wire.MCPToolArguments(raw), RequestID: "same-count-id"}); err != nil {
		t.Fatal("rejected input poisoned receipt ID", err)
	}
}

func TestStocktakeNeverTruncatesAnApproval(t *testing.T) {
	h, _, _ := newTestHandler(t, false)
	var counts []rules.StockCount
	var ids []string
	for i := range rules.MaxStockCorrections {
		id := countItem(t, h, strings.Repeat("a", 180)+strconv.Itoa(i), nil)
		counts = append(counts, rules.StockCount{ID: id, Unit: "kg", Quantity: 1})
		ids = append(ids, id)
	}
	r := previewCounts(t, h, counts)
	req := wire.MCPToolCallParams{Contribution: "household_save", Args: countArgs(t, counts, r.Revision, ids...)}
	if _, err := callExt(t, h, "describe", req); extCode(err) != "conflict" {
		t.Fatal("approval truncated", err)
	}
	req.Args = countArgs(t, counts, r.Revision, ids[0])
	if _, err := callExt(t, h, "describe", req); err != nil {
		t.Fatal("short approval rejected", err)
	}
}

func TestStocktakeStdioAndReceiptBoundaries(t *testing.T) {
	s := start(t, seeded(t, false))
	defer s.finish()
	id := asStr(t, get(t, s.done("household_save", `{"type":"item","title":"New"}`), "record", "id"))
	inputs := fmt.Sprintf(`[{"item_id":%q,"quantity":0}]`, id)
	r := s.done("household_status", `{"stocktake":{"counts":`+inputs+`}}`)
	if get(t, r, "first_counts") != 1.0 {
		t.Fatal(r)
	}
	args := fmt.Sprintf(`{"stocktake":{"counts":%s,"selected_ids":[%q],"revision":%q}}`, inputs, id, get(t, r, "revision"))
	s.failed("household_status", args)
	saved := s.done("household_save", args)
	if get(t, saved, "recorded", 0, "count") != 0.0 {
		t.Fatal(saved)
	}
	s.failed("household_save", args)
}
