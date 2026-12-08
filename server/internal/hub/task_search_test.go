package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Task list's search (#24893): each manager's roster entry says whether its list takes `q`, the hello lists
// tasks_search_v1 only while every connected manager's does, a merged read passes `q` on to each as it came, and a
// search a manager it would ask cannot serve is refused rather than answered half searched.
func TestCoreTaskSearchNeedsEveryManager(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	h.store = newMemStore()
	mux := h.routes()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	const personal, team = assistantwire.AssistantID, "m-5e4c3b"
	personalToken := busToken(t, h, personal, "Personal")
	teamToken := busToken(t, h, team, "Team")
	var mu sync.Mutex
	asked := map[string]string{} // manager → the `q` its list was read with
	answer := func(id string) rpc.Handler {
		return func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method != assistantwire.MethodHTTP {
				return nil, nil
			}
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			query, err := url.ParseQuery(req.Query)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			asked[id] = query.Get("q")
			mu.Unlock()
			body, err := json.Marshal(assistantwire.TaskList{Tasks: []assistantwire.TaskSummary{}})
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
		}
	}
	connect := func(id, token, epoch string, search bool) {
		t.Helper()
		r := dialRawBusWith(t, srv, token, answer(id))
		caps := []string{assistantwire.CapabilityConfigOwn, assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes}
		if search {
			caps = append(caps, assistantwire.CapabilityTaskSearch)
		}
		if err := r.call(assistantwire.MethodHello, map[string]any{"id": id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: epoch, Seq: 1, TasksKernel: true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	searching := func() map[string]bool {
		t.Helper()
		list, err := h.managerList(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, m := range list {
			out[m.ID] = m.TasksSearchV1
		}
		return out
	}

	connect(personal, personalToken, "personal", true)
	connect(team, teamToken, "older", false)
	if got := searching(); !got[personal] || got[team] {
		t.Fatalf("roster search flags %v, want only %s", got, personal)
	}
	if slices.Contains(h.taskContractsFeatures(), assistantwire.CapabilityTaskSearch) {
		t.Fatal("tasks_search_v1 listed while a connected manager does not search")
	}
	for _, manager := range []string{"", team} {
		out := taskHTTP(t, mux, http.MethodGet, "/api/v1/tasks?q=release", h.cfg.Token, manager, "", "", http.StatusConflict)
		if !strings.Contains(out, assistantwire.CodeTaskSearchUnavailable) {
			t.Fatalf("search with %q asking an older manager: %s", manager, out)
		}
	}
	taskHTTP(t, mux, http.MethodGet, "/api/v1/tasks?q=release", h.cfg.Token, personal, "", "", http.StatusOK)
	mu.Lock()
	if _, reached := asked[team]; reached || asked[personal] != "release" {
		t.Fatalf("a refused search reached a manager: %v", asked)
	}
	mu.Unlock()
	// Blank words are no search: the older manager is asked as before.
	taskHTTP(t, mux, http.MethodGet, "/api/v1/tasks?q=%20", h.cfg.Token, "", "", "", http.StatusOK)
	mu.Lock()
	if _, reached := asked[team]; !reached {
		t.Fatalf("a read without words skipped the older manager: %v", asked)
	}
	clear(asked)
	mu.Unlock()
	connect(team, teamToken, "newer", true)
	if got := searching(); !got[personal] || !got[team] {
		t.Fatalf("roster search flags %v, want both", got)
	}
	if !slices.Contains(h.taskContractsFeatures(), assistantwire.CapabilityTaskSearch) {
		t.Fatal("tasks_search_v1 missing with every manager searching")
	}
	taskHTTP(t, mux, http.MethodGet, "/api/v1/tasks?filter=closed&q=Release+notes", h.cfg.Token, "", "", "", http.StatusOK)
	mu.Lock()
	defer mu.Unlock()
	if asked[personal] != "Release notes" || asked[team] != "Release notes" {
		t.Fatalf("the managers were asked %v, want each with q", asked)
	}
}
