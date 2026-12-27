package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func clickUpInit(token, dir string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"api_token": token},
		Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: dir},
	}}
}

func TestRegressionEmptyInitClearsCredentialsAndStatus(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), clickUpInit(testToken, ""), nil); err != nil {
		t.Fatal(err)
	}
	a.record(errToken)
	if _, err := a.init(t.Context(), clickUpInit("  \t\n", ""), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status(); got["state"] != "not_configured" || got["error"] != nil || got["last_sync"] != nil {
		t.Fatalf("empty reinitialization retained old state: %v", got)
	}
}

func TestRegressionNilHubDoesNotPanicAfterWrite(t *testing.T) {
	f := newFakeClickUp(t)
	a := newApp()
	if _, err := a.init(t.Context(), clickUpInit(testToken, ""), nil); err != nil {
		t.Fatal(err)
	}
	a.client = newClient(f.srv.URL, testToken)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("typed-nil hub panicked after a successful write: %v", r)
		}
	}()
	if _, err := a.doAction(t.Context(), "nil-hub-1", "clickup_update_status", []byte(`{"task_id":"task-1","status":"done"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestRegressionStrictJSONObjectsAndFoldedDuplicates(t *testing.T) {
	a := newFakeClickUp(t).app()
	for _, raw := range []string{
		`null`,
		`{"contribution":"clickup","contribution":"clickup"}`,
		`{"contribution":"clickup","Contribution":"clickup"}`,
		`{"unseen":1,"unſeen":2}`,
	} {
		if _, err := a.connector(t.Context(), "status", json.RawMessage(raw)); err == nil {
			t.Errorf("connector accepted non-object or duplicate/folded keys: %s", raw)
		}
	}
	for _, raw := range []string{
		`null `,
		`{"name":"first","name":"second"}`,
		`{"name":"first","Name":"second"}`,
		`{"status":"open","ſtatus":"done"}`,
	} {
		var out createArgs
		if err := decode(json.RawMessage(raw), &out); err == nil {
			t.Errorf("arguments accepted non-object or duplicate/folded keys: %s", raw)
		}
	}
	for _, raw := range []string{`{} {}`, `[]`} {
		var out createArgs
		if err := decode(json.RawMessage(raw), &out); err == nil {
			t.Errorf("arguments accepted trailing data or a non-object: %s", raw)
		}
	}
}

func TestRegressionIDTokenAndApprovalBoundaries(t *testing.T) {
	for _, id := range []string{".", "..", `a\b`, "a\tb", "a‮b"} {
		if err := validID(id); err == nil {
			t.Errorf("validID accepted unsafe path segment %q", id)
		}
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	for _, token := range []string{"pk with space", "pk‮bidi"} {
		if err := newClient(srv.URL, token).do(t.Context(), http.MethodGet, "/user", nil, nil, nil); err == nil {
			t.Errorf("client sent invalid token %q", token)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("invalid tokens reached the HTTP server %d times", calls.Load())
	}

	for _, raw := range []string{
		`{"list_id":"list-1","name":"bad‮name"}`,
		`{"list_id":"list-1","name":"safe","description":"bad‮description"}`,
	} {
		if _, err := describeAction("clickup_create_task", json.RawMessage(raw)); err == nil {
			t.Errorf("approval accepted BiDi control text: %s", raw)
		}
	}
	if _, err := describeAction("clickup_update_status", json.RawMessage(`{"task_id":"task-1","status":"bad‮status"}`)); err == nil {
		t.Error("status approval accepted BiDi control text")
	}
}

func TestInvalidUTF8IsRejectedAtTextIDAndTokenBoundaries(t *testing.T) {
	invalid := "before" + string([]byte{0xff}) + "after"
	for name, err := range map[string]error{
		"task text": validText(invalid, maxNameChars, false),
		"ID":        validID(invalid),
		"token":     validAPIToken(invalid),
	} {
		if err == nil {
			t.Errorf("%s accepted an invalid UTF-8 byte", name)
		}
	}
	if err := (createArgs{ListID: "list-1", Name: "safe", Description: invalid}).validate(); err == nil {
		t.Error("task description accepted an invalid UTF-8 byte")
	}
	if err := (statusArgs{TaskID: "task-1", Status: invalid}).validate(); err == nil {
		t.Error("task status accepted an invalid UTF-8 byte")
	}

	// A properly encoded replacement rune is valid input; only malformed bytes are rejected.
	for name, err := range map[string]error{
		"task text": validText("before�after", maxNameChars, false),
		"ID":        validID("task-�"),
		"token":     validAPIToken("pk-�"),
	} {
		if err != nil {
			t.Errorf("%s rejected properly encoded UTF-8: %v", name, err)
		}
	}
}

func TestRawJSONRejectsInvalidUTF8AtEveryEntryPoint(t *testing.T) {
	replacement := string([]byte{0xef, 0xbf, 0xbd})
	invalidName := []byte("{\"list_id\":\"list-1\",\"name\":\"a\xffb\"}")
	validName := []byte(`{"list_id":"list-1","name":"a` + replacement + `b"}`)
	invalidTeam := []byte("{\"team_id\":\"team-\xff1\"}")
	validTeam := []byte(`{"team_id":"team-` + replacement + `"}`)

	cases := []struct {
		name           string
		invalid, valid []byte
		call           func([]byte) error
	}{
		{name: "decode", invalid: invalidName, valid: validName, call: func(raw []byte) error {
			var out createArgs
			return decode(raw, &out)
		}},
		{name: "describeAction", invalid: invalidName, valid: validName, call: func(raw []byte) error {
			_, err := describeAction("clickup_create_task", raw)
			return err
		}},
		{name: "doAction", invalid: invalidName, valid: validName, call: func(raw []byte) error {
			a := newFakeClickUp(t).app()
			_, err := a.doAction(t.Context(), "raw-json-utf8", "clickup_create_task", raw)
			return err
		}},
		{name: "callTool", invalid: invalidTeam, valid: validTeam, call: func(raw []byte) error {
			a := newFakeClickUp(t).app()
			_, err := a.callTool(t.Context(), "clickup_teams", raw)
			return err
		}},
		{name: "connector", invalid: invalidTeam, valid: validTeam, call: func(raw []byte) error {
			a := newFakeClickUp(t).app()
			envelope := append([]byte(`{"name":"clickup_teams","args":`), raw...)
			envelope = append(envelope, '}')
			_, err := a.connector(t.Context(), "tools.call", envelope)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(tc.invalid); err == nil {
				t.Fatal("raw JSON containing an invalid UTF-8 byte was accepted")
			}
			if err := tc.call(tc.valid); err != nil {
				t.Fatalf("raw JSON containing a properly encoded U+FFFD was rejected: %v", err)
			}
		})
	}
}

type regressionRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn regressionRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestRegressionTransportErrorsRedactTokenAndProxyCredentials(t *testing.T) {
	proxySecret := "synthetic-proxy-secret"
	c := newClient("https://api.clickup.com/api/v2", testToken)
	c.http = &http.Client{Transport: regressionRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("Ⱥ HTTP://alice:" + proxySecret + "@proxy.example:8080 failed; token=" + testToken)
	})}
	err := c.do(t.Context(), http.MethodGet, "/user", nil, nil, nil)
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, secret := range []string{testToken, proxySecret, "alice:"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("transport error leaked %q: %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "Ⱥ") {
		t.Fatalf("multibyte prefix was lost or shifted during redaction: %v", err)
	}
}

func TestRegressionFinalWriteFailureLeavesPendingReceipt(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.commit("rollback-1", "key-1", func() (string, error) {
		if err := os.Remove(store.path); err != nil {
			return "", err
		}
		if err := os.Mkdir(store.path, 0o700); err != nil {
			return "", err
		}
		return "remote-done", nil
	})
	if err == nil {
		t.Fatal("expected final persistence failure")
	}
	called := false
	_, err = store.commit("rollback-1", "key-1", func() (string, error) {
		called = true
		return "unexpected-retry", nil
	})
	if err == nil || called {
		t.Fatalf("final write failure became a successful in-memory replay: err=%v called=%v", err, called)
	}
}

func TestRegressionReceiptSymlinkIsRejected(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("receipt startup followed a symbolic link")
	}
}

func TestRegressionDraftIDFitsReceiptPrefix(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	_, err = a.action(t.Context(), withAction(r, "confirm-create", pageState{
		Mode: "review-create", ListID: "list-1", Name: "Safe title", DraftID: strings.Repeat("d", 128),
	}))
	if err == nil {
		t.Fatal("an oversized prefixed draft receipt was accepted; it cannot be reopened")
	}
}

func TestTeamTasksPaginationUsesOnlyPageLength(t *testing.T) {
	tasks := make([]task, 100)
	for i := range tasks {
		tasks[i] = task{ID: fmt.Sprintf("task-%d", i), Name: "Task"}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"user":{"id":42,"username":"reader"}}`)
		case "/team/team-1/task":
			switch r.URL.Query().Get("page") {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks})
			case "2":
				_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks[:1]})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"tasks": []task{}})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	// This endpoint returns only tasks. A full page means another page may exist, not that one is guaranteed.
	text, err := a.callTool(t.Context(), "clickup_tasks", json.RawMessage(`{"team_id":"team-1"}`))
	if err != nil || !strings.Contains(text, "Next page: 1") {
		t.Fatalf("a full page should offer to check the next page: %v\n%s", err, text)
	}
	for _, raw := range []string{`{"team_id":"team-1","page":1}`, `{"team_id":"team-1","page":2}`} {
		text, err = a.callTool(t.Context(), "clickup_tasks", json.RawMessage(raw))
		if err != nil || strings.Contains(text, "Next page:") {
			t.Fatalf("an empty or short page must stop pagination: %v\n%s", err, text)
		}
	}
}

func TestRegressionViewLimitIsDisclosed(t *testing.T) {
	f := newMoreClickUp(t, 1000)
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{
		Mode: "tasks", TeamID: "team-1", TeamName: "Personal", Page: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("disclosed capped view violates wire bounds: %v", err)
	}
	for _, section := range v.Sections {
		for _, item := range section.Items {
			if strings.Contains(item.Text, "not shown") || strings.Contains(item.Title, "not shown") {
				return
			}
		}
	}
	t.Fatal("the capped task list silently hid the remaining tasks")
}

func TestRegressionDistinctReceiptRequestsOverlap(t *testing.T) {
	store := newWriteStore("")
	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = store.commit("request-a", "key-a", func() (string, error) {
			close(enteredA)
			<-release
			return "a", nil
		})
	}()
	<-enteredA
	go func() {
		defer wg.Done()
		_, _ = store.commit("request-b", "key-b", func() (string, error) {
			close(enteredB)
			<-release
			return "b", nil
		})
	}()
	watchdog := time.After(5 * time.Second)
	select {
	case <-enteredB:
	case <-watchdog:
		close(release)
		wg.Wait()
		t.Fatal("a different request_id was blocked behind the first network operation")
	}
	close(release)
	wg.Wait()
}

func TestRegressionCancelledReadKeepsCancellation(t *testing.T) {
	c := newClient("https://api.clickup.com/api/v2", testToken)
	c.http = &http.Client{Transport: regressionRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.do(ctx, http.MethodGet, "/user", nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("transport cancellation was flattened: %v", err)
	}
}
