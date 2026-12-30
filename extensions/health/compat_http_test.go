package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

type compatFakeIntakeStore struct {
	intake.Store
	mu         sync.Mutex
	seq        int64
	entries    map[intake.EntryID]intake.Entry
	items      intake.ItemState
	settings   intake.Settings
	reminder   intake.ReminderState
	receipt    intake.ImportReceipt
	hasReceipt bool
}

func newCompatFakeStore() *compatFakeIntakeStore {
	return &compatFakeIntakeStore{entries: map[intake.EntryID]intake.Entry{}, settings: intake.DefaultSettings()}
}

func (s *compatFakeIntakeStore) AddEntry(_ context.Context, cmd intake.AddEntry) (intake.Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.entries[cmd.ID]; ok {
		return existing, false, nil
	}
	s.seq++
	entry := intake.Entry{ID: cmd.ID, Kind: cmd.Kind, Amount: cmd.Amount, At: cmd.At, Note: cmd.Note,
		Zone: cmd.Zone, Seq: s.seq, CreatedAt: fixedNow}
	s.entries[entry.ID] = entry
	return entry, true, nil
}

func (s *compatFakeIntakeStore) UndoEntry(_ context.Context, id intake.EntryID) (*intake.Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	if !ok {
		return nil, false, nil
	}
	if entry.DeletedAt != nil {
		return &entry, false, nil
	}
	now := fixedNow
	entry.DeletedAt = &now
	s.seq++
	entry.Seq = s.seq
	s.entries[id] = entry
	return &entry, true, nil
}

func (s *compatFakeIntakeStore) EntriesBetween(_ context.Context, from, until time.Time) ([]intake.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []intake.Entry
	for _, entry := range s.entries {
		if entry.DeletedAt == nil && !entry.At.Before(from) && entry.At.Before(until) {
			out = append(out, entry)
		}
	}
	return out, nil
}

func (s *compatFakeIntakeStore) EntryChanges(_ context.Context, after int64, limit int) ([]intake.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []intake.Entry
	for _, entry := range s.entries {
		if entry.Seq > after {
			all = append(all, entry)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

func (s *compatFakeIntakeStore) LoadSettings(context.Context) (intake.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings, nil
}

func (s *compatFakeIntakeStore) SaveSettings(_ context.Context, settings intake.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings = settings
	if !settings.Water.Remind {
		s.reminder.Pending = nil
	}
	return nil
}

func (s *compatFakeIntakeStore) LoadItems(context.Context) (intake.ItemState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.items
	state.Items = append([]intake.ItemID(nil), state.Items...)
	state.Unknown = append([]intake.ItemID(nil), state.Unknown...)
	return state, nil
}

func (s *compatFakeIntakeStore) SaveItems(_ context.Context, expected int64, next intake.ItemState) (intake.ItemState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items.Revision != expected {
		return intake.ItemState{}, &intake.RevisionConflict{Current: s.items}
	}
	next.Unknown = append([]intake.ItemID(nil), s.items.Unknown...)
	next.Revision = expected + 1
	next.Saved = true
	s.items = next
	return next, nil
}

func (s *compatFakeIntakeStore) LoadReminder(context.Context) (intake.ReminderState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reminder, nil
}

func (s *compatFakeIntakeStore) CompareAndSetReminder(_ context.Context, _, next intake.ReminderState) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reminder = next
	return true, nil
}

func (s *compatFakeIntakeStore) ImportEntries(_ context.Context, rows []intake.Entry) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	added := 0
	for _, entry := range rows {
		if _, exists := s.entries[entry.ID]; exists {
			continue
		}
		s.seq++
		entry.Seq = s.seq
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = fixedNow
		}
		s.entries[entry.ID] = entry
		added++
	}
	return added, nil
}

func (s *compatFakeIntakeStore) LoadImportReceipt(context.Context) (intake.ImportReceipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.receipt, s.hasReceipt, nil
}

func (s *compatFakeIntakeStore) FinishWaterImport(_ context.Context, settings intake.Settings, reminder intake.ReminderState, receipt intake.ImportReceipt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings, s.reminder, s.receipt, s.hasReceipt = settings, reminder, receipt, true
	return nil
}

type compatTestEnv struct {
	svc     *service
	store   *compatFakeIntakeStore
	devices *devices.MemoryStore
	archive *archive.MemoryStore
	clock   *healthtest.Clock
	tasks   *compatTasks
}

// compatTasks is the Manager's task port; hook sees each request and may refuse it.
type compatTasks struct {
	hook func(devices.WorkoutTask) error
}

func (c *compatTasks) EnsureWorkoutTask(_ context.Context, task devices.WorkoutTask) (devices.WorkoutTaskConfirmation, error) {
	if c.hook != nil {
		if err := c.hook(task); err != nil {
			return devices.WorkoutTaskConfirmation{}, err
		}
	}
	return devices.WorkoutTaskConfirmation{TaskID: task.ID, Created: true}, nil
}

func newCompatTestEnv(t *testing.T) *compatTestEnv {
	t.Helper()
	clock := healthtest.NewClock(fixedNow)
	store := newCompatFakeStore()
	in, err := intake.New(intake.Options{Store: store, Clock: clock, Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	deviceStore, tasks := devices.NewMemoryStore(), &compatTasks{}
	d, err := devices.New(devices.Options{Store: deviceStore, Clock: clock, InstallationID: "install-1", Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	archiveStore := archive.NewMemoryStore()
	a, err := archive.New(archive.Options{Store: archiveStore, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	registry := healthapi.NewRegistry()
	registry.Replace(in.Feature())
	svc := newService(Options{Registry: registry, Clock: clock, Intake: in, Devices: d, Archive: a})
	return &compatTestEnv{svc: svc, store: store, devices: deviceStore, archive: archiveStore, clock: clock, tasks: tasks}
}

func compatTestRequest(t *testing.T, handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeCompatMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func TestCompatItemsAndIntakeChanges(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()

	req := httptest.NewRequest(http.MethodGet, compatItemsPath, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing marker status = %d, want 404", rec.Code)
	}

	rec = compatTestRequest(t, handler, http.MethodGet, compatItemsPath, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET items = %d %s", rec.Code, rec.Body.String())
	}
	items := decodeCompatMap(t, rec)
	if items["revision"].(float64) != 0 || items["saved"].(bool) {
		t.Fatalf("unexpected initial items: %v", items)
	}
	if got := fmt.Sprint(items["items"]); got != "[water protein activity trends]" {
		t.Fatalf("default items = %s", got)
	}

	rec = compatTestRequest(t, handler, http.MethodPut, compatItemsPath, `{"items":["water"],"revision":0}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT items = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodPut, compatItemsPath, `{"items":["protein"],"revision":0}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale PUT items = %d %s", rec.Code, rec.Body.String())
	}
	conflict := decodeCompatMap(t, rec)
	if conflict["revision"].(float64) != 1 || conflict["catalog"] == nil || conflict["code"] != nil {
		t.Fatalf("conflict is not current state: %v", conflict)
	}
	rec = compatTestRequest(t, handler, http.MethodPut, compatItemsPath, `{"items":["bogus"],"revision":1}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown item = %d", rec.Code)
	}

	const id1 = "00000000-0000-4000-8000-000000000001"
	const id2 = "00000000-0000-4000-8000-000000000002"
	body1 := fmt.Sprintf(`{"id":%q,"kind":"water","at":"2026-12-23T07:00:00Z"}`, id1)
	rec = compatTestRequest(t, handler, http.MethodPost, compatIntakePath, body1, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST intake = %d %s", rec.Code, rec.Body.String())
	}
	mutation := decodeCompatMap(t, rec)
	entry := mutation["entry"].(map[string]any)
	if entry["amount"].(float64) != 250 || entry["note"] != "" || entry["seq"].(float64) != 1 {
		t.Fatalf("unexpected entry: %v", entry)
	}
	// Same UUID is the only idempotency key; a different valid payload does not
	// overwrite the first row.
	retry := fmt.Sprintf(`{"id":%q,"kind":"water","amount":500,"at":"2026-12-23T07:00:00Z"}`, id1)
	rec = compatTestRequest(t, handler, http.MethodPost, compatIntakePath, retry, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry intake = %d %s", rec.Code, rec.Body.String())
	}
	if got := decodeCompatMap(t, rec)["entry"].(map[string]any)["amount"].(float64); got != 250 {
		t.Fatalf("retry amount = %v, want 250", got)
	}
	body2 := fmt.Sprintf(`{"id":%q,"kind":"protein","amount":25.5,"at":"2026-12-23T07:30:00Z"}`, id2)
	if rec = compatTestRequest(t, handler, http.MethodPost, compatIntakePath, body2, nil); rec.Code != http.StatusOK {
		t.Fatalf("POST protein = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodGet, compatChangesPath+"?after=0&limit=1", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("changes = %d %s", rec.Code, rec.Body.String())
	}
	changes := decodeCompatMap(t, rec)
	if changes["has_more"].(bool) != true || changes["next"].(float64) != 1 || len(changes["changes"].([]any)) != 1 {
		t.Fatalf("unexpected first change page: %v", changes)
	}

	rec = compatTestRequest(t, handler, http.MethodDelete, compatIntakePath+"/"+id1, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE intake = %d %s", rec.Code, rec.Body.String())
	}
	if _, present := decodeCompatMap(t, rec)["entry"]; present {
		t.Fatal("DELETE response must omit entry")
	}
	rec = compatTestRequest(t, handler, http.MethodDelete, compatIntakePath+"/"+id1, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat DELETE = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodDelete, compatIntakePath+"/00000000-0000-4000-8000-000000000099", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing DELETE = %d", rec.Code)
	}
	rec = compatTestRequest(t, handler, http.MethodGet, compatIntakePath+"?days=0", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid days = %d", rec.Code)
	}
}

func TestCompatTellIgnoresIdentityHeadersAndDeduplicates(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	body := `{"client_id":"watch-1234","text":"  hello health  ","source":"shortcut"}`
	headers := map[string]string{"X-Persona-Role": "extension", "X-Persona-Installation": "attacker-selected"}
	rec := compatTestRequest(t, handler, http.MethodPost, compatTellPath, body, headers)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first tell = %d %s", rec.Code, rec.Body.String())
	}
	first := decodeCompatMap(t, rec)
	if first["status"] != "received" || first["duplicate"] != nil {
		t.Fatalf("unexpected first receipt: %v", first)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatTellPath, body, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate tell = %d %s", rec.Code, rec.Body.String())
	}
	second := decodeCompatMap(t, rec)
	if second["duplicate"] != true || second["id"] != first["id"] {
		t.Fatalf("unexpected duplicate receipt: %v", second)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatTellPath, `{"client_id":"short","text":"x"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid tell = %d", rec.Code)
	}
}

const compatWorkoutID = "00000000-0000-4000-8000-000000000010"

func compatValidWorkoutBody() string {
	return fmt.Sprintf(`{
		"id":%q,"title":"Morning ride","activity":"Cycling","source":"watch",
		"enabled_at":"2026-12-23T06:59:00Z","start":"2026-12-23T07:00:00Z","end":"2026-12-23T08:00:00Z",
		"duration":3600,"heart_rate":[{"minute":0,"bpm":120},{"minute":59,"bpm":150}],
		"splits":[{"km":1,"seconds":300}],"future_series":{"keep":true}
	}`, compatWorkoutID)
}

// v029Upload uploads the way a Manager up to v0.29 does: it saved the report's task, names it, and holds its schedule's
// lock until the answer.
func v029Upload(t *testing.T, handler http.Handler, workoutID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return compatTestRequest(t, handler, http.MethodPost, compatWorkoutsPath, body,
		map[string]string{"X-Health-Workout-Task": devices.TaskID(workoutID)})
}

// The extension reaches the market before the Manager is updated, so v0.29 is what most uploads come through at first.
// Its tasks are not asked for again: v0.29 answers that only once this request is over.
func TestCompatWorkoutFromV029ManagerOnlyKeepsTheReceipt(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	env.tasks.hook = func(devices.WorkoutTask) error {
		t.Error("asked a v0.29 Manager for a task while it holds its schedule")
		return devices.ErrUnavailable
	}
	body := compatValidWorkoutBody()
	key := devices.IdempotencyKey(compatWorkoutID)

	rec := compatTestRequest(t, handler, http.MethodPost, compatWorkoutsPath, body,
		map[string]string{"X-Health-Workout-Task": "workout-another"})
	if _, ok, _ := env.devices.GetWorkoutReceipt(context.Background(), key); rec.Code != http.StatusServiceUnavailable || ok {
		t.Fatalf("another workout's task = %d %s, receipt %v", rec.Code, rec.Body.String(), ok)
	}
	if rec = v029Upload(t, handler, compatWorkoutID, `{"id":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid workout = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodGet, compatWorkoutsPath+"/"+compatWorkoutID, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"found":false`) {
		t.Fatalf("lookup before the upload = %d %s", rec.Code, rec.Body.String())
	}
	rec = v029Upload(t, handler, compatWorkoutID, body)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"accepted\":true}" || rec.Header().Get("X-Health-Workout-Duplicate") != "" {
		t.Fatalf("valid workout = %d %q", rec.Code, rec.Body.String())
	}
	receipt, ok, err := env.devices.GetWorkoutReceipt(context.Background(), key)
	if err != nil || !ok || receipt.TaskID != devices.TaskID(compatWorkoutID) || !strings.Contains(string(receipt.CompatRaw), `"future_series"`) {
		t.Fatalf("receipt = %+v ok=%v err=%v", receipt, ok, err)
	}
	rec = compatTestRequest(t, handler, http.MethodGet, compatWorkoutsPath+"/"+compatWorkoutID, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"found":true`) {
		t.Fatalf("lookup after the upload = %d %s", rec.Code, rec.Body.String())
	}
	if rec = compatTestRequest(t, handler, http.MethodGet, compatWorkoutsPath+"/not-a-uuid", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid lookup id = %d %s", rec.Code, rec.Body.String())
	}
	if rec = v029Upload(t, handler, compatWorkoutID, body); rec.Code != http.StatusOK || rec.Header().Get("X-Health-Workout-Duplicate") != "1" {
		t.Fatalf("duplicate workout = %d %s", rec.Code, rec.Body.String())
	}
}

// An upload that names no task gets one from the Manager first, with the phone's own report, then its receipt.
func TestCompatWorkoutAsksForItsTaskThenKeepsTheReceipt(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	key := devices.IdempotencyKey(compatWorkoutID)
	var asked []devices.WorkoutTask
	refuse := true
	env.tasks.hook = func(task devices.WorkoutTask) error {
		asked = append(asked, task)
		if _, ok, _ := env.devices.GetWorkoutReceipt(context.Background(), key); ok {
			t.Error("the receipt was kept before the task")
		}
		if refuse {
			return devices.ErrUnavailable
		}
		return nil
	}
	upload := func() *httptest.ResponseRecorder {
		return compatTestRequest(t, handler, http.MethodPost, compatWorkoutsPath, compatValidWorkoutBody()+` {"trailing":true}`, nil)
	}
	rec := upload()
	if _, ok, _ := env.devices.GetWorkoutReceipt(context.Background(), key); rec.Code != http.StatusServiceUnavailable || ok {
		t.Fatalf("the Manager has no task: %d, receipt %v", rec.Code, ok)
	}
	refuse = false
	for range 2 {
		if rec = upload(); rec.Code != http.StatusOK || rec.Body.String() != "{\"accepted\":true}" {
			t.Fatalf("upload = %d %q", rec.Code, rec.Body.String())
		}
	}
	if len(asked) != 2 || asked[1].ID != devices.TaskID(compatWorkoutID) || asked[1].Title != "Morning ride" ||
		!strings.Contains(asked[1].ReportDocument, `"future_series"`) || strings.Contains(asked[1].ReportDocument, "trailing") {
		t.Fatalf("tasks asked for: %+v", asked)
	}
	receipt, _, err := env.devices.GetWorkoutReceipt(context.Background(), key)
	if err != nil || string(receipt.CompatRaw) != asked[1].ReportDocument {
		t.Fatalf("receipt = %+v err=%v", receipt, err)
	}
}

type compatFailingWorkoutStore struct{ devices.WorkoutStore }

func (compatFailingWorkoutStore) SaveWorkoutReceipt(context.Context, devices.WorkoutReceipt) (devices.WorkoutReceipt, bool, error) {
	return devices.WorkoutReceipt{}, false, context.DeadlineExceeded
}

func TestCompatWorkoutStorageFailureIs503(t *testing.T) {
	clock := healthtest.NewClock(fixedNow)
	store := compatFailingWorkoutStore{WorkoutStore: devices.NewMemoryStore()}
	d, err := devices.New(devices.Options{WorkoutStore: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(Options{Clock: clock, Devices: d})
	body := compatValidWorkoutBody()
	rec := compatTestRequest(t, svc.compatHTTP(), http.MethodPost, compatWorkoutsPath, body,
		map[string]string{"X-Health-Workout-Task": "workout-" + compatWorkoutID})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage failure = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCompatArchiveDedupAndSettingsConflict(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	ctx := context.Background()

	batch := compatArchiveBatch("batch-disabled", 1)
	raw, _ := json.Marshal(batch)
	rec := compatTestRequest(t, handler, http.MethodPost, compatArchivePrefix+"/batches", string(raw), nil)
	if rec.Code != http.StatusConflict || decodeCompatMap(t, rec)["code"] != "health_archive_disabled" {
		t.Fatalf("disabled batch = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := env.archive.CompareAndSetArchiveSettings(ctx, 0, true); err != nil {
		t.Fatal(err)
	}

	batch = compatArchiveBatch("batch-5000", 5000)
	raw, _ = json.Marshal(batch)
	if len(raw) > archive.MaxDecoded {
		t.Fatalf("test batch unexpectedly exceeds decoded cap: %d", len(raw))
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatArchivePrefix+"/batches", string(raw), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("5000-sample batch = %d %s", rec.Code, rec.Body.String())
	}
	result := decodeCompatMap(t, rec)
	if result["inserted"].(float64) != 5000 {
		t.Fatalf("inserted = %v", result["inserted"])
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatArchivePrefix+"/batches", string(raw), nil)
	if rec.Code != http.StatusOK || decodeCompatMap(t, rec)["duplicate"] != true {
		t.Fatalf("duplicate batch = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodGet, compatArchivePrefix+"/batches/batch-5000", "", nil)
	if rec.Code != http.StatusOK || decodeCompatMap(t, rec)["batch_id"] != "batch-5000" {
		t.Fatalf("get batch = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodPut, compatArchivePrefix+"/settings",
		`{"enabled":false,"revision":0}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("settings conflict = %d %s", rec.Code, rec.Body.String())
	}
	conflict := decodeCompatMap(t, rec)
	if conflict["code"] != "revision_conflict" || conflict["settings"].(map[string]any)["revision"].(float64) != 1 {
		t.Fatalf("unexpected conflict body: %v", conflict)
	}
	oversized := `{"enabled":false,"revision":1,"pad":"` + strings.Repeat("x", 4096) + `"}`
	rec = compatTestRequest(t, handler, http.MethodPut, compatArchivePrefix+"/settings", oversized, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized settings = %d", rec.Code)
	}

	invalid := compatArchiveBatch("batch-5001", 5001)
	raw, _ = json.Marshal(invalid)
	rec = compatTestRequest(t, handler, http.MethodPost, compatArchivePrefix+"/batches", string(raw), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("5001-sample batch = %d", rec.Code)
	}
}

func compatArchiveBatch(id string, count int) archive.Batch {
	samples := make([]archive.UploadSample, 0, count)
	start := archive.At(time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC))
	end := archive.At(time.Date(2026, 12, 23, 7, 1, 0, 0, time.UTC))
	value := 1.0
	for i := 0; i < count; i++ {
		samples = append(samples, archive.UploadSample{
			UUID:  archive.SampleUUID(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)),
			Start: start, End: end, Value: &value, Unit: "count",
		})
	}
	return archive.Batch{
		V: 1, Batch: archive.BatchID(id),
		Stream:  archive.Stream{Install: "stream-1", TimeZone: "UTC"},
		Trigger: archive.TriggerAppRefresh, Of: "HKQuantityTypeIdentifierHeartRate", Class: "quantity",
		Phase: archive.PhaseIncremental, Samples: samples,
	}
}

func TestCompatIntakeUIBoundsAndImportIdempotence(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	oversized := `{"state":` + fmt.Sprintf("%q", strings.Repeat("x", healthapi.MaxStateBytes+1)) + `}`
	rec := compatTestRequest(t, handler, http.MethodPost, compatUIPath, oversized, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized UI state = %d", rec.Code)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatUIPath, `{"state":"{"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("corrupt UI state = %d", rec.Code)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatUIPath, `{"state":"{\"kind\":\"bogus\"}"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown UI kind = %d", rec.Code)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatUIPath,
		`{"context":{"locale":"en"},"state":"{\"kind\":\"water\"}"}`, nil)
	if rec.Code != http.StatusOK || decodeCompatMap(t, rec)["view"] == nil {
		t.Fatalf("valid UI render = %d %s", rec.Code, rec.Body.String())
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatUIPath,
		`{"state":"{\"page\":\"strength.overview\",\"days\":7}"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid strength state = %d", rec.Code)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatUIPath,
		`{"state":"{\"page\":\"strength.overview\",\"days\":30}"}`, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing strength feature = %d, want 503", rec.Code)
	}

	rawState := `{"records":[{"id":"old-1","at":"2026-12-20T10:00:00Z","ml":250}]}`
	state := `{"state":` + rawState + `,"config":{"goal_ml":2400},"version":"0.4.0"}`
	headers := map[string]string{"X-Health-Water-Storage-Key": "water-test-key"}
	rec = compatTestRequest(t, handler, http.MethodPost, compatImportPath, state, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("water import = %d %s", rec.Code, rec.Body.String())
	}
	first := decodeCompatMap(t, rec)
	if first["imported"].(float64) != 1 || first["extension_disabled"] != true || first["settings"] == nil {
		t.Fatalf("unexpected import result: %v", first)
	}
	waterSettings := first["settings"].(map[string]any)["water"].(map[string]any)
	if waterSettings["goal_ml"].(float64) != 2400 {
		t.Fatalf("legacy config was not applied: %v", waterSettings)
	}
	rec = compatTestRequest(t, handler, http.MethodPost, compatImportPath, state, headers)
	if rec.Code != http.StatusOK || decodeCompatMap(t, rec)["imported"].(float64) != 0 {
		t.Fatalf("idempotent import = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCompatTellFirstWriteWinsWithLegacySource(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	const clientID = "legacy-retry-1"
	first := compatTestRequest(t, handler, http.MethodPost, compatTellPath,
		`{"client_id":"`+clientID+`","text":"first text"}`, nil)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first tell = %d %s", first.Code, first.Body.String())
	}
	firstID := decodeCompatMap(t, first)["id"]

	second := compatTestRequest(t, handler, http.MethodPost, compatTellPath,
		`{"client_id":"`+clientID+`","text":"different retry text","source":"extension_tool"}`, nil)
	if second.Code != http.StatusOK {
		t.Fatalf("conflicting retry = %d %s", second.Code, second.Body.String())
	}
	body := decodeCompatMap(t, second)
	if body["duplicate"] != true || body["id"] != firstID {
		t.Fatalf("retry receipt = %v, first id = %v", body, firstID)
	}
	stored, found, err := env.devices.GetTellByClient(context.Background(), "install-1", clientID)
	if err != nil || !found || stored.Source != devices.SourceShortcut || stored.Text != "first text" {
		t.Fatalf("stored tell = %+v, found=%v err=%v", stored, found, err)
	}
}

func TestCompatWorkoutRetainsOnlyFirstJSONValue(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	const workoutID = "00000000-0000-4000-8000-000000000011"
	body := strings.Replace(compatValidWorkoutBody(), compatWorkoutID, workoutID, 1) + "\n" +
		`{"trailing":true}`
	rec := compatTestRequest(t, handler, http.MethodPost, compatWorkoutsPath, body,
		map[string]string{"X-Health-Workout-Task": "workout-" + workoutID})
	if rec.Code != http.StatusOK {
		t.Fatalf("workout = %d %s", rec.Code, rec.Body.String())
	}
	receipt, found, err := env.devices.GetWorkoutReceipt(context.Background(), devices.IdempotencyKey(workoutID))
	if err != nil || !found {
		t.Fatalf("receipt: found=%v err=%v", found, err)
	}
	if !json.Valid(receipt.CompatRaw) {
		t.Fatalf("retained raw body is not one JSON value: %q", receipt.CompatRaw)
	}
	var report map[string]any
	if err := json.Unmarshal(receipt.CompatRaw, &report); err != nil {
		t.Fatal(err)
	}
	if report["id"] != workoutID || report["future_series"] == nil || report["trailing"] != nil {
		t.Fatalf("unexpected retained report: %v", report)
	}
}

func TestCompatWaterExtensionPendingUsesTrustedHeadersAndReceipt(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		hasReceipt bool
		want       bool
	}{
		{name: "not installed", want: false},
		{name: "enabled", headers: map[string]string{"X-Health-Water-Installed": "1", "X-Health-Water-Enabled": "1"}, want: true},
		{name: "disabled unimported", headers: map[string]string{"X-Health-Water-Installed": "1"}, want: true},
		{name: "disabled imported", headers: map[string]string{"X-Health-Water-Installed": "1"}, hasReceipt: true, want: false},
		{name: "enabled imported still pending", headers: map[string]string{"X-Health-Water-Installed": "1", "X-Health-Water-Enabled": "1"}, hasReceipt: true, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newCompatTestEnv(t)
			env.store.hasReceipt = tc.hasReceipt
			rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodGet, compatIntakePath+"?days=7", "", tc.headers)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET intake = %d %s", rec.Code, rec.Body.String())
			}
			_, present := decodeCompatMap(t, rec)["water_extension"]
			if present != tc.want {
				t.Fatalf("water_extension present=%v, want %v", present, tc.want)
			}
		})
	}
}

func TestCompatWaterValidateOnlyWritesNothing(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	const rawState = `{"records":[{"id":"validate-only-1","at":"2026-12-20T10:00:00Z","ml":250}]}`
	body := `{"state":` + rawState + `,"config":{"goal_ml":2400},"version":"0.4.0","validate_only":true}`
	headers := map[string]string{"X-Health-Water-Storage-Key": "water-test-key"}

	rec := compatTestRequest(t, handler, http.MethodPost, compatImportPath, body, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("validate-only import = %d %s", rec.Code, rec.Body.String())
	}
	result := decodeCompatMap(t, rec)
	if result["imported"].(float64) != 0 || result["extension_disabled"] != false {
		t.Fatalf("unexpected validate-only result: %v", result)
	}
	if len(env.store.entries) != 0 || env.store.hasReceipt || env.store.settings.Water.Goal != 2000 {
		t.Fatalf("validate-only mutated state: entries=%d receipt=%v goal=%d",
			len(env.store.entries), env.store.hasReceipt, env.store.settings.Water.Goal)
	}

	actual := strings.Replace(body, `"validate_only":true`, `"validate_only":false`, 1)
	rec = compatTestRequest(t, handler, http.MethodPost, compatImportPath, actual, headers)
	if rec.Code != http.StatusOK || decodeCompatMap(t, rec)["imported"].(float64) != 1 {
		t.Fatalf("actual import after validation = %d %s", rec.Code, rec.Body.String())
	}
	if !env.store.hasReceipt || len(env.store.entries) != 1 {
		t.Fatalf("actual import did not commit: entries=%d receipt=%v", len(env.store.entries), env.store.hasReceipt)
	}
}

type compatTrackingBody struct {
	data   []byte
	pos    int
	read   int64
	closed bool
}

func (b *compatTrackingBody) Read(p []byte) (int, error) {
	if b.pos >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += n
	b.read += int64(n)
	return n, nil
}

func (b *compatTrackingBody) Close() error {
	b.closed = true
	return nil
}

type compatFailingBody struct {
	closed bool
}

func (b *compatFailingBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func (b *compatFailingBody) Close() error {
	b.closed = true
	return nil
}

func TestCompatWaterImportKeepsBadRequestForReadErrors(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	body := &compatFailingBody{}

	req := httptest.NewRequest(http.MethodPost, compatImportPath, body)
	req.Body = body
	req.Header.Set(compatMarker, "1")
	req.Header.Set("X-Health-Water-Storage-Key", "water-test-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("read error status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !body.closed {
		t.Fatal("request body was not closed")
	}
}

func TestCompatWaterImportRejectsOversizedBodyWithoutReadingItAll(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	body := &compatTrackingBody{data: []byte(strings.Repeat("a", int(compatWaterImportMaxBody)+4096))}

	req := httptest.NewRequest(http.MethodPost, compatImportPath, body)
	req.Body = body
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("X-Health-Water-Storage-Key", "water-test-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413: %s", rec.Code, rec.Body.String())
	}
	if body.read >= int64(len(body.data)) {
		t.Fatalf("handler consumed the full %d-byte body (%d bytes read)", len(body.data), body.read)
	}
	if body.read > compatWaterImportMaxBody+1 {
		t.Fatalf("handler consumed %d bytes, limit is %d", body.read, compatWaterImportMaxBody)
	}
	if !body.closed {
		t.Fatal("request body was not closed")
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("error response is not JSON: %v (%q)", err, rec.Body.String())
	}
	if payload["code"] != "water_import_failed" || payload["error"] == "" {
		t.Fatalf("unexpected error body: %v", payload)
	}
}

func TestCompatWaterImportAcceptsValidBodyAtSizeLimit(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	rawState := `{"records":[{"id":"old-1","at":"2026-12-20T10:00:00Z","ml":250}]}`
	prefix := `{"state":` + rawState + `}`
	padding := int(compatWaterImportMaxBody) - len(prefix)
	if padding <= 0 {
		t.Fatalf("valid snapshot is longer than the %d-byte limit", compatWaterImportMaxBody)
	}
	body := prefix + strings.Repeat(" ", padding)

	req := httptest.NewRequest(http.MethodPost, compatImportPath, strings.NewReader(body))
	req.Header.Set(compatMarker, "1")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("X-Health-Water-Storage-Key", "water-test-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("body at the size limit = %d %s", rec.Code, rec.Body.String())
	}
	result := decodeCompatMap(t, rec)
	if result["imported"].(float64) != 1 {
		t.Fatalf("boundary import result = %v", result)
	}
}

func TestCompatArchiveSamplesIgnoresAfter(t *testing.T) {
	env := newCompatTestEnv(t)
	path := compatPrefix + "/assistant/health/archive/samples?type=step_count&after=not-a-cursor"
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodGet, path, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("samples with legacy-ignored after = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCompatStrengthActionTranslation(t *testing.T) {
	req := &wire.UIRequest{Action: "set:2", State: `{"page":"strength.edit"}`, Values: map[string]string{}}
	compatAdaptStrengthUIAction(req)
	if req.Action != "compat.set" || req.Values["index"] != "2" {
		t.Fatalf("set translation = %q values=%v", req.Action, req.Values)
	}
	req = &wire.UIRequest{Action: "draft:draft-1", State: `{"page":"strength.overview"}`, Values: map[string]string{}}
	compatAdaptStrengthUIAction(req)
	if req.Action != "compat.draft_open" || req.Values["id"] != "draft-1" {
		t.Fatalf("draft translation = %q values=%v", req.Action, req.Values)
	}
	req = &wire.UIRequest{Action: "save", State: `{"page":"strength.edit"}`, Values: map[string]string{}}
	compatAdaptStrengthUIAction(req)
	if req.Action != "compat.save" {
		t.Fatalf("legacy save translation = %q", req.Action)
	}
	req = &wire.UIRequest{Action: "save", State: `{"page":"strength.draft"}`, Values: map[string]string{}}
	compatAdaptStrengthUIAction(req)
	if req.Action != "save" {
		t.Fatalf("modern save should remain unchanged, got %q", req.Action)
	}
}

func TestCompatStrengthSetRemoveValues(t *testing.T) {
	for _, action := range []string{"set", "remove", "set:2", "remove:3"} {
		for _, tc := range []struct {
			name      string
			values    string
			wantIndex string
			wantSet   bool
		}{
			{name: "omitted"},
			{name: "null", values: `,"values":null`},
			{name: "empty object", values: `,"values":{}`},
			{name: "valid index", values: `,"values":{"index":"4"}`, wantIndex: "4", wantSet: true},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				body := fmt.Sprintf(`{"action":%q,"state":"{\"page\":\"strength\"}"}`, action)
				if tc.values != "" {
					body = fmt.Sprintf(`{"action":%q,"state":"{\"page\":\"strength\"}"%s}`, action, tc.values)
				}
				var req wire.UIRequest
				if err := json.Unmarshal([]byte(body), &req); err != nil {
					t.Fatal(err)
				}
				compatAdaptStrengthUIAction(&req) // must not panic on a nil map
				if req.Action != "compat."+strings.Split(action, ":")[0] {
					t.Fatalf("action = %q", req.Action)
				}
				if req.Values == nil {
					t.Fatal("values map was not initialized")
				}
				if strings.Contains(action, ":") {
					_, id, _ := strings.Cut(action, ":")
					if req.Values["index"] != id {
						t.Fatalf("index = %q, want action id %q", req.Values["index"], id)
					}
					return
				}
				index, present := req.Values["index"]
				if present != tc.wantSet || index != tc.wantIndex {
					t.Fatalf("index = %q present=%v, want %q present=%v", index, present, tc.wantIndex, tc.wantSet)
				}
			})
		}
	}
}

func TestCompatStrengthArchiveFromExerciseDetail(t *testing.T) {
	env := newX4Env(t)
	st := env.svc.currentStrength()
	env.svc.registry.Replace(st.Feature())
	id := x4CreateExercise(t, env)
	state := fmt.Sprintf(`{"page":"strength.exercise","exercise":%q}`, id)
	for i, action := range []string{"exercise.archive", "exercise.restore"} {
		code, _, raw := x4Post(t, env.svc, compatUIPath, fmt.Sprintf(`{"state":%q,"action":%q}`, state, action))
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", action, code, raw)
		}
		active, err := st.Exercises(t.Context(), false)
		if err != nil || len(active) != i {
			t.Fatalf("%s: active = %+v, %v", action, active, err)
		}
	}
	if err := compatValidateStrengthUIState(`{"page":"strength.exercise","exercise":"ex-!"}`); err == nil {
		t.Fatal("accepted malformed exercise ID")
	}
}
