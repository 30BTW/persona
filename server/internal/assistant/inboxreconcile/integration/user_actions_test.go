package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The user's own Inbox actions through the real routes: what each one leaves when its write fails, and when another
// request changed the item while that write was out.

var errStoreDown = errors.New("the store is down")

// actionStore runs row and setting, when set, in each write of a row or a setting, with no lock held, and fails the
// write with their error. Several rows are one transaction, named by the first.
type actionStore struct {
	*failingReconcileStore
	row     func(id string) error
	setting func(key string) error
}

func (s *actionStore) PutInboxItem(ctx context.Context, id string, data []byte, at time.Time, done *time.Time) error {
	if s.row != nil {
		if err := s.row(id); err != nil {
			return err
		}
	}
	return s.failingReconcileStore.PutInboxItem(ctx, id, data, at, done)
}

func (s *actionStore) PutInboxItems(ctx context.Context, rows []db.InboxRow) error {
	if s.row != nil {
		if err := s.row(rows[0].ID); err != nil {
			return err
		}
	}
	for _, r := range rows {
		if err := s.failingReconcileStore.PutInboxItem(ctx, r.ID, r.Data, r.UpdatedAt, r.DoneAt); err != nil {
			return err
		}
	}
	return nil
}

func (s *actionStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.setting != nil {
		if err := s.setting(key); err != nil {
			return err
		}
	}
	return s.failingReconcileStore.PutSetting(ctx, key, v)
}

// newActions is actionService with only its routes.
func newActions(t *testing.T, items ...record.InboxItem) (*actionStore, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	_, st, call := actionService(t, items...)
	return st, call
}

// actionService is a Service whose store holds the items, and a call of one of its routes.
func actionService(t *testing.T, items ...record.InboxItem) (*assistant.Service, *actionStore, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	st := &actionStore{failingReconcileStore: &failingReconcileStore{items: map[string][]byte{}}}
	for _, it := range items {
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		st.items[it.ID] = raw
	}
	svc := assistant.New(assistant.Options{Hub: &testHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	return svc, st, func(method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/v1/inbox"+path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
}

func actionRow(id, sender string, ago time.Duration) record.InboxItem {
	at := time.Now().UTC().Add(-ago)
	return record.InboxItem{ID: id, Source: "acme", Kind: assistant.KindBot, Title: "Row " + id, Tier: record.TierAction,
		TriagedAt: "1", Last: "1", StartedAt: at, UpdatedAt: at, Count: 1,
		Connector: &w.InboxConnector{Thread: id, Tags: []connector.Tag{{Key: connector.TagSender, Value: sender, Name: sender}}}}
}

func listedIDs(t *testing.T, call func(string, string, string) (int, map[string]any)) map[string]bool {
	t.Helper()
	code, out := call(http.MethodGet, "?all=1&sources=all", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	ids := map[string]bool{}
	for _, x := range out["items"].([]any) {
		ids[x.(map[string]any)["id"].(string)] = true
	}
	return ids
}

// meanwhile files the item elsewhere in another request, and returns once that request changed it: its own write
// waits for the one that is out. The returned channel gives its status.
func meanwhile(t *testing.T, call func(string, string, string) (int, map[string]any), id string) <-chan int {
	t.Helper()
	status := make(chan int, 1)
	go func() {
		code, _ := call(http.MethodPut, "/"+id+"/folder", `{"folder":"kept"}`)
		status <- code
	}()
	waitUntil(t, 5*time.Second, "the other request changes the item", func() bool {
		_, it := call(http.MethodGet, "/"+id, "")
		return it["folder"] == "kept"
	})
	return status
}

// A merge is stored whole or not at all. When it is not, each row goes back to what it was, except one another request
// changed since: that row keeps what it has.
func TestMergeFailedSaveRestoresRowsNobodyChanged(t *testing.T) {
	for name, changed := range map[string]bool{"nobody changed them": false, "the survivor changed meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			st, call := newActions(t, actionRow("a", "x", time.Minute), actionRow("b", "y", time.Hour))
			var other <-chan int
			st.row = func(string) error {
				st.row = nil
				if changed {
					other = meanwhile(t, call, "a")
				}
				return errStoreDown
			}
			if code, out := call(http.MethodPost, "/merge", `{"items":[{"id":"a"},{"id":"b"}]}`); code != http.StatusServiceUnavailable {
				t.Fatalf("a merge that was not stored answered %d %v", code, out)
			}
			if changed {
				if code := <-other; code != http.StatusOK {
					t.Fatalf("the other request answered %d", code)
				}
			}
			if ids := listedIDs(t, call); !ids["a"] || !ids["b"] {
				t.Fatalf("listed after the failed merge: %v", ids)
			}
			_, a := call(http.MethodGet, "/a", "")
			if changed && a["folder"] != "kept" {
				t.Fatalf("undoing the merge took the other request's change: %v", a["folder"])
			}
			if !changed && a["merged_from"] != nil {
				t.Fatalf("the survivor still stands for %v", a["merged_from"])
			}
		})
	}
}

// Splitting a merged row again is not undone when its write fails: the rows stay apart in memory.
func TestUnmergeFailedSaveStaysSplit(t *testing.T) {
	st, call := newActions(t, actionRow("a", "x", time.Minute), actionRow("b", "y", time.Hour))
	if code, out := call(http.MethodPost, "/merge", `{"items":[{"id":"a"},{"id":"b"}]}`); code != http.StatusOK {
		t.Fatalf("merge: %d %v", code, out)
	}
	if ids := listedIDs(t, call); !ids["a"] || ids["b"] {
		t.Fatalf("listed after the merge: %v", ids)
	}
	st.row = func(string) error { return errStoreDown }
	if code, out := call(http.MethodPost, "/merge/undo", `{"id":"a"}`); code != http.StatusOK {
		t.Fatalf("undo: %d %v", code, out)
	}
	if ids := listedIDs(t, call); !ids["a"] || !ids["b"] {
		t.Fatalf("listed after the undo: %v", ids)
	}
}

// A move into a folder that was not stored is undone, but not over a later move.
func TestFolderFailedSaveKeepsALaterMove(t *testing.T) {
	st, call := newActions(t, actionRow("a", "x", time.Minute))
	var other <-chan int
	st.row = func(string) error {
		st.row = nil
		other = meanwhile(t, call, "a")
		return errStoreDown
	}
	if code, _ := call(http.MethodPut, "/a/folder", `{"folder":"first"}`); code != http.StatusInternalServerError {
		t.Fatalf("a move that was not stored answered %d", code)
	}
	if code := <-other; code != http.StatusOK {
		t.Fatalf("the later move answered %d", code)
	}
	if _, a := call(http.MethodGet, "/a", ""); a["folder"] != "kept" {
		t.Fatalf("folder %v after the failed move", a["folder"])
	}
}

// A rule counts only once it is stored: until then, and when that fails, no list has it and no item changed. An item
// that moved on while the rule was being stored is judged as it is then.
func TestRulesAreStoredBeforeTheyCount(t *testing.T) {
	for _, tc := range []struct{ list, body string }{
		{"mutes", `{"item_id":"a","tag":"sender"}`},
		{"policies", `{"item_id":"a","tag":"sender","tier":"noise"}`},
	} {
		t.Run(tc.list, func(t *testing.T) {
			st, call := newActions(t, actionRow("a", "x", time.Minute))
			listed := func() ([]any, bool) {
				_, out := call(http.MethodGet, "/"+tc.list, "")
				rules, ok := out[tc.list].([]any) // null until there was one
				return rules, ok
			}
			untouched := func(when string) {
				t.Helper()
				if rules, _ := listed(); len(rules) != 0 {
					t.Errorf("%s: %v", when, rules)
				}
				if _, a := call(http.MethodGet, "/a", ""); a["done_at"] != nil || a["tier"] != record.TierAction {
					t.Errorf("%s: done %v, tier %v", when, a["done_at"], a["tier"])
				}
			}
			untouched("before")
			failed := false
			st.setting = func(string) error {
				if failed {
					return nil
				}
				failed = true
				untouched("while it is being stored")
				return errStoreDown
			}
			if code, _ := call(http.MethodPost, "/"+tc.list, tc.body); code < 500 {
				t.Fatalf("a rule that was not stored answered %d", code)
			}
			untouched("after the failure")
			st.setting = func(string) error {
				st.setting = nil
				if code, _ := call(http.MethodPost, "/a/done", `{"done":true}`); code != http.StatusOK {
					t.Errorf("filing the item meanwhile: %d", code)
				}
				return nil
			}
			if code, _ := call(http.MethodPost, "/"+tc.list, tc.body); code != http.StatusOK {
				t.Fatalf("the retry answered %d", code)
			}
			if _, a := call(http.MethodGet, "/a", ""); a["done_by"] != "user" || a["tier"] != record.TierAction {
				t.Fatalf("the rule changed an item filed meanwhile: done by %v, tier %v", a["done_by"], a["tier"])
			}
			if rules, ok := listed(); !ok || len(rules) != 1 {
				t.Fatalf("after the retry: %v", rules)
			}
		})
	}
}

// A stored policy is in force even when an item's row could not follow: the automatic starts it bears on are looked at
// again although the request reports the failure.
func TestPolicyKeptWithAFailedRowStillReachesAutoStarts(t *testing.T) {
	waiting := actionRow("s", "y", time.Hour)
	at := time.Now().UTC().Add(time.Hour)
	waiting.Suggestion = &record.InboxSuggestion{Version: 1, Kind: "agent", Text: "Look into it", AutoStartAt: &at}
	st, call := newActions(t, actionRow("a", "x", time.Minute), waiting)
	deadline := func() any {
		_, it := call(http.MethodGet, "/s", "")
		sg, _ := it["suggestion"].(map[string]any)
		if sg == nil {
			t.Fatalf("no suggestion on %v", it)
		}
		return sg["auto_start_at"]
	}
	if deadline() == nil {
		t.Fatal("no automatic start to begin with")
	}
	st.row = func(id string) error {
		if id == "a" {
			return errStoreDown
		}
		return nil
	}
	if code, _ := call(http.MethodPost, "/policies", `{"item_id":"a","tag":"sender","tier":"noise"}`); code != http.StatusInternalServerError {
		t.Fatalf("a policy whose item was not stored answered %d", code)
	}
	if got := deadline(); got != nil {
		t.Fatalf("the automatic start is still due at %v", got)
	}
}

// A source is a choice of its own beside its labels, also when every item of it has one.
func TestSourceOptionsKeepTheSourceOfLabeledItems(t *testing.T) {
	it := actionRow("a", "x", time.Minute)
	it.SourceLabel = "weekly"
	_, call := newActions(t, it)
	_, out := call(http.MethodGet, "/sources", "")
	got := map[string]bool{}
	for _, x := range out["source_options"].([]any) {
		o := x.(map[string]any)
		label, _ := o["source_label"].(string)
		got[o["source"].(string)+"/"+label] = true
	}
	if !got["acme/"] || !got["acme/weekly"] {
		t.Fatalf("source options %v", got)
	}
}

// Reconciling an item that is done already answers from what it was when it was judged, while other requests reopen
// and file it (run with -race).
func TestReconcileAnswersWhileTheItemMoves(t *testing.T) {
	svc, _, call := actionService(t, actionRow("a", "x", time.Hour))
	args, err := json.Marshal(w.InboxReconcileRequest{Action: w.InboxReconcileDone, ItemID: "a", Version: "older", Reason: "Merged",
		EvidenceURL: "https://github.com/org/repo/pull/1", ResolvedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 60 {
			body := `{"done":true}`
			if i%2 == 1 {
				body = `{"done":false}`
			}
			if code, _ := call(http.MethodPost, "/a/done", body); code != http.StatusOK {
				t.Errorf("done %d: %d", i, code)
			}
		}
	})
	wg.Go(func() {
		for range 60 {
			res := svc.Tool(t.Context(), assistant.ToolCall{SessionID: "main", Name: inboxreconcile.ToolName, Arguments: args})
			text := res.Content[0].Text
			if res.IsError && !strings.Contains(text, "version mismatch") && !strings.Contains(text, "pending filing") || !res.IsError && !strings.Contains(text, `"user"`) {
				t.Errorf("reconcile answered %s", text)
			}
		}
	})
	wg.Wait()
}
