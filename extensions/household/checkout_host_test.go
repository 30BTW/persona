package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPartialShoppingThroughTheHostSurvivesRestartAndLostResponse(t *testing.T) {
	dir := t.TempDir()
	var item, buy, preview, approved, receipt, revision string
	t.Run("receive some of an order", func(t *testing.T) {
		h := newMenuHost(t, dir)
		item = h.create(`{"type":"item","title":"Flour","values":{"qty":0.5,"unit":"kg","note":"private cupboard"}}`, "flour")
		buy = h.create(fmt.Sprintf(`{"type":"buy","title":"Order","values":{"item":%q,"unit":"kg","amount":1.5,"note":"private details"}}`, item), "shop")
		lines := fmt.Sprintf(`[{"buy_id":%q,"unit":"kg","received":0.625}]`, buy)
		preview = `{"checkout":{"lines":` + lines + `}}`
		raw := h.read("household_status", preview)
		var report struct {
			Revision string
			Date     string `json:"received_on"`
			Lines    []struct {
				Received  float64
				Remaining float64 `json:"still_wanted"`
			}
			Stock []struct{ After float64 }
		}
		if err := json.Unmarshal([]byte(raw), &report); err != nil || len(report.Revision) != 64 || len(report.Lines) != 1 ||
			report.Lines[0].Received != .625 || report.Lines[0].Remaining != .875 || len(report.Stock) != 1 || report.Stock[0].After != 1.125 ||
			strings.Contains(raw, "private") {
			t.Fatal(err, raw)
		}
		revision = report.Revision
		approved = fmt.Sprintf(`{"ids":[%q],"checkout":{"lines":%s,"revision":%q}}`, buy, lines, revision)
		summary, result := h.approve("household_purchase", approved, "receive-flour")
		for _, v := range []string{report.Date, buy, item, "1.5 kg", "0.625 kg", "0.875 kg", "1.125 kg"} {
			if !strings.Contains(summary, v) {
				t.Fatal("approval omitted", v, summary)
			}
		}
		if strings.Contains(summary, "private") || strings.Contains(result, "private") {
			t.Fatal("private note in output")
		}
		var data struct {
			Purchases []struct {
				Open   string `json:"open_id"`
				Bought string `json:"bought_id"`
			}
		}
		if json.Unmarshal([]byte(result), &data) != nil || len(data.Purchases) != 1 || data.Purchases[0].Open != buy ||
			data.Purchases[0].Bought == buy || data.Purchases[0].Bought == "" {
			t.Fatal(result)
		}
		receipt = result
	})
	if t.Failed() {
		return
	}
	t.Run("retry with the same request and inspect outstanding amounts", func(t *testing.T) {
		h := newMenuHost(t, dir)
		params := wire.MCPToolDoParams{Contribution: "household_purchase", Args: wire.MCPToolArguments(approved), RequestID: "receive-flour"}
		var again wire.MCPToolCallResult
		if err := h.Call("mcp_tools.do", params, &again); err != nil || receipt != again.Text {
			t.Fatal(err, again)
		}
		params.RequestID = "new-request"
		if err := h.Call("mcp_tools.do", params, &again); err == nil {
			t.Fatal("accepted old preview")
		}
		for _, invalid := range []string{
			strings.Replace(approved, `"received":0.625`, `"received":0.75,"received":0.625`, 1),
			strings.Replace(approved, `"received":0.625`, `"received":625e-3`, 1),
			strings.Replace(approved, `"received":0.625`, `"received":0.6250`, 1),
		} {
			params.RequestID, params.Args = "receive-flour", wire.MCPToolArguments(invalid)
			if err := h.Call("mcp_tools.do", params, &again); err == nil {
				t.Fatal("invalid replay")
			}
		}
		var next struct {
			Revision string
			Lines    []struct{ Requested float64 }
			Stock    []struct{ Before float64 }
		}
		raw := h.read("household_status", preview)
		if json.Unmarshal([]byte(raw), &next) != nil || next.Revision == revision || next.Lines[0].Requested != .875 || next.Stock[0].Before != 1.125 {
			t.Fatal("wrong remainder or duplicate stock", raw)
		}
		h.approve("household_purchase", fmt.Sprintf(`{"ids":[%q]}`, buy), "receive-rest")
		count := fmt.Sprintf(`{"stocktake":{"counts":[{"item_id":%q,"unit":"kg","quantity":2}]}}`, item)
		var checked struct{ Matched int }
		if raw := h.read("household_status", count); json.Unmarshal([]byte(raw), &checked) != nil || checked.Matched != 1 {
			t.Fatal(raw)
		}
	})
}
