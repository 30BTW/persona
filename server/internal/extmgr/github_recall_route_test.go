//go:build !persona_without_github && !persona_core_only && !persona_without_lark

package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/conformance/githubtest"
)

// End to end: a comment the real GitHub connector wrote through the gate is taken back by the route against a fake
// GitHub. The ledger offers the recall, the user's device asks for it, GitHub is asked once to delete exactly that
// comment, and the ledger shows it taken back; asking again deletes nothing more.
func TestRecallRouteTakesBackAGitHubComment(t *testing.T) {
	needsLarkModule(t)
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/example-org/example-repo/issues/12/comments":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":3000000001,"html_url":"https://github.com/example-org/example-repo/issues/12#issuecomment-3000000001"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/example-org/example-repo/issues/comments/3000000001":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	h := newTestManager(t)
	st := newSentLedgerStore()
	h.store = st
	h.connectors = h.newConnectors([]connector.Rule{{Connector: "github", Action: "github_comment", Decision: connector.Allow}})
	if err := h.addConnector(githubtest.Open(t, srv.URL)); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"Looks good."}`)
	if r := h.callConnector(context.Background(), asker{}, "github_comment", args); r.IsError {
		t.Fatalf("write: %+v", r)
	}
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	read := func() map[string]any {
		t.Helper()
		code, out := call(t, mux, "GET", "/api/v1/connectors/sent", phone, "")
		items, _ := out["items"].([]any)
		if code != 200 || len(items) != 1 {
			t.Fatalf("%d %v", code, out)
		}
		return items[0].(map[string]any)
	}
	row := read()
	id := int64(row["id"].(float64))
	if row["can_recall"] != true || row["message_ref"] != "3000000001" || row["recalled_at"] != nil {
		t.Fatalf("before: %v", row)
	}

	code, out := call(t, mux, "POST", recallPath(id), phone, `{"confirm":true}`)
	if item, _ := out["item"].(map[string]any); code != 200 || item["recalled_at"] == nil || item["can_recall"] != false {
		t.Fatalf("recall: %d %v", code, out)
	}
	if after := read(); after["recalled_at"] == nil || after["can_recall"] != false {
		t.Fatalf("after: %v", after)
	}
	if code, out := call(t, mux, "POST", recallPath(id), phone, `{"confirm":true}`); code != 409 || out["code"] != RecallAlreadyRecalled {
		t.Fatalf("again: %d %v", code, out)
	}
	mu.Lock()
	defer mu.Unlock()
	const token = "Bearer example-token"
	want := "POST /repos/example-org/example-repo/issues/12/comments " + token + "\nDELETE /repos/example-org/example-repo/issues/comments/3000000001 " + token
	if strings.Join(seen, "\n") != want {
		t.Fatalf("GitHub saw %v", seen)
	}
}
