package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const periodInput = `{"from_month":"2027-12","through_month":"2028-05","tag_id":4,"correspondent_id":7,"document_type_id":3}`

func recordForPeriod(id int, date string) map[string]any {
	return map[string]any{"id": id, "created": date, "modified": "2028-06-15T09:03:00Z", "tags": []int{3, 4}, "document_type": 3, "correspondent": 7,
		"title": "private title", "content": "private OCR", "notes": []any{"private note"}, "original_file_name": "private.pdf"}
}

func periodPage(records []map[string]any, n int, next any) map[string]any {
	return map[string]any{"count": n, "next": next, "results": records}
}

func periodFixture(t *testing.T, serve func(int, url.Values) any) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/documents/" || r.Header.Get("Authorization") != "Token "+testToken {
			t.Error("unexpected write, path or authentication", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		q := r.URL.Query()
		if q.Get("ordering") != "id" || q.Get("page_size") != "25" || q.Get("query") != "" || q.Get("fields") == "" {
			t.Error("scope or metadata request changed", q)
		}
		for _, key := range strings.Split(q.Get("fields"), ",") {
			if !slices.Contains([]string{"id", "created", "modified", "tags", "correspondent", "document_type"}, key) {
				t.Error("requested private data", key)
			}
		}
		value := serve(int(calls.Add(1)), q)
		if code, ok := value.(int); ok {
			w.WriteHeader(code)
			fmt.Fprint(w, `{"error":"private server message"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if raw, ok := value.(string); ok {
			fmt.Fprint(w, raw)
			return
		}
		_ = json.NewEncoder(w).Encode(value)
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken)}, &calls
}

func callPeriods(t *testing.T, a *app, args string) periodReport {
	t.Helper()
	text, err := a.callTool(t.Context(), periodTool, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private", "OCR", ".pdf", testToken, "http://", "https://"} {
		if strings.Contains(text, secret) {
			t.Fatal("report leaked archive data", secret)
		}
	}
	var report periodReport
	if err := json.Unmarshal([]byte(text), &report); err != nil || len(report.Revision) != 64 {
		t.Fatal(err, text)
	}
	return report
}

func TestPeriodsRespectSavedDatesAndKeepZeroes(t *testing.T) {
	data := []map[string]any{
		recordForPeriod(3001, "2027-12-01"), recordForPeriod(3002, "2027-12-31T23:00:00-05:00"),
		recordForPeriod(3003, "2028-02-29"), recordForPeriod(3004, "2028-05-31"),
	}
	a, calls := periodFixture(t, func(_ int, q url.Values) any {
		for key, want := range map[string]string{
			"created__date__gte": "2027-12-01", "created__date__lte": "2028-05-31", "page": "1",
			"tags__id": "4", "correspondent__id": "7", "document_type__id": "3",
		} {
			if q.Get(key) != want {
				t.Errorf("%s = %q, want %q", key, q.Get(key), want)
			}
		}
		return periodPage(data, len(data), nil)
	})
	got := callPeriods(t, a, periodInput)
	if calls.Load() != 2 || got.Total != 4 || got.Met != 3 || got.Empty != 3 || got.Above != 1 || got.Short != 3 || got.Missing != 3 || len(got.Periods) != 6 {
		t.Fatal(got, calls.Load())
	}
	if got.Longest == nil || got.Longest.From != "2028-03" || got.Longest.Through != "2028-04" || got.Longest.Periods != 2 {
		t.Fatal(got.Longest)
	}
	for i, expected := range []int{2, 0, 1, 0, 0, 1} {
		if got.Periods[i].Matches != expected {
			t.Fatalf("month %d: %+v", i, got.Periods[i])
		}
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), `"document_id":3001`) || len(got.Documents) != 0 {
		t.Fatal("individual result in default output")
	}
	if a.status()["state"] != "ok" {
		t.Fatal(a.status())
	}
}

func TestPeriodGroupsAndTargetCount(t *testing.T) {
	data := []map[string]any{recordForPeriod(3, "2027-12-08"), recordForPeriod(5, "2028-02-29"), recordForPeriod(7, "2028-03-01")}
	a, _ := periodFixture(t, func(int, url.Values) any { return periodPage(data, 3, nil) })
	got := callPeriods(t, a, strings.TrimSuffix(periodInput, "}")+`,"period_months":3,"expected_per_period":2}`)
	if len(got.Periods) != 2 || got.Periods[0].Through != "2028-02" || got.Periods[1].From != "2028-03" || got.Periods[0].Matches != 2 ||
		got.Periods[1].Matches != 1 || got.Met != 1 || got.Short != 1 || got.Empty != 0 || got.Missing != 1 || got.Longest != nil {
		t.Fatal(got)
	}
	none, _ := periodFixture(t, func(int, url.Values) any { return periodPage([]map[string]any{}, 0, nil) })
	zero := callPeriods(t, none, periodInput)
	if zero.Total != 0 || zero.Longest == nil || zero.Longest.Periods != 6 || zero.Empty != 6 || zero.Met != 0 {
		t.Fatal(zero)
	}
}

func TestPeriodDetailsUseOnlyIDsAndArePinned(t *testing.T) {
	var change atomic.Bool
	a, calls := periodFixture(t, func(_ int, q url.Values) any {
		if q.Get("fields") != "id,created,modified,tags" {
			t.Error("unexpected metadata", q.Get("fields"))
		}
		page, _ := strconv.Atoi(q.Get("page"))
		rows := []map[string]any{}
		for i := (page - 1) * 25; i < min(29, page*25); i++ {
			date := "2028-02-29"
			if i == 28 && change.Load() {
				date = "2028-03-01"
			}
			rows = append(rows, recordForPeriod(i+1, date))
		}
		if page == 1 {
			return periodPage(rows, 29, "https://example.org/untrusted?page=2")
		}
		return periodPage(rows, 29, nil)
	})
	raw := `{"from_month":"2028-01","through_month":"2028-03","tag_id":4,"detail_period":"2028-02"}`
	first := callPeriods(t, a, raw)
	if first.Total != 29 || len(first.Documents) != periodDetailSize || first.Next != periodDetailSize || first.Documents[0].ID != 1 || calls.Load() != 4 {
		t.Fatal(first)
	}
	follow := strings.TrimSuffix(raw, "}") + fmt.Sprintf(`,"revision":%q,"offset":%d}`, first.Revision, first.Next)
	next := callPeriods(t, a, follow)
	if next.Documents[0].ID != int64(periodDetailSize+1) || next.Total != first.Total || next.Revision != first.Revision {
		t.Fatal(next)
	}
	change.Store(true)
	if out, err := a.callTool(t.Context(), periodTool, json.RawMessage(follow)); err == nil || out != "" {
		t.Fatal("mixed two snapshots")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if text, err := a.callTool(ctx, periodTool, json.RawMessage(raw)); text != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(text, err)
	}
}
