package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Build exactly 64 KiB from individually valid records. HTML-sensitive
// punctuation expands to six ASCII bytes in the host's JSON envelope.
func escapedSheetFixture(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("front,back\n")
	for i := 1; i <= 39; i++ {
		fmt.Fprintf(&b, "Term %d,%s\n", i, strings.Repeat("<&>", 550))
	}
	b.WriteString("Last term,")
	remaining := maxSheetBytes - b.Len()
	if remaining < 1 || remaining > maxBack {
		t.Fatal("incorrect fixture size", remaining)
	}
	b.WriteString(strings.Repeat("&", remaining))
	return b.String()
}

func newSheetHost(t *testing.T, dir string) *exttest.Host {
	t.Helper()
	return exttest.StartWith(t, manifest, exttest.Serve(t, program()), func(p *wire.InitializeParams) {
		p.Extension.DataDir = dir
		p.Plugin.DataDir = dir
		p.Hub.Timezone = "UTC"
	})
}

func hostSheet(t *testing.T, h *exttest.Host, args json.RawMessage) sheetReport {
	t.Helper()
	var result wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: sheetPreviewTool, Args: args}, &result); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.Text, "private-") || strings.Contains(result.Text, "Last term") || strings.Contains(result.Text, "<&>") {
		t.Fatal("private cell in the host preview")
	}
	var report sheetReport
	if err := json.Unmarshal([]byte(result.Text), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func hostDraftBatch(t *testing.T, h *exttest.Host, id string, rows ...int) string {
	t.Helper()
	selection := selectSheet(t, id, rows...)
	var desc wire.ConnectorDescribeResult
	if err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: connectorID, Name: sheetSaveAction, Args: selection}, &desc); err != nil {
		t.Fatal(err)
	}
	if desc.Action.Name != sheetSaveAction || desc.Action.Visible != "owner" || strings.Contains(desc.Summary, "private-") {
		t.Fatal("incorrect approval", desc)
	}
	params := wire.ConnectorDoParams{Contribution: connectorID, Name: sheetSaveAction, RequestID: "accept-table", Args: selection}
	var receipt wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", params, &receipt); err != nil {
		t.Fatal(err)
	}
	var again wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", params, &again); err != nil || receipt.Text == "" || again.Text != receipt.Text || strings.Contains(receipt.Text, "private-") {
		t.Fatal("wrong replay", err)
	}
	return desc.Summary
}

func TestSheetDecodedSizeAtTheSDKBoundary(t *testing.T) {
	dir := t.TempDir()
	table := escapedSheetFixture(t)
	input := func(text string) json.RawMessage {
		raw := sheetJSON(t, map[string]string{"title": "Symbols", "format": "csv", "table": text})
		if len(raw) <= 2*maxSheetBytes || !bytes.Contains(raw, []byte(`\u003c`)) {
			t.Fatal("fixture did not exercise transport escaping")
		}
		return raw
	}
	t.Run("initial preview and save", func(t *testing.T) {
		h := newSheetHost(t, dir)
		args := input(table)
		r := hostSheet(t, h, args)
		if len(table) != maxSheetBytes || r.Ready != 40 || len(r.Rows) != 40 || r.Preview == "" || !r.Layout.Header || r.Layout.Width != 2 {
			t.Fatal("valid decoded table was not accepted", r.Ready, r.Layout)
		}
		var result wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{
			Contribution: connectorID, Name: sheetPreviewTool, Args: input(table + "x"),
		}, &result)
		if err == nil || result.Text != "" {
			t.Fatal("accepted one byte over the decoded table limit")
		}
		hostDraftBatch(t, h, r.Preview, 40, 1)
	})
	t.Run("identical table after restart", func(t *testing.T) {
		h := newSheetHost(t, dir)
		r := hostSheet(t, h, input(table))
		if r.Ready != 38 || r.Rows[0].Status != "pending" || r.Rows[39].Status != "pending" {
			t.Fatal(r.Ready, r.Rows[0], r.Rows[39])
		}
		saved, err := loadState(filepath.Join(dir, "study.json"))
		if err != nil || len(saved.Drafts) != 2 || len(saved.Cards) != 0 || len(saved.Reviews) != 0 {
			t.Fatal("unexpected stored batch", err)
		}
		if saved.Drafts[0].Back != strings.Repeat("<&>", 550) || saved.Drafts[1].Front != "Last term" ||
			saved.Drafts[1].Back != strings.Split(table, "Last term,")[1] {
			t.Fatal("host rewrote a quoted or escaped field")
		}
	})
}

func TestMappedTableThroughSDKApprovalAndDisk(t *testing.T) {
	dir := t.TempDir()
	h := newSheetHost(t, dir)
	table := "private-id\tMeaning\tTerm\tprivate-note\tCourse\n" +
		"private-id-1\t\"private-left\nprivate-right\"\tQuestion\tprivate-ignore\tTopic\n" +
		"private-id-2\tsecond\tOther\tprivate-extra\tTopic"
	args := sheetJSON(t, map[string]any{
		"title": "Course", "format": "tsv", "table": table,
		"columns": map[string]int{"front": 3, "back": 2, "topic": 5},
	})
	r := hostSheet(t, h, args)
	if r.Ready != 2 || r.Layout.Width != 5 || r.Layout.Front != 3 || r.Layout.Back != 2 ||
		r.Layout.Topic != 5 || !r.Layout.Header || r.Rows[1].Line != 4 {
		t.Fatal(r)
	}
	summary := hostDraftBatch(t, h, r.Preview, 1)
	if !strings.Contains(summary, "3") || !strings.Contains(summary, "2") || !strings.Contains(summary, "5") {
		t.Fatal("the selected columns were absent from approval", summary)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "study.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"private-id", "private-note", "private-ignore", "private-extra", "Other"} {
		if bytes.Contains(raw, []byte(v)) {
			t.Fatal("unselected field saved")
		}
	}
	saved, err := loadState(filepath.Join(dir, "study.json"))
	if err != nil || len(saved.Drafts) != 1 || saved.Drafts[0].Front != "Question" ||
		saved.Drafts[0].Back != "private-left\nprivate-right" || saved.Drafts[0].Topic != "Topic" {
		t.Fatal("wrong selected text", err)
	}
}
