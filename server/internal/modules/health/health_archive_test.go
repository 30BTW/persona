package health

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The Health archive's routes on the real store (docs/assistant/health-archive.md).

func archiveHarness(t *testing.T) *Service {
	t.Helper()
	d, err := db.Open(context.Background(), newDatabase(t), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return newServiceOn(t, newFakeHub(), d)
}

func archiveTestBatch(id string, n, from int, mut ...func(map[string]any)) string {
	var samples []map[string]any
	for i := from; i < from+n; i++ {
		at := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		samples = append(samples, map[string]any{"uuid": fmt.Sprintf("3C1E0000-0000-4000-8000-%012d", i), "start": at, "end": at,
			"value": 0.97, "unit": "%", "source": 0, "device": 0, "metadata": map[string]any{"HKWasUserEntered": true}})
	}
	b := map[string]any{"v": 1, "batch_id": id,
		"stream":  map[string]any{"install_id": "install-1", "time_zone": "Europe/Berlin", "device_model": "iPhone00,0", "os_version": "0.0", "app_version": "1.0"},
		"trigger": "foreground", "type": "oxygen_saturation", "kind": "quantity", "generation": 0, "phase": "backfill", "complete": false,
		"anchor": "a1.x", "sources": []any{map[string]any{"bundle_id": "com.apple.health.x", "name": "Apple Watch", "version": "0.0"}},
		"devices": []any{map[string]any{"name": "Apple Watch", "model": "Watch", "hardware": "Watch0,0", "product_type": "Watch0,0"}},
		"samples": samples}
	for _, m := range mut {
		m(b)
	}
	out, _ := json.Marshal(b)
	return string(out)
}

func archiveOn(t *testing.T, s *Service) {
	t.Helper()
	if w := intakeHTTP(s, "PUT", "/api/v1/assistant/health/archive/settings", `{"enabled":true,"revision":0}`, "full"); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"enabled":true,"revision":1`) {
		t.Fatalf("switch on: %d %s", w.Code, w.Body)
	}
}

func TestHealthArchiveSwitchIsOffByDefaultAndRevisioned(t *testing.T) {
	s := archiveHarness(t)
	if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/settings", "", "scoped"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"enabled":false,"revision":0}` {
		t.Fatalf("default: %d %s", w.Code, w.Body)
	}
	if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", archiveTestBatch("b1", 1, 0), "full"); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "health_archive_disabled") {
		t.Fatalf("upload while off: %d %s", w.Code, w.Body)
	}
	if w := intakeHTTP(s, "PUT", "/api/v1/assistant/health/archive/settings", `{"enabled":true,"revision":0}`, "scoped"); w.Code != http.StatusForbidden {
		t.Fatalf("a scoped credential switched it: %d", w.Code)
	}
	archiveOn(t, s)
	if w := intakeHTTP(s, "PUT", "/api/v1/assistant/health/archive/settings", `{"enabled":false,"revision":0}`, "full"); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"settings":{"enabled":true,"revision":1}`) {
		t.Fatalf("stale revision: %d %s", w.Code, w.Body)
	}
}

func TestHealthArchiveUploadAndRead(t *testing.T) {
	s := archiveHarness(t)
	archiveOn(t, s)
	// gzip, as the phone sends it
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write([]byte(archiveTestBatch("b1", 3, 0)))
	_ = zw.Close()
	r := httptest.NewRequest("POST", "/api/v1/assistant/health/archive/batches", &z)
	r.Header.Set(RoleHeader, "full")
	r.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var res assistantwire.HealthArchiveBatchResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Inserted != 3 || res.Duplicate {
		t.Fatalf("gzip upload: %d %s", w.Code, w.Body)
	}
	// The same batch again: its first answer.
	if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", archiveTestBatch("b1", 3, 0), "full"); w.Code != 200 || !strings.Contains(w.Body.String(), `"duplicate":true`) {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	for _, role := range []string{"scoped", "extension", "readonly", "answer"} {
		if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", archiveTestBatch("b2", 1, 9), role); w.Code != http.StatusForbidden {
			t.Fatalf("upload by %s: %d", role, w.Code)
		}
	}
	for _, role := range []string{"readonly", "answer"} {
		if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes", "", role); w.Code != http.StatusForbidden {
			t.Fatalf("read by %s: %d", role, w.Code)
		}
	}
	w = intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes?after=0&limit=2", "", "scoped")
	var page assistantwire.HealthArchiveChanges
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Changes) != 2 || !page.HasMore {
		t.Fatalf("changes: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, want := range []string{`"uuid":"3C1E0000-0000-4000-8000-000000000000"`, `"type":"oxygen_saturation"`, `"start":"2026-11-27T00:00:00.000Z"`,
		`"tz":"Europe/Berlin"`, `"tz_source":"stream"`, `"value":0.97`, `"unit":"%"`, `"source_bundle_id":"com.apple.health.x"`,
		`"source_name":"Apple Watch"`, `"source_version":"0.0"`, `"device":{"name":"Apple Watch","model":"Watch","hardware":"Watch0,0","product_type":"Watch0,0"}`,
		`"metadata":{"HKWasUserEntered":true}`, `"op":"upsert"`} {
		if !strings.Contains(body, want) {
			t.Errorf("changes lack %s: %s", want, body)
		}
	}
	w = intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes?after="+page.Next, "", "extension")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"has_more":false`) || strings.Count(w.Body.String(), `"uuid"`) != 1 {
		t.Fatalf("next page: %d %s", w.Code, w.Body)
	}
	w = intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/samples?type=oxygen_saturation&start=2026-11-27T00:01:00Z&end=2026-11-28T00:00:00Z", "", "scoped")
	var samples assistantwire.HealthArchiveSamplePage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &samples) != nil || len(samples.Samples) != 2 || samples.HighWater == "0" {
		t.Fatalf("samples: %d %s", w.Code, w.Body)
	}
	if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/batches/b1", "", "scoped"); w.Code != 200 || !strings.Contains(w.Body.String(), `"inserted":3`) {
		t.Fatalf("batch status: %d %s", w.Code, w.Body)
	}
	if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/batches/nope", "", "full"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown batch: %d", w.Code)
	}
	w = intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/status", "", "scoped")
	var st assistantwire.HealthArchiveStatus
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil || !st.Enabled || st.Live != 3 || len(st.Streams) != 1 ||
		st.Streams[0].Types[0].Anchor != "a1.x" || st.Streams[0].Types[0].Phase != assistantwire.HealthArchiveBackfill {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
}

func TestHealthArchiveRefusesMalformedBatchesButNoTypes(t *testing.T) {
	s := archiveHarness(t)
	archiveOn(t, s)
	bad := []func(map[string]any){
		func(b map[string]any) { b["v"] = 2 },
		func(b map[string]any) { b["batch_id"] = "bad id" },
		func(b map[string]any) { b["type"] = "not a name" },
		func(b map[string]any) { b["trigger"] = "whenever" },
		func(b map[string]any) { b["phase"] = "done" },
		func(b map[string]any) { b["samples"].([]map[string]any)[0]["uuid"] = "x" },
		func(b map[string]any) { b["samples"].([]map[string]any)[0]["source"] = 5 },
		func(b map[string]any) { b["samples"].([]map[string]any)[0]["end"] = "2026-11-26T00:00:00Z" },
		func(b map[string]any) { b["samples"].([]map[string]any)[0]["start"] = "2999-01-01T00:00:00Z" },
		func(b map[string]any) { b["samples"].([]map[string]any)[0]["metadata"] = []any{1} },
		func(b map[string]any) { b["deleted"] = []string{"nope"} },
	}
	for i, m := range bad {
		if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", archiveTestBatch(fmt.Sprintf("bad%d", i), 1, 0, m), "full"); w.Code != http.StatusBadRequest {
			t.Errorf("malformed batch %d: %d %s", i, w.Code, w.Body)
		}
	}
	// A type and a class this hub has never heard of are kept: there is no allow-list.
	ecg := archiveTestBatch("ecg", 1, 50, func(b map[string]any) {
		b["type"], b["kind"] = "electrocardiogram", "electrocardiogram"
		sm := b["samples"].([]map[string]any)[0]
		sm["value"], sm["unit"] = nil, ""
		sm["extra"] = map[string]any{"classification": "sinusRhythm", "voltage": []float64{0.1, 0.2}}
	})
	if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", ecg, "full"); w.Code != 200 {
		t.Fatalf("ECG: %d %s", w.Code, w.Body)
	}
	newer := archiveTestBatch("newer", 1, 60, func(b map[string]any) { b["type"], b["kind"] = "a_future_type", "a_future_class" })
	if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", newer, "full"); w.Code != 200 {
		t.Fatalf("future type: %d %s", w.Code, w.Body)
	}
	w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes?types=electrocardiogram", "", "full")
	if !strings.Contains(w.Body.String(), `"extra":{"classification":"sinusRhythm","voltage":[0.1,0.2]}`) || !strings.Contains(w.Body.String(), `"value":null`) {
		t.Fatalf("ECG kept: %s", w.Body)
	}
	for _, q := range []string{"?after=-1", "?limit=0", "?limit=2001", "?types=a,b%20c"} {
		if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes"+q, "", "full"); w.Code != http.StatusBadRequest {
			t.Errorf("changes%s: %d", q, w.Code)
		}
	}
	for _, q := range []string{"", "?type=x&start=yesterday", "?type=x&cursor=%21", "?type=x&start=2026-11-28T00:00:00Z&end=2026-11-27T00:00:00Z", "?type=x&include_deleted=maybe"} {
		if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/samples"+q, "", "full"); w.Code != http.StatusBadRequest {
			t.Errorf("samples%s: %d", q, w.Code)
		}
	}
	big := strings.Repeat("x", archiveMaxDecoded+1)
	if w := intakeHTTP(s, "POST", "/api/v1/assistant/health/archive/batches", big, "full"); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", w.Code)
	}
	r := httptest.NewRequest("POST", "/api/v1/assistant/health/archive/batches", strings.NewReader("{}"))
	r.Header.Set(RoleHeader, "full")
	r.Header.Set("Content-Encoding", "br")
	rw := httptest.NewRecorder()
	s.ServeHTTP(rw, r)
	if rw.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unknown encoding: %d", rw.Code)
	}
}

// TestHealthArchiveGzipBombIsRefused: a small gzip body that inflates past the decoded limit is refused.
func TestHealthArchiveGzipBombIsRefused(t *testing.T) {
	s := archiveHarness(t)
	archiveOn(t, s)
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	chunk := bytes.Repeat([]byte(" "), 1<<20)
	for range archiveMaxDecoded>>20 + 1 {
		_, _ = zw.Write(chunk)
	}
	_ = zw.Close()
	if z.Len() > archiveMaxGzip {
		t.Fatalf("test body too big: %d", z.Len())
	}
	r := httptest.NewRequest("POST", "/api/v1/assistant/health/archive/batches", &z)
	r.Header.Set(RoleHeader, "full")
	r.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("gzip bomb: %d", w.Code)
	}
}

type memStrengthArchiveStore struct {
	memStore
	exercises []assistantwire.StrengthExercise
	drafts    map[string]assistantwire.StrengthDraft
	workouts  map[string]assistantwire.StrengthWorkout
	sets      []assistantwire.StrengthSet
}

func (m *memStrengthArchiveStore) HealthArchiveWrite(context.Context, assistantwire.HealthArchiveBatch, time.Time) (assistantwire.HealthArchiveBatchResult, error) {
	return assistantwire.HealthArchiveBatchResult{}, nil
}
func (m *memStrengthArchiveStore) HealthArchiveBatchStatus(context.Context, assistantwire.HealthArchiveBatchID) (assistantwire.HealthArchiveBatchStatus, bool, error) {
	return assistantwire.HealthArchiveBatchStatus{}, false, nil
}
func (m *memStrengthArchiveStore) HealthArchiveChanges(context.Context, assistantwire.HealthArchiveSeq, int, []assistantwire.HealthArchiveSampleType) (assistantwire.HealthArchiveChanges, error) {
	return assistantwire.HealthArchiveChanges{}, nil
}
func (m *memStrengthArchiveStore) HealthArchiveSamples(context.Context, assistantwire.HealthArchiveSampleQuery) (assistantwire.HealthArchiveSamplePage, error) {
	return assistantwire.HealthArchiveSamplePage{}, nil
}
func (m *memStrengthArchiveStore) HealthArchiveStatus(context.Context) (assistantwire.HealthArchiveStatus, error) {
	return assistantwire.HealthArchiveStatus{}, nil
}
func (m *memStrengthArchiveStore) HealthStrengthExercises(context.Context, bool) ([]assistantwire.StrengthExercise, error) {
	return append([]assistantwire.StrengthExercise(nil), m.exercises...), nil
}
func (m *memStrengthArchiveStore) HealthStrengthExerciseSave(_ context.Context, e assistantwire.StrengthExercise) (assistantwire.StrengthExercise, bool, error) {
	for i := range m.exercises {
		if m.exercises[i].ID == e.ID {
			m.exercises[i] = e
			return e, false, nil
		}
	}
	m.exercises = append(m.exercises, e)
	return e, true, nil
}
func (m *memStrengthArchiveStore) HealthStrengthExerciseLink(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (m *memStrengthArchiveStore) HealthStrengthExerciseDelete(context.Context, string) (bool, error) {
	return false, nil
}
func (m *memStrengthArchiveStore) HealthStrengthSetAdd(_ context.Context, rows []assistantwire.StrengthSet) ([]assistantwire.StrengthSet, error) {
	m.sets = append(m.sets, rows...)
	return rows, nil
}
func (m *memStrengthArchiveStore) HealthStrengthSetUndo(context.Context, string) (*assistantwire.StrengthSet, bool, error) {
	return nil, false, nil
}
func (m *memStrengthArchiveStore) HealthStrengthSets(context.Context, assistantwire.StrengthSetFilter) ([]assistantwire.StrengthSet, error) {
	return append([]assistantwire.StrengthSet(nil), m.sets...), nil
}
func (m *memStrengthArchiveStore) HealthStrengthWorkoutAdd(context.Context, assistantwire.StrengthWorkout) (int, error) {
	return 0, nil
}
func (m *memStrengthArchiveStore) HealthStrengthWorkout(_ context.Context, id string) (*assistantwire.StrengthWorkout, error) {
	if w, ok := m.workouts[id]; ok {
		return &w, nil
	}
	return nil, nil
}
func (m *memStrengthArchiveStore) HealthStrengthWorkoutLatest(context.Context, time.Time, time.Time) (*assistantwire.StrengthWorkout, error) {
	return nil, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftCreate(_ context.Context, d assistantwire.StrengthDraft, _ assistantwire.StrengthCard) error {
	if m.drafts == nil {
		m.drafts = map[string]assistantwire.StrengthDraft{}
	}
	m.drafts[d.ID] = d
	return nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraft(_ context.Context, id string) (*assistantwire.StrengthDraft, error) {
	if d, ok := m.drafts[id]; ok {
		cp := d
		return &cp, nil
	}
	return nil, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftByCard(context.Context, string) (*assistantwire.StrengthDraft, error) {
	return nil, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDrafts(context.Context, string) ([]assistantwire.StrengthDraft, error) {
	var out []assistantwire.StrengthDraft
	for _, d := range m.drafts {
		out = append(out, d)
	}
	return out, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftEdit(_ context.Context, id string, rev int64, body, view json.RawMessage, at time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	d := m.drafts[id]
	d.Revision = rev + 1
	d.CardVersion++
	d.Body = body
	d.UpdatedAt = at
	m.drafts[id] = d
	return d, assistantwire.StrengthCard{ID: d.CardID, Conversation: d.Conversation, MachineID: d.MachineID, View: view, Version: d.CardVersion, At: at}, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftConfirm(context.Context, string, int64, []assistantwire.StrengthSet, json.RawMessage, json.RawMessage, time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, []assistantwire.StrengthSet, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftDiscard(context.Context, string, int64, json.RawMessage, json.RawMessage, time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil
}
func (m *memStrengthArchiveStore) HealthStrengthDraftMove(context.Context, string, int64, json.RawMessage, assistantwire.StrengthCard) (assistantwire.StrengthDraft, error) {
	return assistantwire.StrengthDraft{}, nil
}

func TestArchiveSettingsQueryStrengthBoundsAndReportSafety(t *testing.T) {
	ctx := context.Background()
	st := &memStrengthArchiveStore{}
	if err := st.PutSetting(ctx, healthItemsKey, healthItemsSetting{Items: []string{"strength"}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	s := newServiceOn(t, newFakeHub(), st)

	// 1. Archive settings reject null, partial objects, negative revision, and trailing JSON; empty query params fail 400.
	for _, bad := range []string{
		`null`,
		`{}`,
		`{"enabled":true}`,
		`{"revision":0}`,
		`{"enabled":true,"revision":-1}`,
		`{"enabled":true,"revision":0}{"extra":1}`,
	} {
		if w := intakeHTTP(s, "PUT", "/api/v1/assistant/health/archive/settings", bad, "full"); w.Code != http.StatusBadRequest {
			t.Fatalf("PUT archive settings %s: code %d, want 400 (%s)", bad, w.Code, w.Body)
		}
	}
	archiveOn(t, s)
	if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/changes?types=", "", "full"); w.Code != http.StatusBadRequest {
		t.Fatalf("GET archive changes?types= code %d, want 400 (%s)", w.Code, w.Body)
	}
	if w := intakeHTTP(s, "GET", "/api/v1/assistant/health/archive/samples?type=oxygen_saturation&include_deleted=", "", "full"); w.Code != http.StatusBadRequest {
		t.Fatalf("GET archive samples?include_deleted= code %d, want 400 (%s)", w.Code, w.Body)
	}

	// 2. Strength exercise create/update reject cross-exercise alias collisions, oversize/blank muscle/alias entries, and out-of-range set timestamps.
	e1 := createStrengthExercise(t, s, ctx, "stack")
	if _, err := strengthCall(s, ctx, `{"action":"create","name":"Bench","aliases":["Seat press"]}`); err == nil {
		t.Fatal("expected alias colliding with existing exercise alias to fail")
	}
	if _, err := strengthCall(s, ctx, `{"action":"create","name":"Incline","aliases":["Press"]}`); err == nil {
		t.Fatal("expected alias colliding with existing exercise name to fail")
	}
	if _, err := strengthCall(s, ctx, `{"action":"create","name":"Curl","aliases":["`+strings.Repeat("a", 121)+`"]}`); err == nil {
		t.Fatal("expected >120-rune alias to fail")
	}
	if _, err := strengthCall(s, ctx, `{"action":"create","name":"Row","primary":["  "]}`); err == nil {
		t.Fatal("expected blank primary muscle entry to fail")
	}
	for _, badAt := range []string{"1800-01-01T00:00:00Z", "2999-01-01T00:00:00Z"} {
		if _, err := strengthCall(s, ctx, `{"action":"log","sets":[{"exercise":"`+e1.ID+`","weight":40,"reps":8,"at":"`+badAt+`"}]}`); err == nil {
			t.Fatalf("expected out-of-range set timestamp %s to fail", badAt)
		}
	}

	// 3. editStrengthDraft, strengthReportPlan, and strengthReportInputs handle uppercase UUIDs and nil *time.Location safely.
	rawDraft, err := strengthCall(s, ctx, `{"action":"draft","sets":[{"exercise":"`+e1.ID+`","weight":40,"reps":10}]}`)
	if err != nil {
		t.Fatal(err)
	}
	var created struct{ Draft string }
	if err := json.Unmarshal([]byte(rawDraft), &created); err != nil {
		t.Fatal(err)
	}
	weight := 42.5
	if _, err := s.editStrengthDraft(ctx, created.Draft, 1, []draftSet{{Exercise: strings.ToUpper(e1.ID), Weight: &weight, Reps: 8}}); err != nil {
		t.Fatalf("editStrengthDraft uppercase exercise ID err = %v", err)
	}
	if plan, err := strengthReportPlan([]draftSet{{Exercise: strings.ToUpper(e1.ID), Weight: &weight, Reps: 8}}, []assistantwire.StrengthExercise{e1}); err != nil || len(plan) != 1 {
		t.Fatalf("strengthReportPlan uppercase exercise ID = (%v, %v)", plan, err)
	}
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	inputs := strengthReportInputs(
		[]assistantwire.StrengthSet{{ID: healthIntakeUUID("cur"), ExerciseID: e1.ID, Weight: 45, Reps: 8, At: now}},
		[]assistantwire.StrengthSet{{ID: healthIntakeUUID("pri"), ExerciseID: e1.ID, Weight: 40, Reps: 8, At: now.AddDate(0, 0, -2)}},
		[]assistantwire.StrengthExercise{e1},
		nil,
	)
	if len(inputs) != 1 || inputs[0].Previous == nil || inputs[0].Previous.Day != "2026-11-18" {
		t.Fatalf("strengthReportInputs nil loc = %+v", inputs)
	}
}
