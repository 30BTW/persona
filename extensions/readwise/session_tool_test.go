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

type sessionResponder func(a *app, n int, cursor string, w http.ResponseWriter)

func readerSessionApp(t *testing.T, handler sessionResponder) (*app, *atomic.Int32) {
	t.Helper()
	a := newApp()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/list/" || r.Header.Get("Authorization") != "Token "+testToken ||
			query.Get("location") != "later" || query.Get("limit") != "50" ||
			query.Has("withHtmlContent") || query.Has("withRawSourceUrl") || query.Has("id") {
			t.Error("unexpected reader request")
			w.WriteHeader(400)
			return
		}
		for k := range query {
			if k != "location" && k != "limit" && k != "pageCursor" && k != "category" {
				t.Error("preference sent to provider", k)
			}
		}
		if query.Has("category") && query.Get("category") != "article" {
			t.Error("wrong category")
		}
		w.Header().Set("Content-Type", "application/json")
		handler(a, int(count.Add(1)), query.Get("pageCursor"), w)
	}))
	t.Cleanup(srv.Close)
	a.mu.Lock()
	a.client = newClient(srv.URL, testToken)
	a.mu.Unlock()
	return a, &count
}

func readSessionAtConnector(t *testing.T, a *app, args string) sessionReport {
	t.Helper()
	raw := json.RawMessage(`{"contribution":"readwise","name":"readwise_session","args":` + args + "}")
	got, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	data := got.(map[string]any)["text"].(string)
	for _, forbidden := range []string{"private-", testToken, "https://", "\u202e"} {
		if strings.Contains(data, forbidden) {
			t.Fatalf("disclosed unexpected metadata %q", forbidden)
		}
	}
	var r sessionReport
	if err := json.Unmarshal([]byte(data), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSessionUsesOneSharedMetadataScanForTwoPlans(t *testing.T) {
	a, calls := readerSessionApp(t, func(_ *app, n int, cur string, w http.ResponseWriter) {
		if n == 1 {
			if cur != "" {
				t.Error("unexpected first cursor")
			}
			fmt.Fprintf(w, `{"count":3,"nextPageCursor":"private-cursor ?&+","results":[
                {"id":"one","location":"later","category":"article","title":"One\u202e\nline %s","notes":"private-annotation","source_url":"https://example.com/private-url","html_content":"private-html","word_count":1000,"reading_progress":0.5},
                {"id":"two","location":"later","category":"article","title":"Unmeasured","word_count":null,"reading_progress":0.2}
            ]}`, testToken)
			return
		}
		if cur != "private-cursor ?&+" {
			t.Error("cursor changed")
		}
		fmt.Fprint(w, `{"count":3,"nextPageCursor":null,"results":[{"id":"three","location":"later","category":"article","title":"New","word_count":200,"reading_progress":0}]}`)
	})
	r := readSessionAtConnector(t, a, `{"minutes":8,"category":"article"}`)
	if calls.Load() != 2 || r.Queue.Loaded != 3 || r.Queue.Total != 3 || r.Queue.Pages != 2 || r.Queue.More ||
		r.Queue.Eligible != 2 || r.Queue.UnknownLength != 1 || r.Finish.Finishes != 2 || r.Finish.ChangeMinutes != 1 ||
		r.Finish.ReadMinutes != 4 || r.Finish.Unused != 3 || !strings.Contains(r.Finish.Items[0].Title, "One line") {
		t.Fatal("incorrect defaults, selection or coverage", r)
	}
	if r.Resume.Items[1].Start != 4 || r.Preferences.Pace != 200 || !r.Preferences.Partial || !r.Preferences.Titles {
		t.Fatal(r)
	}
	if s := a.status(); s["state"] != "ok" || s["last_sync"] == nil {
		t.Fatal(s)
	}
	for _, method := range []string{"tools.list", "actions.list"} {
		out, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := out.(map[string]any)["tools"].([]tool)
		i := slices.IndexFunc(tools, func(v tool) bool { return v.Name == sessionTool })
		if (i >= 0) != (method == "tools.list") {
			t.Fatal(method)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("discovery re-read the queue")
	}
}

func TestSessionLimitedPageAndOptionalTitlePrivacy(t *testing.T) {
	a, calls := readerSessionApp(t, func(_ *app, n int, _ string, w http.ResponseWriter) {
		fmt.Fprint(w, `{"count":20,"nextPageCursor":"another","results":[{"id":"one","title":"private-title","location":"later","category":"article","word_count":100,"reading_progress":0}]}`)
	})
	report := readSessionAtConnector(t, a, `{"minutes":1,"pages":1,"include_titles":false,"allow_partial":false}`)
	if !report.Queue.More || report.Queue.Loaded != 1 || report.Queue.Total != 20 || calls.Load() != 1 ||
		report.Finish.Finishes != 1 || report.Resume.Items[0].Title != "" || report.Finish.Items[0].Title != "" {
		t.Fatal(report)
	}
}

func TestSessionRefusesUnreliableQueueReadsAndReplacedClients(t *testing.T) {
	for _, mode := range []string{"body", "count", "duplicate", "location", "category", "repeated_cursor", "auth", "too_many", "limit", "cleared", "invalid_id", "alias", "missing"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := readerSessionApp(t, func(a *app, n int, _ string, w http.ResponseWriter) {
				if n == 1 {
					fmt.Fprint(w, `{"count":2,"results":[{"id":"a","location":"later","category":"article","word_count":20,"reading_progress":0}],"nextPageCursor":"again"}`)
					return
				}
				second := focusDoc("b", 120, "0.3")
				rows := []queueDocument{second}
				count := 2
				next := ""
				switch mode {
				case "body":
					fmt.Fprint(w, `{"count":2,"results":null}`)
					return
				case "count":
					count = 3
				case "duplicate":
					rows[0].ID = "a"
				case "location":
					rows[0].Location = "archive"
				case "category":
					rows[0].Category = "pdf"
				case "repeated_cursor":
					next = "again"
				case "auth":
					w.WriteHeader(401)
					return
				case "too_many":
					count = 53
					rows = make([]queueDocument, sessionPageSize+1)
					for i := range rows {
						rows[i] = focusDoc(fmt.Sprintf("other-%d", i), 20, "0")
					}
				case "limit":
					w.WriteHeader(429)
					return
				case "cleared":
					a.clearCredentials()
				case "invalid_id":
					rows[0].ID = "../private"
				case "alias":
					fmt.Fprint(w, `{"count":2,"results":[{"id":"b","ID":"a"}]}`)
					return
				case "missing":
					w.WriteHeader(204)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"count": count, "nextPageCursor": next, "results": rows})
			})
			text, err := a.callTool(t.Context(), sessionTool, json.RawMessage(`{"minutes":10,"category":"article"}`))
			if err == nil || text != "" || strings.Contains(err.Error(), "private") {
				t.Fatal(text, err)
			}
			if mode == "limit" && a.status()["state"] != "rate_limited" {
				t.Fatal(a.status())
			}
			if mode == "cleared" && (a.status()["last_sync"] != nil || a.status()["error"] != nil) {
				t.Fatal("mixed account status", a.status())
			}
		})
	}
}

func TestSessionRejectsInvalidPreferencesBeforeReading(t *testing.T) {
	a, calls := readerSessionApp(t, func(_ *app, _ int, _ string, w http.ResponseWriter) { w.WriteHeader(500) })
	for _, raw := range []string{
		`{}`, `{"minutes":0}`, `{"minutes":181}`, `{"minutes":1.5}`, `{"minutes":2,"minutes":3}`, `{"Minutes":3}`,
		`{"minutes":3,"location":"custom"}`, `{"minutes":3,"category":"video"}`, `{"minutes":3,"category":""}`,
		`{"minutes":1,"words_per_minute":0}`, `{"minutes":1,"words_per_minute":1201}`,
		`{"minutes":10,"pages":5}`, `{"minutes":10,"switch_minutes":-1}`,
		`{"minutes":10,"allow_partial":null}`, `{"minutes":10,"include_titles":null}`,
		`{"minutes":10,"max_documents":9}`, `{"minutes":10,"withHtmlContent":true}`,
	} {
		if _, err := a.callTool(t.Context(), sessionTool, json.RawMessage(raw)); !errors.Is(err, errSessionInput) {
			t.Fatal(raw, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, sessionTool, json.RawMessage(`{"minutes":5}`)); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
}

func TestResumePlanDoesNotChargeForSkippedDocuments(t *testing.T) {
	q := focusRequest(1)
	q.Partial = false
	q.Switch = 5
	r := focusResult(t, q, focusDoc("long", 1000, "0.5"), focusDoc("short", 10, "0"))
	if r.Resume.Finishes != 1 || r.Resume.ChangeMinutes != 0 || r.Resume.Items[0].ID != "short" {
		t.Fatal(r.Resume)
	}
}
