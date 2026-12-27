package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type countingHub struct {
	mu            sync.Mutex
	invalidations int
	last          string
}

func (h *countingHub) Invalidate(contribution string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalidations++
	h.last = contribution
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.invalidations
}

func TestFirstCreateInvalidatesHubAndRecordsSyncThenReplayDoesNot(t *testing.T) {
	f := newFakeYouTrack(t)
	a := f.app()
	hub := &countingHub{}
	a.hub = hub
	args := []byte(`{"project_id":"0-7","summary":"Once only"}`)

	if _, err := a.doAction(t.Context(), "rework-1", "youtrack_create_issue", args); err != nil {
		t.Fatal(err)
	}
	if hub.count() != 1 || hub.last != pageUI {
		t.Fatalf("first create invalidations=%d contribution=%q", hub.count(), hub.last)
	}
	st := a.status()
	firstSync, ok := st["last_sync"]
	if !ok {
		t.Fatal("first successful create did not update last_sync")
	}

	if _, err := a.doAction(t.Context(), "rework-1", "youtrack_create_issue", args); err != nil {
		t.Fatal(err)
	}
	if hub.count() != 1 {
		t.Fatalf("replay invalidated the hub again: %d calls", hub.count())
	}
	if got := a.status()["last_sync"]; got != firstSync {
		t.Fatalf("replay updated last_sync: %v -> %v", firstSync, got)
	}
}

func TestLeaderReportsNotReplayedAndDoneCacheReportsReplayed(t *testing.T) {
	s := newWriteStore("")
	var calls int
	key := "youtrack_create_issue:" + `{"project_id":"0-7","summary":"x"}`
	text, replayed, err := s.commitCtx(context.Background(), "lead-1", key, key, func() (string, error) {
		calls++
		return "created", nil
	})
	if err != nil || replayed || text != "created" {
		t.Fatalf("leader: text=%q replayed=%v err=%v", text, replayed, err)
	}
	text, replayed, err = s.commitCtx(context.Background(), "lead-1", key, key, func() (string, error) {
		calls++
		return "created", nil
	})
	if err != nil || !replayed || text != "created" {
		t.Fatalf("done replay: text=%q replayed=%v err=%v", text, replayed, err)
	}
	if calls != 1 {
		t.Fatalf("fn calls=%d", calls)
	}
}

func TestFinishMarksPanickedFlight(t *testing.T) {
	s := newWriteStore("")
	flight := &inFlightWrite{done: make(chan struct{})}
	s.inflight["p"] = flight
	ch := make(chan callResult, 1)
	ch <- callResult{panicked: true, err: errUnknownOutcome}
	s.finish("p", flight, writeReceipt{Key: "k", Status: "pending"}, ch)
	if !flight.panicked {
		t.Fatal("panicked flight was not flagged")
	}
	select {
	case <-flight.done:
	default:
		t.Fatal("flight done channel not closed")
	}
}

func issueCapServer(t *testing.T, totalAt250 int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
		n := 50
		if skip >= 250 {
			n = totalAt250
		}
		if skip > 250 {
			n = 0
		}
		items := make([]issue, 0, n)
		for i := 0; i < n; i++ {
			idx := skip + i
			items = append(items, issue{
				ID:         fmt.Sprintf("2-%d", idx),
				IDReadable: fmt.Sprintf("READ-%d", idx),
				Summary:    fmt.Sprintf("Issue %d", idx),
				Project:    project{ID: "0-7", Name: "Reading"},
			})
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
}

func disclosureTitles(v *wire.View) []string {
	var out []string
	for _, sec := range v.Sections[1:] {
		for _, it := range sec.Items {
			if it.Type == wire.ComponentEmpty {
				out = append(out, it.Title)
			}
		}
	}
	return out
}

func TestIssueTruncationExact250Vs251(t *testing.T) {
	for _, tc := range []struct {
		name       string
		probeCount int
		want       bool
	}{
		{"exactly 250", 0, false},
		{"251st item", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := issueCapServer(t, tc.probeCount)
			t.Cleanup(srv.Close)
			a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Skip: 200})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			titles := disclosureTitles(v)
			joined := strings.Join(titles, "\n")
			if tc.want {
				if !strings.Contains(joined, "250") {
					t.Fatalf("expected count disclosure, got %q", joined)
				}
			} else if strings.Contains(joined, "250") {
				t.Fatalf("exact 250 items falsely disclosed truncation: %q", joined)
			}
		})
	}
}

func TestProjectsAllArchivedPageCapShowsCountlessNotice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
		ps := make([]project, projectPageSize)
		for i := range ps {
			ps[i] = project{ID: fmt.Sprintf("old-%d-%d", skip, i), Name: "Archived", Archived: true}
		}
		_ = json.NewEncoder(w).Encode(ps)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "projects"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		var empty []string
		for _, sec := range v.Sections {
			for _, it := range sec.Items {
				if it.Type == wire.ComponentEmpty {
					empty = append(empty, it.Title)
				}
			}
		}
		joined := strings.Join(empty, "\n")
		if strings.Contains(joined, "1") && strings.Contains(joined, "shown") {
			t.Fatalf("%s: zero rows reported as one: %q", locale, joined)
		}
		if !strings.Contains(joined, textsFor(locale).truncatedEmpty) {
			t.Fatalf("%s: missing no-count truncation notice: %q", locale, joined)
		}
	}
}

func TestToolsRejectFieldsOutsideTheirOwnSchema(t *testing.T) {
	a := newFakeYouTrack(t).app()
	for _, tc := range []struct {
		name string
		args string
	}{
		{"youtrack_issues", `{"skip":0,"issue_id":"2-42"}`},
		{"youtrack_projects", `{"skip":0,"issue_id":"2-42"}`},
		{"youtrack_issue", `{"issue_id":"2-42","skip":0}`},
	} {
		if _, err := a.callTool(t.Context(), tc.name, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("%s accepted foreign field", tc.name)
		}
	}
	// Valid per-tool arguments still decode and run.
	if _, err := a.callTool(t.Context(), "youtrack_issues", json.RawMessage(`{"skip":0}`)); err != nil {
		t.Fatalf("issues: %v", err)
	}
	if _, err := a.callTool(t.Context(), "youtrack_issue", json.RawMessage(`{"issue_id":"2-42"}`)); err != nil {
		t.Fatalf("issue: %v", err)
	}
	if _, err := a.callTool(t.Context(), "youtrack_projects", json.RawMessage(`{"skip":0}`)); err != nil {
		t.Fatalf("projects: %v", err)
	}
	// Unknown tool name is reported before argument decoding.
	_, err := a.callTool(t.Context(), "youtrack_not_real", json.RawMessage(`{not json`))
	if err == nil || !strings.Contains(err.Error(), "no tool youtrack_not_real") {
		t.Fatalf("unknown tool err=%v", err)
	}
}

func TestStrictJSONRejectsInvalidUTF8(t *testing.T) {
	if err := checkStrictJSONObject([]byte("{\"summary\":\"a\xffb\"}"), maxArgsBytes, true, true); err == nil {
		t.Fatal("invalid UTF-8 object accepted")
	}
	if err := decode(json.RawMessage("{\"project_id\":\"0-7\",\"summary\":\"a\xff\"}"), &createArgs{}); err == nil {
		t.Fatal("decode accepted invalid UTF-8")
	}
}

func TestLeaderCancelDoesNotKillConcurrentWaiterWrite(t *testing.T) {
	var posts atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/admin/projects/0-7":
			_ = json.NewEncoder(w).Encode(project{ID: "0-7", Name: "Reading"})
		case r.URL.Path == "/api/admin/projects/0-7/issues":
			posts.Add(1)
			entered <- struct{}{}
			<-release
			_ = json.NewEncoder(w).Encode(sampleIssue())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	hub := &countingHub{}
	a.hub = hub
	waiterWaiting := make(chan struct{}, 1)
	a.receipts.onWait = func() { waiterWaiting <- struct{}{} }

	leaderCtx, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "cancel-1", "youtrack_create_issue",
			[]byte(`{"project_id":"0-7","summary":"Cancel leader"}`))
		leaderErr <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("remote createIssue never started")
	}

	waiterResult := make(chan map[string]any, 1)
	waiterErr := make(chan error, 1)
	go func() {
		out, err := a.doAction(context.Background(), "cancel-1", "youtrack_create_issue",
			[]byte(`{"project_id":"0-7","summary":"Cancel leader"}`))
		if err != nil {
			waiterErr <- err
			return
		}
		waiterResult <- out
	}()
	select {
	case <-waiterWaiting:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not join the inflight write")
	}

	cancel()
	// The leader's own wait returns cancellation, but the detached write keeps running.
	select {
	case <-leaderErr:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not return after cancel")
	}
	close(release)

	select {
	case err := <-waiterErr:
		t.Fatalf("waiter lost the in-flight write after leader cancel: %v", err)
	case out := <-waiterResult:
		if !strings.Contains(out["text"].(string), "Created YouTrack issue") {
			t.Fatalf("unexpected waiter result: %v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never received the first write result")
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("createIssue calls=%d, want exactly 1", got)
	}
	// The detached write succeeded even though the leader stopped waiting; the
	// first successful write itself must record sync and invalidate exactly once.
	if got := hub.count(); got != 1 || hub.last != pageUI {
		t.Fatalf("hub invalidations=%d contribution=%q, want exactly 1 for %q", got, hub.last, pageUI)
	}
	syncAt, ok := a.status()["last_sync"]
	if !ok {
		t.Fatal("successful detached write did not update last_sync")
	}

	// A later replay of the same request_id is a done-cache hit and must not
	// record sync or invalidate the hub again.
	if _, err := a.doAction(context.Background(), "cancel-1", "youtrack_create_issue",
		[]byte(`{"project_id":"0-7","summary":"Cancel leader"}`)); err != nil {
		t.Fatalf("replay after detached write failed: %v", err)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("replay invalidated the hub again: %d calls", got)
	}
	if got := a.status()["last_sync"]; got != syncAt {
		t.Fatalf("replay changed last_sync: %v -> %v", syncAt, got)
	}
}

func TestProjectsExact250Vs251Active(t *testing.T) {
	for _, tc := range []struct {
		name      string
		total     int
		wantTrunc bool
	}{
		{"exactly 250 active", 250, false},
		{"251 active", 251, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
				end := min(skip+projectPageSize, tc.total)
				ps := make([]project, 0, max(0, end-skip))
				for i := skip; i < end; i++ {
					ps = append(ps, project{ID: fmt.Sprintf("p-%d", i), Name: fmt.Sprintf("Project %d", i), ShortName: "P"})
				}
				_ = json.NewEncoder(w).Encode(ps)
			}))
			t.Cleanup(srv.Close)
			a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "projects"})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			if len(v.Sections[0].Items) != 250 {
				t.Fatalf("rows=%d, want 250", len(v.Sections[0].Items))
			}
			joined := strings.Join(disclosureTitles(v), "\n")
			if tc.wantTrunc {
				if !strings.Contains(joined, "250") {
					t.Fatalf("251 projects must disclose first 250, got %q", joined)
				}
			} else if joined != "" {
				t.Fatalf("exact 250 projects must not disclose truncation, got %q", joined)
			}
		})
	}
}
