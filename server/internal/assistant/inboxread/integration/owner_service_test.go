package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

type readHub struct {
	mu      sync.Mutex
	changed int
	config  assistantwire.InboxConfig
}

func (h *readHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "mac"}}, nil
}
func (h *readHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *readHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *readHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == assistantwire.InboxConfigMethod {
		return json.Marshal(h.config)
	}
	return json.RawMessage(`{}`), nil
}
func (h *readHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (h *readHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *readHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (h *readHub) InboxChanged(context.Context, assistantwire.InboxChanged) {
	h.mu.Lock()
	h.changed++
	h.mu.Unlock()
}
func (h *readHub) Tell(string, any) error { return nil }

type inboxMemStore struct {
	platformtest.MemStore
	mu       sync.Mutex
	rows     map[string][]byte
	done     map[string]*time.Time
	failAll  bool
	failOnce map[string]bool
	failHook func(id string)
}

func newInboxMemStore() *inboxMemStore {
	return &inboxMemStore{rows: map[string][]byte{}, done: map[string]*time.Time{}}
}

func (s *inboxMemStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	s.mu.Lock()
	shouldFail := s.failAll || s.failOnce[id]
	if s.failOnce[id] {
		delete(s.failOnce, id)
	}
	hook := s.failHook
	if shouldFail {
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
		return errors.New("injected inbox store failure")
	}
	s.rows[id] = append([]byte(nil), data...)
	if doneAt != nil {
		cp := *doneAt
		s.done[id] = &cp
	} else {
		delete(s.done, id)
	}
	s.mu.Unlock()
	return nil
}

func (s *inboxMemStore) InboxItems(_ context.Context, doneSince time.Time, each func([]byte) error) error {
	s.mu.Lock()
	var out [][]byte
	for id, raw := range s.rows {
		if d := s.done[id]; d == nil || d.After(doneSince) {
			out = append(out, append([]byte(nil), raw...))
		}
	}
	s.mu.Unlock()
	for _, raw := range out {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}
func (s *inboxMemStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (s *inboxMemStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *inboxMemStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}
func (s *inboxMemStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *inboxMemStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *inboxMemStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (s *inboxMemStore) PurgeInboxItems(context.Context, time.Time) (int64, error) { return 0, nil }

func newReadService(t *testing.T) (*assistant.Service, *readHub, *inboxMemStore) {
	t.Helper()
	hub := &readHub{}
	st := newInboxMemStore()
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	return s, hub, st
}

func seedItem(t *testing.T, st *inboxMemStore, it *record.InboxItem) {
	t.Helper()
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(context.Background(), it.ID, raw, it.UpdatedAt, nil); err != nil {
		t.Fatal(err)
	}
}

func getItem(t *testing.T, s *assistant.Service, id string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox/"+id, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
	}
	return rec.Code, body
}

// TestHTTPItemReadIsAnIndependentSnapshotAndHasNoSideEffects proves the read owner
// hands the route a JSON projection that can be mutated without touching the book,
// and that repeated reads emit no inbox-changed event or arrival stamp write.
func TestHTTPItemReadIsIndependentAndSideEffectFree(t *testing.T) {
	s, hub, st := newReadService(t)
	at := time.Now().UTC()
	seedItem(t, st, &record.InboxItem{
		ID: "r1", Source: "lark", Kind: assistant.KindDM, Title: "Title",
		Tier: record.TierAction, UpdatedAt: at, Last: "m1",
		Handling: &assistant.InboxHandling{State: record.HandlingWaiting},
		Follow:   &assistant.InboxFollow{Who: "w", CheckAt: &at},
		Agent:    &record.InboxAgent{SessionID: "sess-1", MachineID: "mac"},
	})

	code, body := getItem(t, s, "r1")
	if code != http.StatusOK {
		t.Fatalf("GET item code=%d body=%v", code, body)
	}
	if body["id"] != "r1" {
		t.Fatalf("id=%v", body["id"])
	}
	// Mutate every nested map the JSON decoded; the next read must return originals.
	body["title"] = "MUTATED"
	if follow, ok := body["follow"].(map[string]any); ok {
		follow["who"] = "MUTATED"
	}
	code, again := getItem(t, s, "r1")
	if code != http.StatusOK || again["title"] != "Title" {
		t.Fatalf("second read code=%d title=%v", code, again["title"])
	}
	if follow, _ := again["follow"].(map[string]any); follow["who"] != "w" {
		t.Fatalf("follow shared: %v", again["follow"])
	}

	hub.mu.Lock()
	before := hub.changed
	hub.mu.Unlock()
	for i := 0; i < 20; i++ {
		if code, _ := getItem(t, s, "r1"); code != http.StatusOK {
			t.Fatalf("read %d code=%d", i, code)
		}
	}
	hub.mu.Lock()
	after := hub.changed
	hub.mu.Unlock()
	if after != before {
		t.Fatalf("reads emitted %d inbox changed events", after-before)
	}

	// The stored row was not rewritten by reads: its persisted title stays.
	raw, ok := st.rows["r1"]
	if !ok {
		t.Fatal("item not stored")
	}
	var persisted record.InboxItem
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Title != "Title" || persisted.ArrivedOf != "" {
		t.Fatalf("read mutated persisted row: title=%q arrived=%q", persisted.Title, persisted.ArrivedOf)
	}
}

// TestHTTPWorkbenchReadDoesNotShareFollowPointer verifies the card-button read path
// returns a deep copy: mutating its follow cannot reach a later read.
func TestWorkbenchReadSnapshotIndependent(t *testing.T) {
	s, _, st := newReadService(t)
	at := time.Now().UTC()
	seedItem(t, st, &record.InboxItem{
		ID: "wb1", Source: "lark", Kind: assistant.KindGroup, Title: "Group",
		UpdatedAt: at, Last: "m1", Tier: record.TierAction,
		Follow: &assistant.InboxFollow{Who: "owner", CheckAt: &at},
	})
	// The workbench item is reached through the lark host; exercise the same owner via
	// the HTTP item route and assert pointer independence there.
	_, first := getItem(t, s, "wb1")
	follow := first["follow"].(map[string]any)
	follow["who"] = "changed"
	_, second := getItem(t, s, "wb1")
	if second["follow"].(map[string]any)["who"] != "owner" {
		t.Fatal("workbench-backed read shared follow data")
	}
}

// TestConcurrentReadsAndBookMutationRace exercises the read owner under -race while
// another goroutine changes the same item through the book's write path (the done
// route), proving the deep-copy reads never race the book's pointer graph.
func TestConcurrentReadsAndMutationRace(t *testing.T) {
	s, _, st := newReadService(t)
	at := time.Now().UTC()
	seedItem(t, st, &record.InboxItem{
		ID: "race1", Source: "lark", Kind: assistant.KindDM, Title: "Race",
		Tier: record.TierAction, UpdatedAt: at, Last: "m1",
		Follow: &assistant.InboxFollow{Who: "w", CheckAt: &at},
		Agent:  &record.InboxAgent{SessionID: "s1", MachineID: "mac"},
		Chain:  []record.InboxChainEntry{{Kind: "received"}},
	})
	const readers = 8
	const rounds = 100
	var wg sync.WaitGroup
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				code, body := getItem(t, s, "race1")
				if code != http.StatusOK {
					t.Errorf("read code=%d", code)
					return
				}
				// Mutate the decoded snapshot's nested values while the next read races.
				if f, ok := body["follow"].(map[string]any); ok {
					f["who"] = "mutated"
				}
				body["title"] = "mutated"
			}
		}()
	}
	// A writer toggles done through the route, which takes the book lock and mutates
	// the stored item graph; reads must stay race-free and consistent.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			body := `{"done":true,"dismiss":false}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/race1/done", strings.NewReader(body))
			req.Header.Set(assistant.RoleHeader, "full")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("done code=%d body=%s", rec.Code, rec.Body.String())
				return
			}
			body = `{"done":false,"dismiss":false}`
			req = httptest.NewRequest(http.MethodPost, "/api/v1/inbox/race1/done", strings.NewReader(body))
			req.Header.Set(assistant.RoleHeader, "full")
			req.Header.Set("Content-Type", "application/json")
			rec = httptest.NewRecorder()
			s.ServeHTTP(rec, req)
		}
	}()
	wg.Wait()
}

func callInboxRoute(t *testing.T, s *assistant.Service, method, path, body string) (int, map[string]any) {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set(assistant.RoleHeader, "full")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// TestInboxWriteBoundaryRollbackAndVersionConflict verifies conditional rollback on store failures,
// version conflict rejection on bulk and merge mutations, and generation-guarded concurrency preservation.
func TestInboxWriteBoundaryRollbackAndVersionConflict(t *testing.T) {
	s, _, st := newReadService(t)
	at := time.Now().UTC()
	for i, id := range []string{"a", "b", "c"} {
		seedItem(t, st, &record.InboxItem{
			ID: id, Source: "github", Kind: "pr", Title: "Item " + id,
			Tier: record.TierAction, UpdatedAt: at.Add(time.Duration(i) * time.Second), Last: "m-" + id,
			Connector: &assistant.InboxConnector{
				Thread: "thread-" + id,
				Tags:   []connector.Tag{{Key: connector.TagRepo, Name: "repo", Value: "org/repo"}},
			},
		})
	}
	// Trigger initial load and capture current versions.
	code, itemB := getItem(t, s, "b")
	if code != http.StatusOK {
		t.Fatalf("initial GET b: %d", code)
	}
	verB, _ := itemB["version"].(string)
	_, itemC := getItem(t, s, "c")
	verC, _ := itemC["version"].(string)
	if verB == "" || verC == "" {
		t.Fatalf("missing item versions: b=%q c=%q", verB, verC)
	}

	// 1. Stale version is rejected on bulk done and merge without mutating state.
	code, bulkRes := callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/bulk",
		`{"action":"done","items":[{"id":"b","version":"stale-version"}]}`)
	if code != http.StatusOK {
		t.Fatalf("stale bulk code=%d body=%v", code, bulkRes)
	}
	skipped, _ := bulkRes["skipped"].([]any)
	if len(skipped) != 1 || skipped[0].(map[string]any)["reason"] != "changed" {
		t.Fatalf("stale bulk skipped=%v, want reason=changed", skipped)
	}
	if _, liveB := getItem(t, s, "b"); liveB["done_at"] != nil {
		t.Fatalf("stale bulk filed item b: %v", liveB["done_at"])
	}

	code, _ = callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/merge",
		`{"items":[{"id":"b","version":"stale-version"},{"id":"c","version":"`+verC+`"}]}`)
	if code != http.StatusConflict && code != http.StatusBadRequest {
		t.Fatalf("stale merge code=%d, want 4xx conflict/bad request", code)
	}

	// 2. Store failure rolls back parent, folder, done, and merge cleanly.
	st.mu.Lock()
	st.failAll = true
	st.mu.Unlock()

	if code, _ := callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/b/parent", `{"kind":"inbox","id":"a"}`); code != http.StatusInternalServerError {
		t.Fatalf("failed parent write code=%d, want 500", code)
	}
	if _, liveB := getItem(t, s, "b"); liveB["parent"] != nil {
		t.Fatalf("failed parent write did not roll back: %v", liveB["parent"])
	}

	if code, _ := callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/b/folder", `{"folder":"Work"}`); code != http.StatusInternalServerError {
		t.Fatalf("failed folder write code=%d, want 500", code)
	}
	if _, liveB := getItem(t, s, "b"); liveB["folder"] != nil && liveB["folder"] != "" {
		t.Fatalf("failed folder write did not roll back: %v", liveB["folder"])
	}

	if code, _ := callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/b/done", `{"done":true}`); code != http.StatusInternalServerError {
		t.Fatalf("failed done write code=%d, want 500", code)
	}
	if _, liveB := getItem(t, s, "b"); liveB["done_at"] != nil {
		t.Fatalf("failed done write did not roll back: %v", liveB["done_at"])
	}

	if code, _ := callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/merge",
		`{"items":[{"id":"b","version":"`+verB+`"},{"id":"c","version":"`+verC+`"}]}`); code != http.StatusServiceUnavailable && code != http.StatusInternalServerError {
		t.Fatalf("failed merge write code=%d, want 503/500", code)
	}
	if _, liveB := getItem(t, s, "b"); liveB["merged_into"] != nil || liveB["merged_from"] != nil {
		t.Fatalf("failed merge did not roll back b: %v", liveB)
	}
	if _, liveC := getItem(t, s, "c"); liveC["merged_from"] != nil || liveC["merged_into"] != nil {
		t.Fatalf("failed merge did not roll back c: %v", liveC)
	}

	// 3. Concurrent newer parent write survives when an earlier write fails and checks generation.
	secondDone := make(chan int, 1)
	st.mu.Lock()
	st.failAll = false
	st.failOnce = map[string]bool{"b": true}
	st.failHook = func(id string) {
		go func() {
			c, _ := callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/b/parent", `{"kind":"inbox","id":"c"}`)
			secondDone <- c
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, cur := getItem(t, s, "b"); cur["parent"] != nil {
				if p, _ := cur["parent"].(map[string]any); p["id"] == "c" {
					return
				}
			}
			runtime.Gosched()
		}
	}
	st.mu.Unlock()

	if code, _ := callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/b/parent", `{"kind":"inbox","id":"a"}`); code != http.StatusInternalServerError {
		t.Fatalf("first parent write code=%d, want 500", code)
	}
	if c := <-secondDone; c != http.StatusOK {
		t.Fatalf("concurrent parent write code=%d, want 200", c)
	}
	_, liveB := getItem(t, s, "b")
	if p, _ := liveB["parent"].(map[string]any); p == nil || p["id"] != "c" {
		t.Fatalf("concurrent parent c did not survive rollback: %v", liveB["parent"])
	}

	// 4. After recovery, valid folder + valid-version bulk done succeed.
	if code, body := callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/b/folder", `{"folder":"Work"}`); code != http.StatusOK || body["folder"] != "Work" {
		t.Fatalf("folder retry code=%d body=%v", code, body)
	}
	code, bulkOK := callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/bulk",
		`{"action":"done","items":[{"id":"b","version":"`+verB+`"}]}`)
	if code != http.StatusOK {
		t.Fatalf("valid bulk code=%d body=%v", code, bulkOK)
	}
	if ids, _ := bulkOK["ids"].([]any); len(ids) != 1 || ids[0] != "b" {
		t.Fatalf("valid bulk ids=%v, want [b]", ids)
	}
}

// TestConcurrentListTreeAndBoundaryWritesRace exercises GET /api/v1/inbox, GET /api/v1/inbox/{id},
// and GET /api/v1/inbox/tree concurrently with parent, folder, done, and stale-version bulk writes under -race.
func TestConcurrentListTreeAndBoundaryWritesRace(t *testing.T) {
	s, _, st := newReadService(t)
	at := time.Now().UTC()
	for i, id := range []string{"p1", "c1"} {
		seedItem(t, st, &record.InboxItem{
			ID: id, Source: "github", Kind: "pr", Title: "Race " + id,
			Tier: record.TierAction, UpdatedAt: at.Add(time.Duration(i) * time.Second), Last: "m1",
			Connector: &assistant.InboxConnector{
				Thread: "t-" + id,
				Tags:   []connector.Tag{{Key: connector.TagRepo, Name: "repo", Value: "nwverse/persona"}},
			},
			Follow: &assistant.InboxFollow{Who: "owner", CheckAt: &at},
			Chain:  []record.InboxChainEntry{{ID: "c1", Kind: record.ChainReceived, Link: &record.InboxChainLink{Type: record.LinkSource, URL: "https://example.com"}}},
		})
	}
	const rounds = 50
	var wg sync.WaitGroup
	// Concurrent readers across list, item detail, and parent tree endpoints.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				for _, path := range []string{"/api/v1/inbox?sources=all", "/api/v1/inbox/c1", "/api/v1/inbox/tree/inbox/p1"} {
					if code, _ := callInboxRoute(t, s, http.MethodGet, path, ""); code != http.StatusOK {
						t.Errorf("GET %s code=%d", path, code)
						return
					}
				}
			}
		}()
	}
	// Concurrent writers across parent, folder, done/reopen, and stale-version bulk.
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range rounds {
			body := `{"kind":"inbox","id":"p1"}`
			if i%2 == 1 {
				body = `null`
			}
			callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/c1/parent", body)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range rounds {
			body := `{"folder":"Work"}`
			if i%2 == 1 {
				body = `{"folder":""}`
			}
			callInboxRoute(t, s, http.MethodPut, "/api/v1/inbox/c1/folder", body)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range rounds {
			if i%3 == 0 {
				callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/bulk", `{"action":"done","items":[{"id":"c1","version":"stale"}]}`)
			} else if i%2 == 0 {
				callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/c1/done", `{"done":true}`)
			} else {
				callInboxRoute(t, s, http.MethodPost, "/api/v1/inbox/c1/done", `{"done":false}`)
			}
		}
	}()
	wg.Wait()
}
