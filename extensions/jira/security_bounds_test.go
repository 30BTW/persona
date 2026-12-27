package main

import (
	"context"
	"encoding/base64"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProjectsToolAcceptsDocumentedProjectID(t *testing.T) {
	f := newFakeJira(t)
	text, err := f.app().callTool(t.Context(), "jira_projects", json.RawMessage(`{"project_id":"project-eng"}`))
	if err != nil {
		t.Fatalf("jira_projects rejected schema-documented project_id: %v", err)
	}
	if !strings.Contains(text, "Task") {
		t.Fatalf("jira_projects did not list issue types for project_id: %s", text)
	}
	if _, err := f.app().callTool(t.Context(), "jira_projects", json.RawMessage(`{"project_id":"bad\nid"}`)); err == nil {
		t.Fatal("jira_projects accepted control character in project_id")
	}
}

func TestIssueKeyPathTraversalAndUnsafeChars(t *testing.T) {
	badKeys := []string{
		"..",
		".",
		"../admin",
		`ENG-1\..\admin`,
		"ENG-1%2f..%2fadmin",
		"ENG-1?expand=all",
		"ENG-1#frag",
		"ENG-1\u202e",
		"ENG-1\x1b[31m",
		"ENG 1",
		"-ENG-1",
	}
	for _, key := range badKeys {
		if err := validKey(key); err == nil {
			t.Errorf("validKey(%q) unexpectedly succeeded", key)
		}
	}
	for _, good := range []string{"ENG-123", "A1_B-42", "10001"} {
		if err := validKey(good); err != nil {
			t.Errorf("validKey(%q) unexpectedly failed: %v", good, err)
		}
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"1","key":"ENG-1","fields":{"summary":"ok"}}`)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "detail", IssueKey: ".."}),
	}}); err == nil {
		t.Errorf("render accepted detail pageState with traversal key '..'")
	}
	if _, err := a.client.issue(t.Context(), ".."); err == nil {
		t.Errorf("client.issue accepted traversal key '..'")
	}
	if err := a.client.comment(t.Context(), "..", "hello"); err == nil {
		t.Errorf("client.comment accepted traversal key '..'")
	}
	if got := a.client.browseURL(".."); got != "" {
		t.Errorf("browseURL('..') = %q, want empty", got)
	}
	if hits.Load() != 0 {
		t.Errorf("server received %d requests for invalid issue keys, want 0", hits.Load())
	}
}

func TestWriteStoreRollbackOnFinalWriteFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.commit("req-rollback", "k1", func() (string, error) {
		if err := os.Remove(store.path); err != nil {
			t.Fatalf("remove receipt file: %v", err)
		}
		if err := os.Mkdir(store.path, 0o700); err != nil {
			t.Fatalf("mkdir blocker: %v", err)
		}
		return "Created Jira issue ENG-9", nil
	})
	if err == nil {
		t.Fatal("expected error when final receipt persist fails")
	}
	if text, err := store.commit("req-rollback", "k1", func() (string, error) {
		t.Fatal("fn must not run again for pending receipt")
		return "", nil
	}); err == nil {
		t.Fatalf("in-memory state diverged from disk: retry returned success %q instead of unknown-outcome error", text)
	}
}

func TestWriteStoreStartupBoundsAndSymlinks(t *testing.T) {
	t.Run("long DraftID cannot brick write-receipts reload", func(t *testing.T) {
		f := newFakeJira(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		longDraft := strings.Repeat("d", 125)
		r := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "confirm-create",
			State: ext.EncodeState(pageState{
				Mode: "review", DraftID: longDraft,
				Create: createArgs{ProjectID: "project-eng", IssueTypeID: "task", Summary: "Test"},
			}),
		}}
		if _, err := a.action(t.Context(), r); err == nil {
			t.Fatal("confirm-create accepted DraftID exceeding maxDraftIDBytes")
		}
		if _, reopenErr := openWriteStore(dir); reopenErr != nil {
			t.Fatalf("reload failed after rejected DraftID: %v", reopenErr)
		}
	})

	t.Run("25 large comments stay well under 2MiB and reload cleanly", func(t *testing.T) {
		f := newTextLimitJira(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		bigBody := strings.Repeat("字", maxTextChars)
		rawArgs, _ := json.Marshal(map[string]string{"key": "ENG-123", "body": bigBody})
		for i := range 25 {
			if _, err := a.doAction(t.Context(), fmt.Sprintf("big-comment-%d", i), "jira_comment", rawArgs); err != nil {
				t.Fatalf("comment %d failed: %v", i, err)
			}
		}
		info, err := os.Stat(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 64<<10 {
			t.Fatalf("hashed receipt store unexpectedly large: %d bytes", info.Size())
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("receipt store reload failed: %v", err)
		}
	})

	t.Run("openWriteStore and write reject symlinked receipt files", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		linkPath := filepath.Join(dir, "write-receipts.json")
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed a symlink")
		}
		store := newWriteStore(linkPath)
		store.entries["id-1"] = writeReceipt{Key: "k", Status: "done"}
		if err := store.write(); err == nil {
			t.Fatal("writeStore.write overwrote a symlink")
		}
	})

	t.Run("openWriteStore rejects >256 entries, empty key, trailing tokens, duplicate IDs, and allows case-sensitive IDs", func(t *testing.T) {
		dir := t.TempDir()
		entries := make(map[string]writeReceipt, 260)
		for i := range 260 {
			entries[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		data, _ := json.Marshal(entries)
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted >256 entries")
		}

		for name, raw := range map[string]string{
			"empty key":       `{"id-1":{"key":"","status":"done"}}`,
			"trailing token":  `{"id-1":{"key":"k","status":"done"}} {}`,
			"duplicate id":    `{"id-1":{"key":"k1","status":"done"},"id-1":{"key":"k2","status":"done"}}`,
			"control char id": `{"id\n1":{"key":"k","status":"done"}}`,
		} {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(d); err == nil {
				t.Errorf("openWriteStore accepted malformed receipt file (%s)", name)
			}
		}

		// Case-sensitive distinct hub request_ids must be accepted together.
		d := t.TempDir()
		rawCase := `{"Req-A":{"key":"k1","status":"done","text":"ok1"},"req-a":{"key":"k2","status":"done","text":"ok2"}}`
		if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(rawCase), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := openWriteStore(d)
		if err != nil || len(st.entries) != 2 {
			t.Fatalf("case-sensitive request_ids reload: len=%d err=%v", len(st.entries), err)
		}
	})
}

func TestOfflineReplayAndStatusRecording(t *testing.T) {
	var mode atomic.Int32 // 0=ok, 1=500, 2=401, 3=429
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case 2:
			w.WriteHeader(http.StatusUnauthorized)
			return
		case 3:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/issuetype":
			fmt.Fprint(w, `[{"id":"task","name":"Task","subtask":false}]`)
		case "/issue":
			fmt.Fprint(w, `{"id":"10002","key":"ENG-124"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	args := []byte(`{"project_id":"project-eng","issuetype_id":"task","summary":"Offline replay"}`)
	first, err := a.doAction(t.Context(), "create-offline-1", "jira_create", args)
	if err != nil {
		t.Fatal(err)
	}

	// Remote 401 on a new write records errToken -> not_signed_in.
	mode.Store(2)
	if _, err := a.doAction(t.Context(), "create-unauth", "jira_create", args); !errors.Is(err, errToken) {
		t.Fatalf("expected errToken, got %v", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status after 401 write = %v, want not_signed_in", st["state"])
	}

	// Replaying the completed receipt offline succeeds WITHOUT hitting remote
	// and WITHOUT falsely clearing the not_signed_in status.
	mode.Store(1)
	second, err := a.doAction(t.Context(), "create-offline-1", "jira_create", args)
	if err != nil {
		t.Fatalf("completed receipt replay failed when remote was offline: %v", err)
	}
	if second["text"] != first["text"] {
		t.Fatalf("replayed text = %v, want %v", second["text"], first["text"])
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("offline replay falsely cleared status: %v", st)
	}

	// Remote 429 records errRateLimited -> rate_limited.
	mode.Store(3)
	if _, err := a.doAction(t.Context(), "create-ratelimit", "jira_create", args); !errors.Is(err, errRateLimited) {
		t.Fatalf("expected errRateLimited, got %v", err)
	}
	if st := a.status(); st["state"] != "rate_limited" {
		t.Fatalf("status after 429 write = %v, want rate_limited", st["state"])
	}

	// Caller context.Canceled must not poison an ok status.
	mode.Store(0)
	if _, err := a.doAction(t.Context(), "create-recover", "jira_create", args); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("status after recovery = %v, want ok", st["state"])
	}
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = a.callTool(cancelCtx, "jira_assigned", nil)
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("caller cancellation poisoned status: %v", st)
	}
}

func TestAppInitNilResetAndConcurrency(t *testing.T) {
	t.Run("nil init does not panic", func(t *testing.T) {
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("expected error for nil ext.Init")
		}
	})

	t.Run("zero app status does not panic", func(t *testing.T) {
		a := &app{}
		st := a.status()
		if st["state"] != "not_configured" {
			t.Fatalf("state = %v, want not_configured", st["state"])
		}
	})

	t.Run("empty init clears previous credentials and page shows missingConfig when token absent", func(t *testing.T) {
		f := newFakeJira(t)
		a := f.app()
		emptyInit := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{}`)}}
		if _, err := a.init(t.Context(), emptyInit, nil); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "not_configured" {
			t.Fatalf("state after empty re-init = %v, want not_configured", st["state"])
		}
		// Base set, token empty -> page returns localized missingConfig view, not an error.
		a.client = newClient(f.srv.URL, "")
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		if err != nil || wire.CheckView(v) != nil {
			t.Fatalf("render with empty token: err=%v viewErr=%v", err, wire.CheckView(v))
		}
	})

	t.Run("init concurrent with callTool is race-free", func(t *testing.T) {
		f := newFakeJira(t)
		a := f.app()
		initParams := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
				Secrets: map[string]string{"access_token": testToken},
			},
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = a.init(t.Context(), initParams, nil)
			}()
			go func() {
				defer wg.Done()
				_, _ = a.callTool(t.Context(), "jira_assigned", nil)
			}()
		}
		wg.Wait()
	})
}

func TestADFRichTextBounds(t *testing.T) {
	t.Run("deeply nested ADF stops at depth cap quickly", func(t *testing.T) {
		const depth = 3000
		var b strings.Builder
		for range depth {
			b.WriteString(`{"type":"paragraph","content":[`)
		}
		b.WriteString(`{"type":"text","text":"deep-leaf"}`)
		for range depth {
			b.WriteString(`]}`)
		}
		raw := json.RawMessage(b.String())
		start := time.Now()
		got := richText(raw)
		elapsed := time.Since(start)
		if got != "" {
			t.Fatalf("expected depth-capped parser to drop node at depth %d, got %q", depth, got)
		}
		if elapsed > 200*time.Millisecond {
			t.Fatalf("deep ADF parsing took %v (quadratic re-parsing)", elapsed)
		}
	})

	t.Run("massive wide ADF fanout is bounded", func(t *testing.T) {
		const fanout = 20000
		var b strings.Builder
		b.WriteString(`{"type":"doc","content":[`)
		for i := range fanout {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"type":"text","text":"w"}`)
		}
		b.WriteString(`]}`)
		got := richText(json.RawMessage(b.String()))
		if len([]rune(got)) > maxADFRichTextRune {
			t.Fatalf("richText output unbounded: %d runes", len([]rune(got)))
		}
		if strings.Count(got, "w") > maxADFNodes {
			t.Fatalf("richText visited %d nodes, exceeds maxADFNodes=%d", strings.Count(got, "w"), maxADFNodes)
		}
	})

	t.Run("deep branch past maxADFDepth still preserves shallow sibling text and bounds attrs skip bomb", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"type":"doc","content":[`)
		for range maxADFDepth + 2 {
			b.WriteString(`{"type":"paragraph","content":[`)
		}
		b.WriteString(`{"type":"text","text":"too-deep"}`)
		for range maxADFDepth + 2 {
			b.WriteString(`]}`)
		}
		b.WriteString(`,{"type":"paragraph","content":[{"type":"text","text":"shallow-ok"}]}]}`)
		got := richText(json.RawMessage(b.String()))
		if strings.Contains(got, "too-deep") || got != "shallow-ok" {
			t.Fatalf("mixed depth ADF got %q, want %q", got, "shallow-ok")
		}

		// Massive attrs skip-token array terminates fast.
		var attrs strings.Builder
		attrs.WriteString(`{"type":"doc","attrs":[`)
		for i := range 100000 {
			if i > 0 {
				attrs.WriteByte(',')
			}
			attrs.WriteByte('1')
		}
		attrs.WriteString(`],"content":[{"type":"text","text":"after"}]}`)
		start := time.Now()
		_ = richText(json.RawMessage(attrs.String()))
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("attrs skip bomb took %v", elapsed)
		}
	})
}

func TestAPITokenRedirectRedactionOriginAndURLBounds(t *testing.T) {
	t.Run("token with control chars or whitespace fails as errToken before dialing and updates status", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		for _, tok := range []string{"bad\r\nX-Inject: 1", "bad token", "bad\u202etok"} {
			c := newClient(srv.URL, tok)
			if err := c.do(t.Context(), http.MethodGet, "/project", nil, nil, nil); !errors.Is(err, errToken) {
				t.Errorf("token %q: got %v, want errToken", tok, err)
			}
			a := &app{client: c, receipts: newWriteStore("")}
			if st := a.status(); st["state"] != "not_signed_in" {
				t.Errorf("token %q: status=%v, want not_signed_in", tok, st["state"])
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("malformed token triggered %d HTTP requests", hits.Load())
		}
	})

	t.Run("transport errors redact Bearer, Basic, and proxy credentials in error and status", func(t *testing.T) {
		secretToken := "secret-jira-pat-77"
		proxyPass := "super-secret-proxy-pass-99"
		basicForm := base64.StdEncoding.EncodeToString([]byte(secretToken + ":"))
		c := newClient("https://jira.example.com/rest/api/3", secretToken)
		c.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("proxyconnect https://proxyuser:%s@proxy.internal:8080 failed with Bearer %s and Basic %s", proxyPass, secretToken, basicForm)
			}),
		}
		a := &app{client: c, receipts: newWriteStore("")}
		err := c.do(t.Context(), http.MethodGet, "/project", nil, nil, nil)
		if err == nil {
			t.Fatal("expected transport error")
		}
		a.record(err)
		statusErr, _ := a.status()["error"].(string)
		for _, leaked := range []string{secretToken, proxyPass, basicForm, "proxyuser"} {
			if strings.Contains(err.Error(), leaked) {
				t.Errorf("returned error leaked %q: %v", leaked, err)
			}
			if strings.Contains(statusErr, leaked) {
				t.Errorf("status error leaked %q: %v", leaked, statusErr)
			}
		}
	})

	t.Run("redirects are refused without forwarding credentials", func(t *testing.T) {
		var foreignHits atomic.Int32
		foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			foreignHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(foreign.Close)

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, foreign.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(origin.Close)

		c := newClient(origin.URL, testToken)
		if err := c.do(t.Context(), http.MethodGet, "/project", nil, nil, nil); !errors.Is(err, errRedirect) {
			t.Fatalf("redirect got %v, want errRedirect", err)
		}
		if foreignHits.Load() != 0 {
			t.Fatalf("redirect leaked request to foreign host (%d hits)", foreignHits.Load())
		}
	})

	t.Run("context cancellation is preserved via errors.Is", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := c.do(ctx, http.MethodGet, "/project", nil, nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("context.Canceled was lost: %v", err)
		}
	})

	t.Run("instanceURL rejects malformed, traversal, and link-local/unspecified addresses", func(t *testing.T) {
		bad := []string{
			"https://:443",
			"https://jira.example.com?",
			"https://jira.example.com#",
			"https://jira.example.com:",
			"https://jira.example.com:99999",
			"https://jira.example.com:0",
			"https://jira.example.com/jira/../other",
			"https://jira.example.com/jira/%2e%2e/other",
			"https://169.254.169.254",
			"https://0.0.0.0",
			"https://[::]",
			"https://[fe80::1]",
		}
		for _, raw := range bad {
			if got, err := instanceURL(raw); err == nil {
				t.Errorf("instanceURL(%q) accepted -> %q", raw, got)
			}
		}
	})

	t.Run("default HTTP client uses safe transport defaults", func(t *testing.T) {
		c := newClient("https://jira.example.com/rest/api/3", testToken)
		if c.http == nil || c.http.Timeout <= 0 || c.http.CheckRedirect == nil {
			t.Fatalf("client HTTP config not hardened: %+v", c.http)
		}
		if c.http.Transport != nil {
			if tr, ok := c.http.Transport.(*http.Transport); ok && tr.TLSHandshakeTimeout <= 0 {
				t.Fatalf("custom transport missing TLSHandshakeTimeout: %+v", tr)
			}
		}
	})
}

func TestStrictJSONDecoding(t *testing.T) {
	badInputs := []struct {
		name string
		raw  string
	}{
		{"trailing closing brace", `{"key":"ENG-1"}}`},
		{"trailing closing bracket", `{"key":"ENG-1"}]`},
		{"trailing object", `{"key":"ENG-1"} {"key":"ENG-2"}`},
		{"duplicate key", `{"key":"ENG-1","key":"ENG-2"}`},
		{"case-folded key", `{"KEY":"ENG-1"}`},
		{"case-folded shadowing", `{"KEY":"ENG-1","key":"ENG-2"}`},
		{"explicit null", `null`},
		{"whitespace-padded null", `  null  `},
		{"array instead of object", `[]`},
	}
	for _, tc := range badInputs {
		var out struct {
			Key string `json:"key"`
		}
		if err := decode(json.RawMessage(tc.raw), &out); err == nil {
			t.Errorf("decode accepted %s (%s): %+v", tc.name, tc.raw, out)
		}
	}

	a := newFakeJira(t).app()
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"name":"jira_assigned","NAME":"jira_issue","args":{"key":"ENG-123"}}`)); err == nil {
		t.Errorf("connector accepted case-folded duplicate key")
	}
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"NAME":"jira_assigned"}`)); err == nil {
		t.Errorf("connector accepted uppercased envelope key NAME")
	}
	// Additive hub call-context fields remain accepted.
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"jira","name":"jira_assigned","args":{},"track":"main","conversation_id":"conv-1"}`)); err != nil {
		t.Errorf("connector rejected additive hub fields: %v", err)
	}
}

func TestApprovalSpoofingAndFullContent(t *testing.T) {
	spoofCases := []struct {
		action string
		args   string
	}{
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"Benign\nProject ID: SAFE"}`},
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"BiDi\u202eSpoof"}`},
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"UnicodeLS\u2028Fake"}`},
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"ANSI\u001b[31m"}`},
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"Ok","description":"BiDi\u202ehidden"}`},
		{"jira_create", `{"project_id":"p1","issuetype_id":"task","summary":"Ok","assignee_id":"u1\u202e"}`},
		{"jira_comment", `{"key":"ENG-123","body":"BiDi\u202ehidden"}`},
		{"jira_comment", `{"key":"ENG-123","body":"NUL\u0000body"}`},
	}
	for _, tc := range spoofCases {
		if _, err := describeAction(tc.action, json.RawMessage(tc.args)); err == nil {
			t.Errorf("describeAction(%s, %s) accepted spoofable control/BiDi input", tc.action, tc.args)
		}
	}

	out, err := describeAction("jira_create", json.RawMessage(`{"project_id":"project-eng","issuetype_id":"task","summary":"Deploy fix","description":"Sensitive payload","assignee_id":"acct-99"}`))
	if err != nil {
		t.Fatalf("valid jira_create rejected: %v", err)
	}
	summary, _ := out["summary"].(string)
	if !strings.Contains(summary, "Sensitive payload") || !strings.Contains(summary, "acct-99") {
		t.Fatalf("describeAction omitted description or assignee_id from approval summary: %q", summary)
	}
}

func TestDeclarativeViewBoundsAndLinks(t *testing.T) {
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	t.Run("newline-only description passes wire.CheckView", func(t *testing.T) {
		var item issue
		item.Key = "ENG-1"
		item.Fields.Summary = "Summary"
		item.Fields.Description = json.RawMessage(`"\n\n"`)
		v := detailView(r, pageState{Mode: "detail", IssueKey: "ENG-1"}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with newline-only description failed CheckView: %v", err)
		}
	})

	t.Run("uppercase scheme, oversized, and BiDi URLs do not produce invalid LinkComponent", func(t *testing.T) {
		for _, badURL := range []string{
			"HTTPS://jira.example.com/browse/ENG-1",
			"https://jira.example.com/browse/" + strings.Repeat("a", 2050),
			"https://jira.example.com/browse/ENG-1\u202e",
			"javascript:alert(1)",
		} {
			var item issue
			item.Key = "ENG-1"
			item.URL = badURL
			item.Fields.Summary = "Summary"
			v := detailView(r, pageState{Mode: "detail", IssueKey: "ENG-1"}, item)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("detailView with URL %q failed CheckView: %v", clipText(badURL, 60), err)
			}
			for _, c := range v.Sections[0].Items {
				if c.Type == wire.ComponentLink {
					t.Fatalf("detailView emitted disallowed link URL %q", c.URL)
				}
			}
		}
	})

	t.Run("capComponents with non-positive limit does not panic", func(t *testing.T) {
		got := capComponents([]wire.Component{{Type: wire.ComponentText, Text: "hi"}}, 0)
		if len(got) != 0 {
			t.Fatalf("expected empty slice, got %d", len(got))
		}
	})

	t.Run("mode switches from exact near-16KB pagination state never overflow wire.StateMost", func(t *testing.T) {
		f := newFakeJira(t)
		a := f.app()
		bigHist := make([]string, 9)
		for i := range bigHist {
			bigHist[i] = fmt.Sprintf("%d-%s", i, strings.Repeat("x", 1803))
		}
		nearFull := pageState{Mode: "list", History: bigHist[:8], Token: bigHist[8]}
		encoded := ext.EncodeState(nearFull)
		if len(encoded) < wire.StateMost-100 || len(encoded) > wire.StateMost {
			t.Fatalf("expected near-full state within 100 bytes of StateMost (%d), got %d", wire.StateMost, len(encoded))
		}

		resCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "create", State: encoded,
		}})
		if err != nil {
			t.Fatalf("create action failed: %v", err)
		}
		if err := wire.CheckView(resCreate.View); err != nil {
			t.Fatalf("create view overflowed wire.StateMost: %v", err)
		}

		resDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "detail", State: encoded,
			Values: map[string]string{"id": "ENG-123"},
		}})
		if err != nil {
			t.Fatalf("detail action failed: %v", err)
		}
		if err := wire.CheckView(resDetail.View); err != nil {
			t.Fatalf("detail view overflowed wire.StateMost: %v", err)
		}
	})
}
