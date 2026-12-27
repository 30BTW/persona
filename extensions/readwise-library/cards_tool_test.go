package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func cardService(t *testing.T, respond func(*app, int, int, http.ResponseWriter)) (*app, *atomic.Int32) {
	t.Helper()
	a := newApp()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Token "+testToken || r.Method != "GET" || r.URL.Path != "/api/v2/highlights/" ||
			q.Get("book_id") != "7" || q.Get("page_size") != "50" || len(q) != 3 ||
			q.Get("page") != "1" && q.Get("page") != "2" {
			t.Error("wrong scope, credential, endpoint or method")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		n := 1
		if q.Get("page") == "2" {
			n = 2
		}
		respond(a, int(calls.Add(1)), n, w)
	}))
	t.Cleanup(srv.Close)
	a.mu.Lock()
	a.client = newClient(srv.URL, testToken)
	a.mu.Unlock()
	return a, &calls
}

func selectedCards(t *testing.T, a *app, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"contribution": connectorID, "name": name, "args": args})
	if err != nil {
		t.Fatal(err)
	}
	response, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		return "", err
	}
	return response.(map[string]any)["text"].(string), nil
}

func TestCardSelectionOnlyReturnsRequestedRowsAndUsesOnePagePerRead(t *testing.T) {
	a, calls := cardService(t, func(_ *app, _ int, _ int, w http.ResponseWriter) {
		p := cardPage(cardSource("private question", "private answer"), cardSource("Selected question", "Selected answer"))
		_ = json.NewEncoder(w).Encode(p)
	})
	selection := map[string]any{"book_id": 7, "topic": "Chosen topic"}
	raw, err := selectedCards(t, a, cardPreviewTool, selection)
	if err != nil || strings.Contains(raw, "private") || strings.Contains(raw, "Selected") || strings.Contains(raw, "Chosen topic") {
		t.Fatal("disclosed content in preview", err)
	}
	var report cardPreview
	if err := json.Unmarshal([]byte(raw), &report); err != nil || report.Ready != 2 || !report.HasTopic {
		t.Fatal(raw, err)
	}
	selection["front"], selection["page"] = "note", 1
	selection["revision"], selection["rows"] = report.Revision, []int{2}
	text, err := selectedCards(t, a, cardTableTool, selection)
	if err != nil || strings.Contains(text, "private") || strings.Contains(text, "readwise.io") || calls.Load() != 2 {
		t.Fatal(text, err)
	}
	var out cardExport
	if err := json.Unmarshal([]byte(text), &out); err != nil || out.Format != "tsv" || out.Count != 1 ||
		out.Table != "front\tback\ttopic\nSelected question\tSelected answer\tChosen topic\n" {
		t.Fatal(err, out)
	}
	if s := a.status(); s["state"] != "ok" || s["last_sync"] == nil {
		t.Fatal(s)
	}
	if _, err := a.connector(t.Context(), "actions.describe", json.RawMessage(`{"name":"readwise_library_card_table","args":{}}`)); err == nil {
		t.Fatal("export became a write")
	}
	for _, method := range []string{"tools.list", "actions.list"} {
		value, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := value.(map[string]any)["tools"].([]tool)
		for _, name := range []string{cardPreviewTool, cardTableTool} {
			index := slices.IndexFunc(tools, func(tool tool) bool { return tool.Name == name })
			if (method == "tools.list") != (index >= 0) {
				t.Fatal(method, name)
			}
			if index >= 0 && tools[index].InputSchema["additionalProperties"] != false {
				t.Fatal(name)
			}
		}
	}
}

func TestCardPageNumberNeverFollowsAnExternalURL(t *testing.T) {
	a, calls := cardService(t, func(_ *app, _ int, pageNo int, w http.ResponseWriter) {
		if pageNo == 2 {
			p := cardPage(cardSource("last", "answer"))
			p.Count = 51
			p.Results[0].ID = 210
			_ = json.NewEncoder(w).Encode(p)
			return
		}
		rows := make([]highlight, cardPageSize)
		for i := range rows {
			rows[i] = cardSource(fmt.Sprint(i), "answer")
		}
		p := cardPage(rows...)
		p.Count = 51
		p.Next = "https://example.com/private-do-not-follow?page=2"
		_ = json.NewEncoder(w).Encode(p)
	})
	raw, err := selectedCards(t, a, cardPreviewTool, map[string]any{"book_id": 7})
	var r cardPreview
	if err != nil || strings.Contains(raw, "private") || json.Unmarshal([]byte(raw), &r) != nil || r.Next != 2 || r.Ready != 50 || calls.Load() != 1 {
		t.Fatal(err, r.Next, calls.Load())
	}
	page2, err := selectedCards(t, a, cardPreviewTool, map[string]any{"book_id": 7, "page": r.Next})
	var last cardPreview
	if err != nil || json.Unmarshal([]byte(page2), &last) != nil || last.Ready != 1 || last.Next != 0 || last.Revision == r.Revision {
		t.Fatal(err, last)
	}
	wrong := map[string]any{"book_id": 7, "page": 2, "rows": []int{1}, "revision": r.Revision}
	if data, err := selectedCards(t, a, cardTableTool, wrong); !errors.Is(err, errCardsStale) || data != "" {
		t.Fatal("exported from wrong page", err)
	}
}

func TestCardPageRefusesIncompleteOrAmbiguousResults(t *testing.T) {
	for _, mode := range []string{"malformed", "wrong_book", "no_id", "duplicate_id", "count", "missing_next", "odd_next", "repeated_field", "missing_count", "missing_next_field", "missing_array", "empty", "replaced", "unauthorized", "limited"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := cardService(t, func(a *app, _ int, _ int, w http.ResponseWriter) {
				p := cardPage(cardSource("private A", "private one"), cardSource("private B", "private two"))
				switch mode {
				case "malformed":
					fmt.Fprint(w, "private response")
					return
				case "wrong_book":
					p.Results[1].BookID = 17
				case "no_id":
					p.Results[0].ID = 0
				case "duplicate_id":
					p.Results[1].ID = p.Results[0].ID
				case "count":
					p.Count = 1
				case "missing_next":
					p.Count = 100
				case "odd_next":
					p.Next = "https://example.com/unexpected?page=88"
				case "repeated_field":
					fmt.Fprint(w, `{"count":1,"results":[{"id":11,"ID":12,"book_id":7}]}`)
					return
				case "missing_count":
					fmt.Fprint(w, `{"results":[],"next":null}`)
					return
				case "missing_next_field":
					fmt.Fprint(w, `{"results":[],"count":0}`)
					return
				case "missing_array":
					p.Results = nil
				case "empty":
					w.WriteHeader(204)
					return
				case "replaced":
					a.clearCredential()
				case "unauthorized":
					w.WriteHeader(401)
					return
				case "limited":
					w.WriteHeader(429)
					return
				}
				_ = json.NewEncoder(w).Encode(p)
			})
			data, err := selectedCards(t, a, cardPreviewTool, map[string]any{"book_id": 7})
			if err == nil || data != "" || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), testToken) {
				t.Fatal(mode, err)
			}
			status := a.status()
			if mode == "replaced" && (!errors.Is(err, errCardsStale) || status["state"] != "not_configured" || status["last_sync"] != nil || status["error"] != nil) {
				t.Fatal("replaced account inherited the old read", status, err)
			}
			if mode == "unauthorized" && status["state"] != "not_signed_in" || mode == "limited" && status["state"] != "rate_limited" {
				t.Fatal(mode, status)
			}
		})
	}
}

func TestCardToolRefusesUnreviewedOrInvalidRequestsBeforeReading(t *testing.T) {
	a, calls := cardService(t, func(_ *app, _ int, _ int, w http.ResponseWriter) { w.WriteHeader(500) })
	for _, raw := range []string{
		`{}`, `null`, `{"Book_ID":7}`, `{"book_id":0}`, `{"book_id":7,"book_id":8}`,
		`{"book_id":7,"front":"answer"}`, `{"book_id":7,"front":null}`,
		`{"book_id":7,"page":0}`, `{"book_id":7,"topic":""}`, `{"book_id":7,"topic":"=B1"}`,
		`{"book_id":7,"topic":"\u202ehidden"}`, `{"book_id":7,"rows":[]}`, `{"book_id":7,"revision":"x"}`,
	} {
		if got, err := a.callTool(t.Context(), cardPreviewTool, json.RawMessage(raw)); err == nil || got != "" {
			t.Fatal(raw)
		}
	}
	rev := strings.Repeat("f", 64)
	for _, rows := range []string{"[]", "null", "[1.0]", "[0]", "[51]", "[1,1]", "[1,2,3,4,5,6,7,8,9,10,11,12,13]"} {
		raw := json.RawMessage(fmt.Sprintf(`{"book_id":7,"revision":%q,"rows":%s}`, rev, rows))
		if text, err := a.callTool(t.Context(), cardTableTool, raw); err == nil || text != "" {
			t.Fatal(rows)
		}
	}
	if _, err := selectedCards(t, a, cardTableTool, map[string]any{"book_id": 7, "rows": []int{1}}); err == nil {
		t.Fatal("omitted revision")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, cardPreviewTool, json.RawMessage(`{"book_id":7}`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("validation made a network request")
	}
}
