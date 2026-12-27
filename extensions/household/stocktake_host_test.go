package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStocktakeAtTheHostBoundary(t *testing.T) {
	dir := t.TempDir()
	var preview, change, receipt string
	t.Run("review a fresh count", func(t *testing.T) {
		h := newMenuHost(t, dir)
		item := h.create(`{"type":"item","title":"Oats","values":{"qty":0.5,"unit":"kg","note":"private cupboard"}}`, "oats")
		counts := fmt.Sprintf(`[{"item_id":%q,"unit":"kg","quantity":0.125}]`, item)
		preview = `{"stocktake":{"counts":` + counts + `}}`
		raw := h.read("household_status", preview)
		var report struct {
			Revision string
			Date     string
			Rows     []struct {
				Count      float64
				Difference float64 `json:"count_minus_estimate"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &report); err != nil || len(report.Rows) != 1 || report.Rows[0].Count != 0.125 ||
			report.Rows[0].Difference != -0.375 || len(report.Revision) != 64 || strings.Contains(raw, "private cupboard") {
			t.Fatal("bad count preview", raw, err)
		}
		change = fmt.Sprintf(`{"stocktake":{"counts":%s,"revision":%q,"selected_ids":[%q]}}`, counts, report.Revision, item)
		summary, result := h.approve("household_save", change, "count-oats")
		if !strings.Contains(summary, "0.5 kg") || !strings.Contains(summary, "0.125 kg") || !strings.Contains(summary, report.Date) ||
			strings.Contains(summary, "private cupboard") || strings.Contains(result, "private cupboard") {
			t.Fatal("incomplete or private approval", summary)
		}
		receipt = result
	})
	if t.Failed() {
		return
	}
	t.Run("retry the saved request", func(t *testing.T) {
		h := newMenuHost(t, dir)
		var replay wire.MCPToolCallResult
		err := h.Call("mcp_tools.do", wire.MCPToolDoParams{
			Contribution: "household_save", Args: wire.MCPToolArguments(change), RequestID: "count-oats",
		}, &replay)
		if err != nil || replay.Text != receipt {
			t.Fatal(replay, err)
		}
		var result struct {
			Matched    int
			Recordable int
			Rows       []struct {
				Recorded float64 `json:"recorded_quantity"`
			}
		}
		raw := h.read("household_status", preview)
		if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Rows) != 1 || result.Matched != 1 ||
			result.Recordable != 0 || result.Rows[0].Recorded != 0.125 {
			t.Fatal(raw, err)
		}
	})
}
