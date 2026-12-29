package mcp

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func callAt(t *testing.T, st *store.Store, bf *budget.File, at time.Time, line string) map[string]any {
	t.Helper()
	var out strings.Builder
	err := Serve(context.Background(), strings.NewReader(line), &out, st, bf, loc, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out.String()), &res); err != nil {
		t.Fatalf("answer %q: %v", out.String(), err)
	}
	return res
}

func budgetRows(t *testing.T, res map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	result := res["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("budget_status failed: %v", result)
	}
	report := result["structuredContent"].(map[string]any)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(toolText(t, res)), &decoded); err != nil || !reflect.DeepEqual(decoded, report) {
		t.Fatalf("budget representations disagree: %v", res)
	}
	raw := report["budgets"].([]any)
	rows := make([]map[string]any, len(raw))
	for i, r := range raw {
		rows[i] = r.(map[string]any)
	}
	return report, rows
}

func TestBudgetStatusForecastContractKeepsLegacyFields(t *testing.T) {
	st, bf := fixture(t)
	for _, b := range []budget.Budget{
		{Span: budget.Daily, Limit: 1200},
		{Span: budget.Weekly, Model: "alpha", Limit: 1500},
		{Span: budget.Daily, Model: "alpha", Limit: 100000},
		{Span: budget.Daily, Model: "beta", Limit: 300},
	} {
		if err := bf.Set(b); err != nil {
			t.Fatal(err)
		}
	}
	res := callAt(t, st, bf, nowAt(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	report, rows := budgetRows(t, res)
	if report["time_zone"] != loc.String() || len(rows) != 4 {
		t.Fatalf("report = %v", report)
	}

	// Row 0: daily global budget already exceeded.
	exceeded := rows[0]
	budget0 := exceeded["budget"].(map[string]any)
	if budget0["span"] != "day" || budget0["limit"] != float64(1200) || budget0["model"] != nil {
		t.Errorf("row 0 budget = %v", budget0)
	}
	if exceeded["used"] != float64(1300) || exceeded["remaining"] != float64(0) || exceeded["over_by"] != float64(100) ||
		exceeded["resets_on"] != "2026-11-14" || exceeded["ratio"] != 1300.0/1200.0 {
		t.Errorf("row 0 legacy fields changed: %v", exceeded)
	}
	if exceeded["pace_status"] != budget.PaceExceeded || exceeded["period_elapsed_ratio"] != 0.5 {
		t.Errorf("row 0 pace = %v", exceeded)
	}
	for _, key := range []string{"tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
		if _, ok := exceeded[key]; ok {
			t.Errorf("row 0 exceeded kept %q: %v", key, exceeded)
		}
	}

	// Row 1: weekly alpha budget at risk at the current pace.
	atRisk := rows[1]
	budget1 := atRisk["budget"].(map[string]any)
	if budget1["model"] != "alpha" || budget1["span"] != "week" || budget1["limit"] != float64(1500) {
		t.Errorf("row 1 budget = %v", budget1)
	}
	if atRisk["used"] != float64(1000) || atRisk["remaining"] != float64(500) || atRisk["over_by"] != float64(0) ||
		atRisk["resets_on"] != "2026-11-16" || atRisk["ratio"] != 1000.0/1500.0 {
		t.Errorf("row 1 legacy fields changed: %v", atRisk)
	}
	if atRisk["pace_status"] != budget.PaceAtRisk {
		t.Errorf("row 1 pace_status = %v", atRisk["pace_status"])
	}
	if got, want := atRisk["period_elapsed_ratio"], 108.0/168.0; got != want {
		t.Errorf("row 1 period_elapsed_ratio = %v, want %v", got, want)
	}
	if atRisk["tokens_per_hour"] != float64(10) || atRisk["projected_total"] != float64(1556) {
		t.Errorf("row 1 forecast numbers = tph %v proj %v", atRisk["tokens_per_hour"], atRisk["projected_total"])
	}
	if atRisk["projected_exhaustion_at"] != "2026-11-15T18:00:00+08:00" {
		t.Errorf("row 1 projected_exhaustion_at = %v", atRisk["projected_exhaustion_at"])
	}

	// Row 2: daily alpha budget on track.
	onTrack := rows[2]
	if onTrack["used"] != float64(1000) || onTrack["remaining"] != float64(99000) || onTrack["over_by"] != float64(0) ||
		onTrack["resets_on"] != "2026-11-14" || onTrack["ratio"] != 1000.0/100000.0 {
		t.Errorf("row 2 legacy fields changed: %v", onTrack)
	}
	if onTrack["pace_status"] != budget.PaceOnTrack || onTrack["period_elapsed_ratio"] != 0.5 ||
		onTrack["tokens_per_hour"] != float64(84) || onTrack["projected_total"] != float64(2000) {
		t.Errorf("row 2 pace = %v", onTrack)
	}
	if _, ok := onTrack["projected_exhaustion_at"]; ok {
		t.Errorf("row 2 on_track kept exhaustion: %v", onTrack)
	}

	// Row 3: daily beta budget exactly at its limit.
	atLimit := rows[3]
	if atLimit["used"] != float64(300) || atLimit["remaining"] != float64(0) || atLimit["over_by"] != float64(0) ||
		atLimit["ratio"] != float64(1) || atLimit["resets_on"] != "2026-11-14" {
		t.Errorf("row 3 legacy fields changed: %v", atLimit)
	}
	if atLimit["pace_status"] != budget.PaceExceeded || atLimit["period_elapsed_ratio"] != 0.5 {
		t.Errorf("row 3 pace = %v", atLimit)
	}
	if _, ok := atLimit["projected_exhaustion_at"]; ok {
		t.Errorf("row 3 exceeded kept exhaustion: %v", atLimit)
	}
}

func TestBudgetStatusForecastInsufficientDataAndZeroUsage(t *testing.T) {
	dayStart := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	empty := store.Open("")
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Daily, Limit: 1000}); err != nil {
		t.Fatal(err)
	}

	// Ten minutes into the day with no usage: insufficient data, no projection keys.
	res := callAt(t, empty, bf, dayStart.Add(10*time.Minute), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows := budgetRows(t, res)
	row := rows[0]
	if row["used"] != float64(0) || row["remaining"] != float64(1000) || row["over_by"] != float64(0) {
		t.Errorf("early zero usage legacy fields: %v", row)
	}
	if row["pace_status"] != budget.PaceInsufficientData {
		t.Errorf("pace_status = %v, want insufficient_data", row["pace_status"])
	}
	if got, want := row["period_elapsed_ratio"], 10.0/1440.0; got != want {
		t.Errorf("period_elapsed_ratio = %v, want %v", got, want)
	}
	for _, key := range []string{"tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
		if _, ok := row[key]; ok {
			t.Errorf("insufficient_data kept %q: %v", key, row)
		}
	}

	// Ten minutes into the day with usage still reports insufficient data.
	used := store.Open("")
	if _, err := used.Merge("m-a", []store.Bucket{{Minute: dayStart.Add(5 * time.Minute).Unix(), Model: "alpha", Input: 100}}, loc); err != nil {
		t.Fatal(err)
	}
	res = callAt(t, used, bf, dayStart.Add(10*time.Minute), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows = budgetRows(t, res)
	row = rows[0]
	if row["used"] != float64(100) || row["remaining"] != float64(900) || row["pace_status"] != budget.PaceInsufficientData {
		t.Errorf("early usage row = %v", row)
	}
	for _, key := range []string{"tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
		if _, ok := row[key]; ok {
			t.Errorf("early usage kept %q: %v", key, row)
		}
	}

	// At the 30-minute boundary the same usage forecasts an at-risk day.
	res = callAt(t, used, bf, dayStart.Add(30*time.Minute), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows = budgetRows(t, res)
	row = rows[0]
	if row["pace_status"] != budget.PaceAtRisk || row["tokens_per_hour"] != float64(200) || row["projected_total"] != float64(4800) {
		t.Errorf("30-minute row = %v", row)
	}
	if row["projected_exhaustion_at"] != "2026-11-13T05:00:00+08:00" {
		t.Errorf("30-minute exhaustion = %v", row["projected_exhaustion_at"])
	}

	// After the window, zero usage is on track with explicit zeros.
	res = callAt(t, empty, bf, nowAt(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows = budgetRows(t, res)
	row = rows[0]
	if row["pace_status"] != budget.PaceOnTrack || row["period_elapsed_ratio"] != 0.5 {
		t.Errorf("zero usage row = %v", row)
	}
	for _, key := range []string{"tokens_per_hour", "projected_total"} {
		v, ok := row[key]
		if !ok || v != float64(0) {
			t.Errorf("zero usage %s = %v (present %v), want explicit 0", key, v, ok)
		}
	}
	if _, ok := row["projected_exhaustion_at"]; ok {
		t.Errorf("zero usage kept exhaustion: %v", row)
	}

	// Weekly budgets also wait six hours before forecasting.
	weekly := budget.Open("")
	if err := weekly.Set(budget.Budget{Span: budget.Weekly, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2026, 11, 9, 5, 59, 0, 0, loc)
	res = callAt(t, empty, weekly, monday, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows = budgetRows(t, res)
	if rows[0]["pace_status"] != budget.PaceInsufficientData {
		t.Errorf("weekly before window = %v", rows[0])
	}
	res = callAt(t, empty, weekly, monday.Add(time.Minute), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows = budgetRows(t, res)
	if rows[0]["pace_status"] != budget.PaceOnTrack || rows[0]["projected_total"] != float64(0) {
		t.Errorf("weekly at window = %v", rows[0])
	}
}

func TestBudgetStatusForecastSaturatesLargeCounts(t *testing.T) {
	now := nowAt()
	st := store.Open("")
	if _, err := st.Merge("m-a", []store.Bucket{{Minute: now.Add(-3 * time.Hour).Unix(), Model: "alpha", Input: math.MaxInt64 / 2}}, loc); err != nil {
		t.Fatal(err)
	}
	bf := budget.Open("")
	if err := bf.Set(budget.Budget{Span: budget.Daily, Model: "alpha", Limit: math.MaxInt64 - 1000}); err != nil {
		t.Fatal(err)
	}
	res := callAt(t, st, bf, now, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows := budgetRows(t, res)
	row := rows[0]
	if row["pace_status"] != budget.PaceAtRisk {
		t.Fatalf("pace_status = %v", row["pace_status"])
	}
	if row["projected_total"] != float64(math.MaxInt64-1) {
		t.Errorf("projected_total = %v, want %d", row["projected_total"], int64(math.MaxInt64-1))
	}
	if row["projected_exhaustion_at"] == nil || row["projected_exhaustion_at"] == "" {
		t.Errorf("missing exhaustion: %v", row)
	}
}

func TestBudgetStatusToolDescriptionAndValidation(t *testing.T) {
	var found bool
	for _, tool := range Tools() {
		if tool.Name != "budget_status" {
			continue
		}
		found = true
		for _, word := range []string{"pace_status", "on_track", "at_risk", "exceeded", "insufficient_data",
			"period_elapsed_ratio", "tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
			if !strings.Contains(tool.About, word) {
				t.Errorf("budget_status description missing %q: %s", word, tool.About)
			}
		}
		for _, r := range tool.About {
			if r > 127 {
				t.Errorf("budget_status description has non-ASCII %q", r)
			}
		}
		if len(tool.Schema["properties"].(map[string]any)) != 0 {
			t.Errorf("budget_status gained arguments: %v", tool.Schema)
		}
		if _, ok := tool.Schema["required"]; ok {
			t.Errorf("budget_status gained required fields: %v", tool.Schema)
		}
	}
	if !found {
		t.Fatal("budget_status tool missing")
	}

	st, bf := fixture(t)
	for _, params := range []string{
		`{"name":"budget_status","arguments":{"model":"alpha"}}`,
		`{"name":"budget_status","arguments":{"span":"day"}}`,
		`{"name":"budget_status","arguments":{"pace_status":"at_risk"}}`,
		`{"name":"budget_status","arguments":null}`,
	} {
		res := call(t, st, bf, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+"}\n")
		if res["result"].(map[string]any)["isError"] != true {
			t.Errorf("budget_status accepted %s: %v", params, res)
		}
	}
}

func TestBudgetStatusForecastReadDoesNotChangeBudgetFile(t *testing.T) {
	dir := t.TempDir()
	bf := budget.Open(dir)
	if err := bf.Set(budget.Budget{Span: budget.Weekly, Model: "alpha", Limit: 1500}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "budgets.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := fixture(t)
	res := callAt(t, st, bf, nowAt(), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"budget_status","arguments":{}}}`+"\n")
	_, rows := budgetRows(t, res)
	if rows[0]["pace_status"] != budget.PaceAtRisk {
		t.Fatalf("expected at_risk, got %v", rows[0])
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("budget_status rewrote budgets.json:\nbefore %s\nafter %s", before, after)
	}
	var saved map[string]any
	if err := json.Unmarshal(after, &saved); err != nil {
		t.Fatal(err)
	}
	for key := range saved {
		if key != "format" && key != "budgets" && key != "sent" {
			t.Errorf("budgets.json has unexpected key %q", key)
		}
	}
	for key := range saved["budgets"].([]any)[0].(map[string]any) {
		if key != "model" && key != "span" && key != "limit" {
			t.Errorf("budget entry has unexpected key %q", key)
		}
	}
}
