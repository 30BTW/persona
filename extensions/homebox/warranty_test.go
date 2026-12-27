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
	"sync"
	"testing"
)

func warrantyID(i int) string {
	return fmt.Sprintf("a0000000-0000-4000-8000-%012x", i)
}

func warrantyItemFixture(i int, date string) map[string]any {
	return map[string]any{
		"id": warrantyID(i), "name": fmt.Sprintf("private device %d", i),
		"serialNumber": "private serial", "assetId": "private asset", "warrantyDetails": "private prose",
		"archived": false, "notes": "private notes", "lifetimeWarranty": false, "warrantyExpires": date,
		"soldDate": "", "purchaseFrom": "private shop", "entityType": map[string]any{"isLocation": false},
		"updatedAt": "2026-01-01T01:02:03Z",
	}
}

type warrantyServer struct {
	mu     sync.Mutex
	assets map[string]string
	gets   []string
	code   int
	url    string
}

func newWarrantyServer(t *testing.T) *warrantyServer {
	t.Helper()
	s := &warrantyServer{assets: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || !strings.HasPrefix(r.URL.Path, "/api/v1/entities/") ||
			r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("unexpected operation")
			w.WriteHeader(400)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/entities/")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.gets = append(s.gets, id)
		if s.code != 0 {
			w.WriteHeader(s.code)
			return
		}
		if data, ok := s.assets[id]; ok {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, data)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	s.url = server.URL
	t.Cleanup(server.Close)
	return s
}

func (s *warrantyServer) put(i int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	s.raw(i, string(data))
}

func (s *warrantyServer) raw(i int, raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assets[warrantyID(i)] = raw
}

func (s *warrantyServer) app() *app {
	return &app{client: newClient(s.url, testToken), receipts: newWriteStore("")}
}

func warrantyQuery(n int) map[string]any {
	var ids []string
	for i := 1; i <= n; i++ {
		ids = append(ids, warrantyID(i))
	}
	return map[string]any{"entity_ids": ids, "as_of": "2028-02-28", "days": 2}
}

func warrantyCall(t *testing.T, a *app, name string, in map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": name, "args": in, "contribution": "homebox"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		return "", err
	}
	return out.(map[string]any)["text"].(string), nil
}

func warrantyReview(t *testing.T, a *app, in map[string]any) warrantyReport {
	t.Helper()
	text, err := warrantyCall(t, a, "homebox_warranty_dates", in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, testToken) || strings.Contains(text, "private serial") ||
		strings.Contains(text, "private notes") || strings.Contains(text, "private prose") ||
		strings.Contains(text, "private shop") || strings.Contains(text, warrantyID(1)) ||
		in["include_names"] != true && strings.Contains(text, "private device") {
		t.Fatal("unrequested inventory details in report")
	}
	var r warrantyReport
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWarrantyDatesCompareCivilDaysWithoutCoverageClaims(t *testing.T) {
	s := newWarrantyServer(t)
	for i, date := range []string{
		"2028-03-01", "2028-02-27", "2028-02-29", "2028-02-28", "2028-03-02", "", "", "2028-02-29", "2028-02-31", "2028-03-01", "2028-03-01", "2028-03-01",
	} {
		item := warrantyItemFixture(i+1, date)
		switch i + 1 {
		case 7, 8:
			item["lifetimeWarranty"] = true
		case 10:
			item["archived"] = true
		case 11:
			item["entityType"] = map[string]bool{"isLocation": true}
		case 12:
			item["soldDate"] = "2027-10-01"
		}
		s.put(i+1, item)
	}
	a := s.app()
	q := warrantyQuery(12)
	r := warrantyReview(t, a, q)
	want := []string{"upcoming", "past", "upcoming", "today", "later", "missing", "lifetime_flag", "conflict", "invalid_date", "archived", "location", "sale_recorded"}
	if len(r.Rows) != len(want) || !slices.Equal(r.Upcoming, []int{4, 3, 1}) || len(r.Revision) != 64 || r.Through != "2028-03-01" {
		t.Fatal(r)
	}
	for i, row := range r.Rows {
		if row.Number != i+1 || row.Status != want[i] {
			t.Error(i, row)
		}
	}
	if r.Rows[3].Days == nil || *r.Rows[3].Days != 0 || *r.Rows[1].Days != -1 || *r.Rows[0].Days != 2 ||
		r.Rows[6].Days != nil || r.Rows[7].Expires != "" || r.Rows[10].Exportable || !r.Rows[4].Exportable ||
		r.Counts["upcoming"] != 2 || r.Counts["today"] != 1 {
		t.Fatal(r)
	}
	if status := a.status(); status["state"] != "ok" || status["last_sync"] == nil {
		t.Fatal(status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.gets, q["entity_ids"].([]string)) {
		t.Fatalf("unexpected reads: %v", s.gets)
	}
}

func TestWarrantyIncompleteRecordsAndContradictoryFields(t *testing.T) {
	s := newWarrantyServer(t)
	fields := []string{"entityType", "lifetimeWarranty", "warrantyExpires", "archived", "soldDate"}
	for i, field := range fields {
		item := warrantyItemFixture(i+1, "2028-03-01")
		delete(item, field)
		s.put(i+1, item)
	}
	item := warrantyItemFixture(6, "2028-02-29")
	item["entityType"] = map[string]any{}
	s.put(6, item)
	item = warrantyItemFixture(7, "")
	item["warrantyExpires"] = nil
	s.put(7, item)
	a := s.app()
	q := warrantyQuery(7)
	r := warrantyReview(t, a, q)
	if len(r.Upcoming) != 0 || r.Counts["incomplete"] != 7 {
		t.Fatal(r)
	}
	for _, row := range r.Rows {
		if row.Exportable || row.Days != nil {
			t.Fatal(row)
		}
	}
	q["revision"], q["rows"] = r.Revision, []int{1}
	if text, err := warrantyCall(t, a, "homebox_warranty_calendar", q); err == nil || text != "" {
		t.Fatal("exported incomplete entries")
	}
}

func TestWarrantyResponsesValidateIdentityStructureAndEndpoint(t *testing.T) {
	s := newWarrantyServer(t)
	s.put(1, warrantyItemFixture(1, "2028-02-29"))
	a := s.app()
	good, _ := json.Marshal(warrantyItemFixture(2, "2028-03-01"))
	for _, bad := range []string{
		"null", "[]", "{}", "private error", string(good) + "{}",
		strings.Replace(string(good), warrantyID(2), warrantyID(1), 1),
		strings.Replace(string(good), `"archived":`, `"archived":true,"archived":`, 1),
		strings.Replace(string(good), `"warrantyExpires":`, `"WarrantyExpires":`, 1),
		strings.Replace(string(good), `"isLocation":`, `"isLocation":true,"isLocation":`, 1),
	} {
		s.raw(2, bad)
		text, err := warrantyCall(t, a, "homebox_warranty_dates", warrantyQuery(2))
		if text != "" || err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), s.url) {
			t.Fatal("partial or unredacted answer", text, err)
		}
	}
	for code, want := range map[int]error{401: errToken, 404: errNotFound, 429: errRateLimited} {
		s.mu.Lock()
		s.code = code
		s.mu.Unlock()
		text, err := warrantyCall(t, a, "homebox_warranty_dates", warrantyQuery(2))
		if text != "" || !errors.Is(err, want) {
			t.Error(code, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw, _ := json.Marshal(warrantyQuery(1))
	if _, err := a.callTool(ctx, "homebox_warranty_dates", raw); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestWarrantyConnectorOnlyListsReads(t *testing.T) {
	a := newWarrantyServer(t).app()
	for _, name := range []string{"homebox_warranty_dates", "homebox_warranty_calendar"} {
		for _, method := range []string{"tools.list", "actions.list"} {
			out, err := a.connector(t.Context(), method, nil)
			if err != nil {
				t.Fatal(err)
			}
			tools := out.(map[string]any)["tools"].([]tool)
			i := slices.IndexFunc(tools, func(v tool) bool { return v.Name == name })
			if (i >= 0) != (method == "tools.list") {
				t.Fatal(method, name)
			}
			if i >= 0 && tools[i].InputSchema["additionalProperties"] != false {
				t.Error(name)
			}
		}
		raw := json.RawMessage(fmt.Sprintf(`{"name":%q,"args":{}}`, name))
		if _, err := a.connector(t.Context(), "actions.describe", raw); err == nil {
			t.Fatal("read exposed as an action")
		}
	}
}

func TestWarrantyRequestShapeBeforeNetwork(t *testing.T) {
	s := newWarrantyServer(t)
	a := s.app()
	for _, patch := range []map[string]any{
		{"entity_ids": []string{warrantyID(1), strings.ToUpper(warrantyID(1))}},
		{"entity_ids": []string{}}, {"entity_ids": []string{"private"}}, {"entity_ids": warrantyQuery(13)["entity_ids"]},
		{"days": -1}, {"days": 366}, {"as_of": "2028-02-30"}, {"as_of": "9999-12-31"},
		{"days": nil}, {"include_names": nil}, {"include_names": "yes"}, {"Days": 2}, {"rows": []int{1}},
	} {
		q := warrantyQuery(1)
		for k, v := range patch {
			q[k] = v
		}
		if text, err := warrantyCall(t, a, "homebox_warranty_dates", q); err == nil || text != "" {
			t.Fatal(q)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.gets) > 0 {
		t.Fatal("invalid request touched inventory", s.gets)
	}
}
