package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
)

// These are the literal paths and marker emitted by healthhost. The two
// packages test opposite ends of the forwarding contract.
const offlineCacheForwardedPath = "/__health_compat/v1/assistant/health/offline-cache"

func TestCompatOfflineCacheForwardedRoutes(t *testing.T) {
	handler := newService(Options{}).program().HTTP
	for _, route := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/settings", "", http.StatusServiceUnavailable},
		{http.MethodPut, "/settings", `{"enabled":true,"revision":0}`, http.StatusServiceUnavailable},
		{http.MethodPut, "/summary", "", http.StatusForbidden},
		{http.MethodDelete, "?credential_id=self", "", http.StatusForbidden},
	} {
		t.Run(route.method+route.path, func(t *testing.T) {
			req := httptest.NewRequest(route.method, offlineCacheForwardedPath+route.path, strings.NewReader(route.body))
			req.Header.Set("X-Persona-Device-Id", "dev_iphone")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusNotFound {
				t.Fatalf("missing host marker: got %d, want 404", w.Code)
			}

			req.Header.Del("X-Persona-Device-Id")
			req.Header.Set("X-Persona-Health-Compat", "1")
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != route.status {
				t.Fatalf("marked request: got %d, want %d: %s", w.Code, route.status, w.Body)
			}

			req.Header.Add("X-Persona-Health-Compat", "1")
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusNotFound {
				t.Fatalf("duplicate host marker: got %d, want 404", w.Code)
			}
		})
	}
}

func TestCompatOfflineCacheSettingsLifecycle(t *testing.T) {
	svc, records, _ := newOfflineCacheTest(t)
	handler := svc.compatHTTP()
	settings := offlineCacheForwardedPath + "/settings"
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodGet, settings, "", nil), http.StatusOK,
		`{"enabled":false,"revision":0,"ttl_hours":48,"devices":[]}`)
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodPut, settings, `{"enabled":false,"revision":0}`, nil), http.StatusOK,
		`{"enabled":false,"revision":0,"ttl_hours":48,"purged":0}`)
	body := offlineCacheTestSummary(fixedNow, 4321)
	expectOfflineCacheError(t, uploadOfflineCacheTestSummary(t, handler, "dev_one", body), http.StatusConflict, "offline_cache_disabled")

	enableOfflineCacheTest(t, handler)
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodPut, settings, `{"enabled":true,"revision":1}`, nil), http.StatusOK,
		`{"enabled":true,"revision":1,"ttl_hours":48,"purged":0}`)
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodPut, settings, `{"enabled":false,"revision":0}`, nil), http.StatusConflict,
		`{"error":"Health offline cache settings changed concurrently.","code":"revision_conflict","settings":{"enabled":true,"revision":1}}`)

	checkOfflineCacheJSON(t, uploadOfflineCacheTestSummary(t, handler, "dev_one", body), http.StatusOK,
		fmt.Sprintf(`{"unchanged":false,"as_of":%q,"expires_at":%q,"metrics_count":2,"payload_bytes":%d}`,
			fixedNow.Format(time.RFC3339), fixedNow.Add(48*time.Hour).Format(time.RFC3339), len(body)))

	// A fresh service bound to the same installation reads the persisted records.
	restarted := startOfflineCacheTest(t, records, healthtest.NewClock(fixedNow)).compatHTTP()
	checkOfflineCacheJSON(t, compatTestRequest(t, restarted, http.MethodGet, settings, "", nil), http.StatusOK,
		fmt.Sprintf(`{"enabled":true,"revision":1,"ttl_hours":48,"devices":[{"credential_id":"dev_one","device_name":"Test iPhone","as_of":%q,"expires_at":%q,"metrics_count":2,"payload_bytes":%d}]}`,
			fixedNow.Format(time.RFC3339), fixedNow.Add(48*time.Hour).Format(time.RFC3339), len(body)))

	// A new device commits after the disable's scan but before its commit.
	// The retry must account for that row in the same atomic purge.
	records.beforeCommit = func() {
		row := records.rows[offlineCacheSummaryPrefix+"dev_one"]
		key := offlineCacheSummaryPrefix + "dev_racing"
		records.put(key, base64.StdEncoding.EncodeToString([]byte(key)), row.DataB64)
	}
	checkOfflineCacheJSON(t, compatTestRequest(t, restarted, http.MethodPut, settings, `{"enabled":false,"revision":1}`, nil), http.StatusOK,
		`{"enabled":false,"revision":2,"ttl_hours":48,"purged":2}`)
	if _, ok := records.rows["items"]; !ok || len(records.rows) != 2 {
		t.Fatalf("purge must leave the settings row and unrelated intake state, got keys %v", slices.Sorted(maps.Keys(records.rows)))
	}
	expectOfflineCacheError(t, uploadOfflineCacheTestSummary(t, restarted, "dev_one", body), http.StatusConflict, "offline_cache_disabled")
	checkOfflineCacheJSON(t, compatTestRequest(t, restarted, http.MethodGet, settings, "", nil), http.StatusOK,
		`{"enabled":false,"revision":2,"ttl_hours":48,"devices":[]}`)
	checkOfflineCacheJSON(t, compatTestRequest(t, restarted, http.MethodPut, settings, `{"enabled":true,"revision":2}`, nil), http.StatusOK,
		`{"enabled":true,"revision":3,"ttl_hours":48,"purged":0}`)
	checkOfflineCacheJSON(t, compatTestRequest(t, restarted, http.MethodGet, settings, "", nil), http.StatusOK,
		`{"enabled":true,"revision":3,"ttl_hours":48,"devices":[]}`)
}

func TestCompatOfflineCacheSummaryDedupeAndExpiry(t *testing.T) {
	svc, records, clock := newOfflineCacheTest(t)
	handler := svc.compatHTTP()
	enableOfflineCacheTest(t, handler)
	day := fixedNow.Add(-10 * time.Minute)
	first := uploadOfflineCacheTestSummary(t, handler, "dev_one", offlineCacheTestSummary(day, 4321))
	if first.Code != http.StatusOK {
		t.Fatalf("first upload: got %d %s", first.Code, first.Body)
	}
	newer := day.Add(time.Minute)
	body := offlineCacheTestSummary(newer, 4321)
	checkOfflineCacheJSON(t, uploadOfflineCacheTestSummary(t, handler, "dev_one", body), http.StatusOK,
		fmt.Sprintf(`{"unchanged":true,"as_of":%q,"expires_at":%q,"metrics_count":2,"payload_bytes":%d}`,
			newer.Format(time.RFC3339), newer.Add(48*time.Hour).Format(time.RFC3339), len(body)))
	stale := uploadOfflineCacheTestSummary(t, handler, "dev_one", offlineCacheTestSummary(day, 9999))
	if stale.Code != http.StatusOK || !strings.Contains(stale.Body.String(), `"unchanged":true`) {
		t.Fatalf("old upload: got %d %s", stale.Code, stale.Body)
	}
	raw, err := base64.StdEncoding.DecodeString(records.rows[offlineCacheSummaryPrefix+"dev_one"].DataB64)
	var stored offlineCacheSummary
	if err != nil || json.Unmarshal(raw, &stored) != nil || !stored.AsOf.Equal(newer) ||
		stored.CredentialID != "dev_one" || stored.ClientHint != "ios-app/3.0+400" ||
		!strings.Contains(string(stored.RowsJSON), `"steps":4321`) {
		t.Fatalf("wrong persisted snapshot: %s", raw)
	}
	clock.Set(newer.Add(48 * time.Hour))
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodGet, offlineCacheForwardedPath+"/settings", "", nil), http.StatusOK,
		`{"enabled":true,"revision":1,"ttl_hours":48,"devices":[]}`)
	fresh := uploadOfflineCacheTestSummary(t, handler, "dev_two", offlineCacheTestSummary(clock.Now(), 4321))
	if fresh.Code != http.StatusOK {
		t.Fatalf("fresh upload: got %d %s", fresh.Code, fresh.Body)
	}
	if err := svc.currentOfflineCache().prune(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	_, hasExpired := records.rows[offlineCacheSummaryPrefix+"dev_one"]
	_, hasFresh := records.rows[offlineCacheSummaryPrefix+"dev_two"]
	if hasExpired || !hasFresh {
		t.Fatalf("prune must remove only expired snapshots, got keys %v", slices.Sorted(maps.Keys(records.rows)))
	}
}

func TestCompatOfflineCacheDeleteScopes(t *testing.T) {
	svc, records, clock := newOfflineCacheTest(t)
	handler := svc.compatHTTP()
	enableOfflineCacheTest(t, handler)
	for _, device := range []string{"dev_one", "dev_two", "dev_three", "dev_four"} {
		w := uploadOfflineCacheTestSummary(t, handler, device, offlineCacheTestSummary(fixedNow, 4321))
		if w.Code != http.StatusOK {
			t.Fatalf("upload: got %d %s", w.Code, w.Body)
		}
	}
	clock.Set(fixedNow.Add(48 * time.Hour))
	for _, tc := range []struct {
		query, device, expected string
	}{
		{"?credential_id=self", "dev_one", `{"deleted":1}`},
		{"?credential_id=self", "dev_one", `{"deleted":0}`},
		{"?credential_id=dev_two", "", `{"deleted":1}`},
		{"?credential_id=dev_two", "", `{"deleted":0}`},
		{"", "", `{"deleted":2}`},
		{"", "", `{"deleted":0}`},
	} {
		checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodDelete, offlineCacheForwardedPath+tc.query, "",
			map[string]string{"X-Persona-Device-Id": tc.device}), http.StatusOK, tc.expected)
	}
	if _, ok := records.rows["items"]; !ok || len(records.rows) != 2 {
		t.Fatalf("delete must physically remove only the summary rows, got keys %v", slices.Sorted(maps.Keys(records.rows)))
	}
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodGet, offlineCacheForwardedPath+"/settings", "", nil), http.StatusOK,
		`{"enabled":true,"revision":1,"ttl_hours":48,"devices":[]}`)
}

func TestCompatOfflineCacheRejectsInvalidRequests(t *testing.T) {
	svc, records, _ := newOfflineCacheTest(t)
	handler := svc.compatHTTP()
	enableOfflineCacheTest(t, handler)
	settings := offlineCacheForwardedPath + "/settings"
	summary := offlineCacheForwardedPath + "/summary"
	body := offlineCacheTestSummary(fixedNow, 4321)
	for _, invalid := range []string{
		`{}`, `null`, `{"enabled":null,"revision":1}`, `{"enabled":true,"revision":-1}`,
		`{"enabled":true,"revision":1,"extra":true}`, `{"enabled":true,"revision":1}{}`,
		`{"enabled":true,"enabled":false,"revision":1}`, strings.Repeat(" ", 4097),
	} {
		expectOfflineCacheError(t, compatTestRequest(t, handler, http.MethodPut, settings, invalid, nil),
			http.StatusBadRequest, "invalid_offline_cache_settings")
	}
	for _, tc := range []struct{ name, body string }{
		{"broken JSON", `{`},
		{"null", `null`},
		{"trailing value", body + "{}"},
		{"string metric", strings.Replace(body, `"steps":4321`, `"steps":"4321"`, 1)},
		{"metric bounds", strings.Replace(body, `"steps":4321`, `"steps":200001`, 1)},
		{"duplicate metric key", strings.Replace(body, `"steps":4321`, `"steps":1,"steps":2`, 1)},
		{"duplicate metric list entry", strings.Replace(body, `"steps","heart_rate"`, `"steps","steps","heart_rate"`, 1)},
		{"undeclared metric", strings.Replace(body, `"steps":4321`, `"weight":0`, 1)},
		{"null metric", strings.Replace(body, `"steps":4321`, `"steps":null`, 1)},
		{"heart rate bounds", strings.Replace(body, `"average":65`, `"average":65,"min":70`, 1)},
		{"unknown heart rate field", strings.Replace(body, `"average":65`, `"average":65,"bogus":1`, 1)},
		{"window bounds", strings.Replace(body, `"window_days":90`, `"window_days":91`, 1)},
		{"invalid time zone", strings.Replace(body, `"UTC"`, `"Invalid/Timezone"`, 1)},
		{"date after as_of", strings.Replace(body, fmt.Sprintf("%q:", fixedNow.Format(time.DateOnly)), `"2026-12-24":`, 1)},
		{"expired snapshot", offlineCacheTestSummary(fixedNow.Add(-49*time.Hour), 4321)},
		{"future snapshot", offlineCacheTestSummary(fixedNow.Add(6*time.Minute), 4321)},
		{"body supplied identity", body[:len(body)-1] + `,"credential_id":"dev_other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectOfflineCacheError(t, uploadOfflineCacheTestSummary(t, handler, "dev_one", tc.body), http.StatusBadRequest, "invalid_offline_cache_summary")
		})
	}
	expectOfflineCacheError(t, uploadOfflineCacheTestSummary(t, handler, "dev_one", strings.Repeat(" ", (256<<10)+1)),
		http.StatusRequestEntityTooLarge, "payload_too_large")
	for _, headers := range []map[string]string{
		{"X-Persona-Device": "dev_forged"}, {"X-Persona-Device-Id": "extension:fake"},
		{"X-Persona-Device-Id": "dev_one,dev_two"}, {"X-Persona-Device-Id": "dev_other/../dev_one"},
		{"X-Persona-Device-Id": strings.Repeat("x", 129)},
	} {
		expectOfflineCacheError(t, compatTestRequest(t, handler, http.MethodPut, summary, body, headers),
			http.StatusForbidden, "paired_device_required")
	}
	req := httptest.NewRequest(http.MethodPut, summary, strings.NewReader(body))
	req.Header.Set("X-Persona-Health-Compat", "1")
	req.Header.Add("X-Persona-Device-Id", "dev_one")
	req.Header.Add("X-Persona-Device-Id", "dev_two")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	expectOfflineCacheError(t, w, http.StatusForbidden, "paired_device_required")
	expectOfflineCacheError(t, compatTestRequest(t, handler, http.MethodPut, summary, body,
		map[string]string{"X-Persona-Device-Id": "dev_one", "X-Persona-Client": "ipad-app/3.0"}),
		http.StatusForbidden, "unsupported_platform")
	expectOfflineCacheError(t, compatTestRequest(t, handler, http.MethodDelete, offlineCacheForwardedPath+"?credential_id=self",
		"", map[string]string{"X-Persona-Device": "dev_forged"}), http.StatusForbidden, "paired_device_required")
	for _, query := range []string{
		"?credential_id=%", "?credential_id=dev_one&credential_id=dev_two", "?credential_id=extension:other",
		"?credential_id=" + url.QueryEscape("dev one"), "?credential_id=" + strings.Repeat("x", 129),
	} {
		expectOfflineCacheError(t, compatTestRequest(t, handler, http.MethodDelete, offlineCacheForwardedPath+query, "", nil),
			http.StatusBadRequest, "invalid_credential_id")
	}
	if len(records.rows) != 2 {
		t.Fatalf("invalid requests mutated storage: %v", slices.Sorted(maps.Keys(records.rows)))
	}
}

func TestCompatOfflineCacheLargestDailySummaryFitsRecord(t *testing.T) {
	svc, records, _ := newOfflineCacheTest(t)
	handler := svc.compatHTTP()
	enableOfflineCacheTest(t, handler)
	metrics := slices.Sorted(maps.Keys(offlineCacheMetricBounds))
	row := map[string]any{}
	for _, metric := range metrics {
		row[metric] = 0.0000010000000000000002
	}
	row["heart_rate"] = map[string]float64{"min": 0.0000010000000000000002, "average": 0.0000010000000000000002, "max": 0.0000010000000000000002}
	rows := map[string]map[string]any{}
	for offset := range 90 {
		rows[fixedNow.AddDate(0, 0, -offset).Format(time.DateOnly)] = row
	}
	body, err := json.Marshal(map[string]any{
		"as_of": fixedNow.Format(time.RFC3339), "time_zone": "UTC", "window_days": 90, "metrics": metrics, "rows": rows,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := uploadOfflineCacheTestSummary(t, handler, "dev_one", string(body)+strings.Repeat(" ", (256<<10)-len(body)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"payload_bytes":262144`) {
		t.Fatalf("full 90-day snapshot rejected: %d %s", w.Code, w.Body)
	}
	rowBytes, err := base64.StdEncoding.DecodeString(records.rows[offlineCacheSummaryPrefix+"dev_one"].DataB64)
	if err != nil || len(rowBytes) == 0 || len(rowBytes) > ext.RecordValueBytes {
		t.Fatalf("normalized record size = %d, error = %v", len(rowBytes), err)
	}
}

func checkOfflineCacheJSON(t *testing.T, w *httptest.ResponseRecorder, status int, expected string) {
	t.Helper()
	var got, want any
	if w.Code != status || w.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, expected)
	}
}

func expectOfflineCacheError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]any
	if w.Code != status || w.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != code || body["error"] == "" ||
		(status == http.StatusForbidden && body["delivered"] != "none") {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, code)
	}
}

func enableOfflineCacheTest(t *testing.T, handler http.Handler) {
	t.Helper()
	checkOfflineCacheJSON(t, compatTestRequest(t, handler, http.MethodPut, offlineCacheForwardedPath+"/settings", `{"enabled":true,"revision":0}`, nil),
		http.StatusOK, `{"enabled":true,"revision":1,"ttl_hours":48,"purged":0}`)
}

func offlineCacheTestSummary(asOf time.Time, steps int) string {
	return fmt.Sprintf(`{"as_of":%q,"time_zone":"UTC","window_days":90,"metrics":["steps","heart_rate"],"rows":{%q:{"steps":%d,"heart_rate":{"average":65}}}}`,
		asOf.Format(time.RFC3339), asOf.Format(time.DateOnly), steps)
}

func uploadOfflineCacheTestSummary(t *testing.T, handler http.Handler, device, body string) *httptest.ResponseRecorder {
	t.Helper()
	return compatTestRequest(t, handler, http.MethodPut, offlineCacheForwardedPath+"/summary", body,
		map[string]string{"X-Persona-Device-Id": device, "X-Persona-Device": device, "X-Persona-Device-Name": "Test iPhone", "X-Persona-Client": "ios-app/3.0+400"})
}

type offlineCacheTestRecords struct {
	mu           sync.Mutex
	high         int64
	rows         map[string]wire.StorageRecord
	beforeCommit func()
}

func newOfflineCacheTest(t *testing.T) (*service, *offlineCacheTestRecords, *healthtest.Clock) {
	t.Helper()
	records := &offlineCacheTestRecords{rows: map[string]wire.StorageRecord{}}
	records.put("items", base64.StdEncoding.EncodeToString([]byte("items")), base64.StdEncoding.EncodeToString([]byte("{}")))
	clock := healthtest.NewClock(fixedNow)
	return startOfflineCacheTest(t, records, clock), records, clock
}

func startOfflineCacheTest(t *testing.T, records *offlineCacheTestRecords, clock *healthtest.Clock) *service {
	t.Helper()
	svc := newService(Options{Clock: clock})
	host := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(p *wire.InitializeParams) {
		p.Hub.OwnerRef = "owner-test"
		p.Hub.InstallationRef = "install-test"
		p.Granted.Storage = &wire.StoragePermission{Records: []string{"state"}}
	})
	host.Answer("storage.request", func(json.RawMessage) (any, error) {
		return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:abcdefghijklmnopqrst", time.Now().UnixNano())}, nil
	})
	host.Answer("storage.records.get", records.get)
	host.Answer("storage.records.scan", records.scan)
	host.Answer("storage.records.commit", records.commit)
	return svc
}

func (r *offlineCacheTestRecords) put(key, sortKey, data string) {
	r.high++
	seq := ext.RecordSequence(r.high)
	r.rows[key] = wire.StorageRecord{Key: key, Revision: seq, Seq: seq, SortKeyB64: sortKey, DataB64: data}
}

func (r *offlineCacheTestRecords) get(raw json.RawMessage) (any, error) {
	var p wire.RecordsGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := wire.RecordsGetResult{HighSeq: ext.RecordSequence(r.high), Consumed: len(p.Keys)}
	for _, key := range p.Keys {
		row, found := r.rows[key]
		lookup := wire.RecordLookup{Key: key, Found: found}
		if found {
			lookup.Record = &row
		}
		out.Results = append(out.Results, lookup)
	}
	return out, nil
}

func (r *offlineCacheTestRecords) scan(raw json.RawMessage) (any, error) {
	var p wire.RecordsScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	lower, _ := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, _ := base64.StdEncoding.DecodeString(p.UpperB64)
	rows := []wire.StorageRecord{}
	for _, key := range slices.Sorted(maps.Keys(r.rows)) {
		row := r.rows[key]
		sortKey, _ := base64.StdEncoding.DecodeString(row.SortKeyB64)
		if (len(lower) == 0 || string(sortKey) >= string(lower)) && (len(upper) == 0 || string(sortKey) < string(upper)) {
			rows = append(rows, row)
		}
	}
	offset, _ := strconv.Atoi(p.Cursor)
	end := min(offset+2, len(rows))
	out := wire.RecordsScanResult{HighSeq: ext.RecordSequence(r.high), Records: rows[offset:end], HasMore: end < len(rows)}
	if out.HasMore {
		out.NextCursor = strconv.Itoa(end)
	}
	return out, nil
}

func (r *offlineCacheTestRecords) commit(raw json.RawMessage) (any, error) {
	var p wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if before := r.beforeCommit; before != nil {
		r.beforeCommit = nil
		before()
	}
	for _, guard := range p.Guards {
		if guard.ExpectedHighSeq != ext.RecordSequence(r.high) {
			return nil, &ext.Error{Code: "storage_conflict", Message: "collection changed after scan"}
		}
	}
	for _, op := range p.Ops {
		row, found := r.rows[op.Key]
		if (!found && op.ExpectedRevision != "0") || (found && op.ExpectedRevision != row.Seq) {
			return nil, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
		}
	}
	for _, op := range p.Ops {
		switch op.Op {
		case "put":
			r.put(op.Key, *op.SortKeyB64, *op.DataB64)
		case "remove":
			delete(r.rows, op.Key)
			r.high++
		}
	}
	return wire.RecordsCommitResult{RequestID: p.RequestID, State: "committed", NextPart: p.PartCount}, nil
}
