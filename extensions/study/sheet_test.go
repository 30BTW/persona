package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func sheetLearner(t *testing.T, dir string) *app {
	t.Helper()
	a, err := openApp(dir, config{}, "", nil, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return t0 }
	return a
}

func sheetJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sheetPreviewFor(t *testing.T, a *app, format, table string) sheetReport {
	t.Helper()
	raw := sheetJSON(t, map[string]any{"format": format, "title": "Practice", "table": table})
	text, err := a.callTool(t.Context(), sheetPreviewTool, raw)
	if err != nil {
		t.Fatal(err)
	}
	var report sheetReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "private") || strings.Contains(text, "Practice") {
		t.Fatal("input exposed", text)
	}
	return report
}

func selectSheet(t *testing.T, id string, rows ...int) json.RawMessage {
	t.Helper()
	return sheetJSON(t, map[string]any{"preview": id, "rows": rows})
}

func TestSheetPreviewClassifiesTheWholeFileAndExistingQuestions(t *testing.T) {
	dir := t.TempDir()
	a := sheetLearner(t, dir)
	if _, err := a.addDirect([]cardText{{Front: "Existing", Back: "kept", Topic: "Practice"}}, Source{Kind: srcManual, Ref: "page"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addDrafts([]cardText{{Front: "Pending", Back: "here", Topic: "Practice"}, {Front: "Other", Back: "old", Topic: "Practice"}}, Source{Kind: srcManual, Ref: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	r := sheetPreviewFor(t, a, "csv", "\ufeff Back ,Topic,Front\r\n"+
		"\"private, one\r\ntwo\",First,Prompt\r\n"+
		"\"private, one\r\ntwo\",First, PROMPT \r\n"+
		"kept,,existing\r\nhere,,pending\r\nnew,,Other\r\n"+
		"one,Math,What  next?\r\ntwo,Math,what next?\r\n"+
		",,empty\r\nanswer,First\r\nprivate tail,,Last\r\n")
	want := []string{"ready", "duplicate", "saved", "pending", "saved_conflict", "conflict", "conflict", "missing_back", "wrong_columns", "ready"}
	if len(r.Rows) != len(want) || r.Ready != 2 || r.Available != maxDrafts-2 || len(r.Preview) != 32 || !r.Expires.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("preview mismatch: %+v", r)
	}
	for i, row := range r.Rows {
		if row.Row != i+1 || row.Status != want[i] {
			t.Errorf("row %d: %+v", i+1, row)
		}
	}
	if r.Rows[0].Line != 2 || r.Rows[1].Line != 4 || r.Rows[1].DuplicateOf != 1 || r.Rows[2].Line != 6 {
		t.Fatal("wrong multiline record positions", r.Rows)
	}
	if after, err := os.ReadFile(a.path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("preview modified the saved deck")
	}
	if len(a.st.Cards) != 1 || len(a.st.Reviews) != 0 || len(a.st.Drafts) != 2 {
		t.Fatal("preview changed the live queue")
	}
	for _, bad := range [][]int{{1, 2}, {1, 3}, {5}, {6}, {9}, {1, 11}, {0}, {10, 10}} {
		if _, err := a.describeAction(sheetSaveAction, selectSheet(t, r.Preview, bad...)); err == nil {
			t.Fatalf("described invalid selection %v", bad)
		}
		if _, err := a.doAction(t.Context(), "reject", sheetSaveAction, selectSheet(t, r.Preview, bad...)); err == nil {
			t.Fatalf("saved invalid selection %v", bad)
		}
	}
	args := selectSheet(t, r.Preview, 10, 1)
	desc, err := a.describeAction(sheetSaveAction, args)
	if err != nil || desc["action"].(map[string]any)["visible"] != "owner" || strings.Contains(fmt.Sprint(desc), "private") {
		t.Fatal(err, desc)
	}
	first, err := a.doAction(t.Context(), "approve", sheetSaveAction, args)
	if err != nil || strings.Contains(first, "private") {
		t.Fatal(err, first)
	}
	if replay, err := a.doAction(t.Context(), "approve", sheetSaveAction, args); err != nil || replay != first {
		t.Fatal("lost action receipt", err)
	}
	if _, err := a.doAction(t.Context(), "again", sheetSaveAction, args); err == nil {
		t.Fatal("used preview again")
	}
	if len(a.st.Drafts) != 4 || len(a.st.Cards) != 1 || len(a.st.Reviews) != 0 {
		t.Fatal("wrong queue or scheduled an import")
	}
	saved := a.st.Drafts[2:]
	if saved[0].Front != "Prompt" || saved[0].Back != "private, one\ntwo" || saved[0].Topic != "First" ||
		saved[1].Front != "Last" || saved[1].Source.Title != "Practice" || saved[0].Source.Kind != srcManual || !saved[0].Created.Equal(t0) {
		t.Fatalf("wrong draft order, text or source: %+v", saved)
	}
	reopened := sheetLearner(t, dir)
	if !reflect.DeepEqual(a.st.Drafts, reopened.st.Drafts) {
		t.Fatal("drafts changed on disk")
	}
	if _, err := reopened.doAction(t.Context(), "approve", sheetSaveAction, args); err == nil {
		t.Fatal("a ticket survived restart")
	}
	again := sheetPreviewFor(t, reopened, "csv", "front,back\nLast,private tail")
	if again.Preview != "" || again.Ready != 0 || again.Rows[0].Status != "pending" {
		t.Fatal(again)
	}
}

func TestSheetOnlySelectedDraftsCanJoinTheRealQueue(t *testing.T) {
	a := sheetLearner(t, "")
	r := sheetPreviewFor(t, a, "tsv", "front\tback\ttopic\nprivate A\t\"with\ttab\"\tA  B\nprivate B\tSecond\tB\n")
	if r.Ready != 2 {
		t.Fatal(r)
	}
	if _, err := a.doAction(t.Context(), "selected", sheetSaveAction, selectSheet(t, r.Preview, 1)); err != nil {
		t.Fatal(err)
	}
	if len(a.st.Drafts) != 1 || a.st.Drafts[0].Back != "with\ttab" || a.st.Drafts[0].Topic != "A B" ||
		len(queue(a.st, t0, a.loc, a.cfg.NewPerDay)) != 0 {
		t.Fatal(a.st.Drafts)
	}
	id := a.st.Drafts[0].ID
	if n := a.st.keepDrafts([]string{id}, t0); n != 1 || a.st.Cards[id] == nil || len(a.st.Drafts) != 0 {
		t.Fatal("cannot keep selected row")
	}
	after := sheetPreviewFor(t, a, "tsv", "front\tback\ttopic\nprivate A\t\"with\ttab\"\tA B\nprivate B\tSecond\tB\n")
	if after.Ready != 1 || after.Rows[0].Status != "saved" || after.Rows[1].Status != "ready" {
		t.Fatal(after)
	}
}

func TestSheetSelectionFailsAtomicallyOnStaleRowsOrFullQueue(t *testing.T) {
	for _, kind := range []string{"saved", "draft", "capacity", "expired", "cancelled", "storage"} {
		t.Run(kind, func(t *testing.T) {
			a := sheetLearner(t, "")
			r := sheetPreviewFor(t, a, "csv", "front,back\none,first\ntwo,second")
			args := selectSheet(t, r.Preview, 1, 2)
			if _, err := a.describeAction(sheetSaveAction, args); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			switch kind {
			case "saved":
				a.st.addCard("TWO", "changed", "", Source{Kind: srcManual, Ref: "page"}, t0)
			case "draft":
				a.st.addDrafts([]cardText{{Front: "two", Back: "new"}}, Source{Kind: srcManual, Ref: "chat"}, t0)
			case "capacity":
				for i := 0; i < maxDrafts-1; i++ {
					a.st.Drafts = append(a.st.Drafts, Draft{ID: fmt.Sprint(i), Front: fmt.Sprintf("other %d", i), Back: "answer"})
				}
			case "expired":
				a.now = func() time.Time { return t0.Add(sheetLifetime) }
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "storage":
				blocker := filepath.Join(t.TempDir(), "private-blocker")
				if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				a.path = filepath.Join(blocker, "state")
			}
			before := sheetJSON(t, a.st)
			_, err := a.doAction(ctx, "save", sheetSaveAction, args)
			if err == nil || strings.Contains(err.Error(), "private") || !bytes.Equal(before, sheetJSON(t, a.st)) || len(a.done) > 0 {
				t.Fatal("stale, partial or unredacted write", err)
			}
			if kind == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if kind == "storage" {
				a.path = ""
				if _, err := a.doAction(t.Context(), "save", sheetSaveAction, args); err != nil || len(a.st.Drafts) != 2 {
					t.Fatal("failed attempt consumed preview", err)
				}
			} else if kind != "cancelled" {
				if _, err := a.describeAction(sheetSaveAction, args); err == nil {
					t.Fatal("cannot approve stale selection")
				}
			}
		})
	}
}

func TestSheetPreviewMemoryAndConcurrentReceipts(t *testing.T) {
	a := sheetLearner(t, "")
	var ids []string
	for i := 0; i <= maxSheetPreviews; i++ {
		r := sheetPreviewFor(t, a, "csv", fmt.Sprintf("front,back\nprivate %d,private answer", i))
		ids = append(ids, r.Preview)
	}
	if len(a.sheets) != maxSheetPreviews {
		t.Fatalf("preview cache size %d", len(a.sheets))
	}
	if _, err := a.describeAction(sheetSaveAction, selectSheet(t, ids[0], 1)); err == nil {
		t.Fatal("oldest preview survived eviction")
	}
	args := selectSheet(t, ids[len(ids)-1], 1)
	var group sync.WaitGroup
	errs := make([]error, 5)
	texts := make([]string, len(errs))
	for i := range errs {
		group.Add(1)
		go func() {
			defer group.Done()
			texts[i], errs[i] = a.doAction(t.Context(), "same", sheetSaveAction, args)
		}()
	}
	group.Wait()
	for i, err := range errs {
		if err != nil || texts[i] != texts[0] {
			t.Fatal(i, err)
		}
	}
	if len(a.st.Drafts) != 1 || len(a.done) != 1 || strings.Contains(fmt.Sprint(a.done), "private") {
		t.Fatal("duplicate drafts or retained table")
	}
	replay := json.RawMessage(fmt.Sprintf(`{"rows":[9],"preview":%q,"rows":[1]}`, ids[len(ids)-1]))
	if _, err := a.doAction(t.Context(), "same", sheetSaveAction, replay); err == nil {
		t.Fatal("duplicate keys hit receipt before validation")
	}
	a.now = func() time.Time { return t0.Add(sheetLifetime) }
	if _, err := a.describeAction(sheetSaveAction, selectSheet(t, ids[1], 1)); err == nil || len(a.sheets) != 0 {
		t.Fatal("expired previews remained usable or retained")
	}
}

func TestSheetConnectorBoundariesAndApprovalLanguages(t *testing.T) {
	a := sheetLearner(t, "")
	for _, method := range []string{"tools.list", "actions.list"} {
		out, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := out.(map[string]any)["tools"].([]tool)
		for _, name := range []string{sheetPreviewTool, sheetSaveAction} {
			i := slices.IndexFunc(tools, func(x tool) bool { return x.Name == name })
			if (i >= 0) != ((name == sheetPreviewTool) == (method == "tools.list")) {
				t.Fatal(method, name)
			}
			if i >= 0 && tools[i].InputSchema["additionalProperties"] != false {
				t.Fatal("schema allows unknown options")
			}
		}
	}
	invoke := func(method, name string, args json.RawMessage) (map[string]any, error) {
		raw := sheetJSON(t, map[string]any{"name": name, "args": args, "request_id": "selected", "contribution": "study"})
		v, err := a.connector(t.Context(), method, raw)
		if err != nil {
			return nil, err
		}
		return v.(map[string]any), nil
	}
	if _, err := invoke("tools.call", sheetSaveAction, json.RawMessage("{}")); err == nil {
		t.Fatal("read can write")
	}
	if _, err := invoke("actions.describe", sheetPreviewTool, json.RawMessage("{}")); err == nil {
		t.Fatal("preview listed as write")
	}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		raw := sheetJSON(t, map[string]string{"table": "front,back\nprivate " + language + ",private answer", "title": "Course", "format": "csv", "language": language})
		reply, err := invoke("tools.call", sheetPreviewTool, raw)
		if err != nil {
			t.Fatal(err)
		}
		var r sheetReport
		if err := json.Unmarshal([]byte(reply["text"].(string)), &r); err != nil {
			t.Fatal(err)
		}
		args := selectSheet(t, r.Preview, 1)
		desc, err := invoke("actions.describe", sheetSaveAction, args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoke("actions.do", sheetSaveAction, json.RawMessage(fmt.Sprintf(`{"preview":%q,"rows":[1],"extra":true}`, r.Preview))); err == nil {
			t.Fatal("unknown argument accepted")
		}
		saved, err := invoke("actions.do", sheetSaveAction, args)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{desc["summary"].(string), saved["text"].(string)} {
			if text == "" || strings.Contains(text, "private") || strings.Contains(text, "%!") || !strings.Contains(text, "1") {
				t.Fatal(language, text)
			}
			if language == "en" && !strings.Contains(strings.ToLower(text), "draft") {
				t.Fatal(text)
			}
		}
	}
	if len(a.st.Drafts) != 3 {
		t.Fatal("different argument sets were conflated")
	}
}
