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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func mustInit(t *testing.T, a *app, rawURL, token string, hub *ext.Hub) {
	t.Helper()
	cfg, _ := json.Marshal(map[string]string{"instance_url": rawURL})
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"access_token": token},
	}}
	if _, err := a.init(t.Context(), in, hub); err != nil {
		t.Fatalf("init: %v", err)
	}
}

func waitSignal(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

func TestInitNilSafetyTypedHubReinitAndGeneration(t *testing.T) {
	t.Run("typed-nil hub does not panic on write invalidation", func(t *testing.T) {
		f := newFakeYouTrack(t)
		a := newApp()
		var nilHub *ext.Hub
		mustInit(t, a, f.srv.URL, testToken, nilHub)
		_, err := a.doAction(t.Context(), "nil-hub-1", "youtrack_create_issue",
			[]byte(`{"project_id":"0-7","summary":"Hub safe"}`))
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("empty re-init clears token receipts and stale error", func(t *testing.T) {
		f := newFakeYouTrack(t)
		a := newApp()
		mustInit(t, a, f.srv.URL, testToken, nil)
		c, _, _, gen := a.snapshot()
		if c.token == "" || !c.configured() {
			t.Fatal("expected configured client")
		}
		a.record(gen, errRateLimited)

		in := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{}`)}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		c2, _, receipts, _ := a.snapshot()
		if c2.token != "" || c2.base != "" || c2.configured() {
			t.Fatalf("credentials survived re-init: %+v", c2)
		}
		if receipts == nil || receipts.path != "" {
			t.Fatalf("receipts were not reset to in-memory store: %+v", receipts)
		}
		if st := a.status(); st["state"] != "not_configured" {
			t.Fatalf("state=%v status=%v", st["state"], st)
		} else if _, ok := st["error"]; ok {
			t.Fatalf("stale error survived re-init: %v", st["error"])
		}
	})

	t.Run("old generation error does not poison status after valid re-init", func(t *testing.T) {
		f := newFakeYouTrack(t)
		a := newApp()
		mustInit(t, a, f.srv.URL, testToken, nil)
		_, _, _, gen := a.snapshot()
		a.record(gen, errToken)
		mustInit(t, a, f.srv.URL, testToken, nil)
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("state=%v error=%v", st["state"], st["error"])
		}
	})
}

func TestConcurrentInitAndOperationsAreRaceFree(t *testing.T) {
	f := newFakeYouTrack(t)
	a := newApp()
	mustInit(t, a, f.srv.URL, testToken, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				if _, err := a.callTool(t.Context(), "youtrack_issues", json.RawMessage(`{}`)); err != nil {
					t.Errorf("callTool: %v", err)
					return
				}
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  cfg,
					Secrets: map[string]string{"access_token": testToken},
				}}
				if _, err := a.init(context.Background(), in, nil); err != nil {
					t.Errorf("reinit: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestTokenValidationTrimmingAndBiDi(t *testing.T) {
	cases := map[string]bool{
		"  token-123  ": true,
		"token-123":     true,
		"":              true,
		"\t\n":          true,
		"a b":           false,
		"a\nb":          false,
		"a\x00b":        false,
		"a\x7fb":        false,
		"a\u202eb":      false,
		"a\u200eb":      false,
	}
	for raw, wantOK := range cases {
		got, err := parseToken(raw)
		if wantOK {
			if err != nil {
				t.Fatalf("%q unexpectedly rejected: %v", raw, err)
			}
			if strings.TrimSpace(raw) == "" {
				if got != "" {
					t.Fatalf("whitespace token %q parsed as %q", raw, got)
				}
			} else if got != strings.TrimSpace(raw) {
				t.Fatalf("%q trimmed to %q", raw, got)
			}
		} else if err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}
	if _, err := parseToken(string([]byte{0xff})); err == nil {
		t.Fatal("invalid UTF-8 token accepted")
	}
}

func TestInstanceURLCleanBoundaries(t *testing.T) {
	accept := []string{
		"https://example.youtrack.cloud",
		"https://youtrack.example.com/sub",
		"http://127.0.0.1:8080/",
		"http://localhost:8080",
		"http://[::1]:8080",
	}
	for _, raw := range accept {
		if _, err := instanceURL(raw); err != nil {
			t.Fatalf("expected accept %q: %v", raw, err)
		}
	}
	reject := []string{
		"http://example.youtrack.cloud",
		"https://me@example.com",
		"https://example.com?x=1",
		"https://example.com#frag",
		`https://example.com\path`,
		"https://example.com/../etc",
		"https://example.com/a%2fb",
		"https://example.com/a%2eb",
		"https://169.254.169.254/latest",
		"https://0.0.0.0/",
		"https://example.com/a\u202eb",
		"https://example.com/a b",
		"not-a-url",
	}
	for _, raw := range reject {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("expected reject %q", raw)
		}
	}
}

func TestResourceIDTraversalRejectedBeforeNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, testToken)
	for _, id := range []string{"..", ".", "a/b", `a\b`, "a?b", "a#b", "a%2fb", "a b", " a", "a\x00", "a\u202e", strings.Repeat("x", 101)} {
		if err := validResourceID(id); err == nil {
			t.Fatalf("accepted traversal id %q", id)
		}
		if _, err := c.issue(t.Context(), id); err == nil {
			t.Fatalf("network call attempted for %q", id)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("validation leaked %d requests", hits.Load())
	}
}

func TestClientRedirectsBodyAndObjectShapes(t *testing.T) {
	t.Run("redirects are not followed and header is not forwarded", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Errorf("credential reached redirect target")
			}
			_ = json.NewEncoder(w).Encode([]issue{})
		}))
		t.Cleanup(target.Close)
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/api/issues", http.StatusFound)
		}))
		t.Cleanup(origin.Close)
		c := newClient(origin.URL, testToken)
		_, err := c.issues(t.Context(), 0)
		if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
			t.Fatalf("expected non-followed redirect status, got %v", err)
		}
		if targetHits.Load() != 0 {
			t.Fatal("redirect target was contacted")
		}
	})

	t.Run("oversized body rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bytesRepeat(4<<20 + 10))
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		_, err := c.issue(t.Context(), "2-1")
		if err == nil || !strings.Contains(err.Error(), "oversized") {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("object endpoint rejects empty and null but list accepts null", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/issues/2-1":
				_, _ = w.Write([]byte("null"))
			case "/api/issues":
				_, _ = w.Write([]byte("null"))
			}
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		if _, err := c.issue(t.Context(), "2-1"); err == nil {
			t.Fatal("object endpoint accepted null")
		}
		if items, err := c.issues(t.Context(), 0); err != nil || len(items) != 0 {
			t.Fatalf("list null should be empty, got %v %v", items, err)
		}
	})
}

func bytesRepeat(n int) []byte {
	return []byte(strings.Repeat("a", n))
}

func TestTransportErrorRedactionByteOffsetSafe(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:env-proxy-pw@proxy.example:8080")
	token := "my/secret+token"
	raw := "\u023a\u023a\u023a \u0130 proxyconnect tcp: http://alice:p@ss-secret@proxy.example:8080 " +
		"X-API-Key: k-secret-value Bearer b-tok Basic dXNlcjpw " +
		"Authorization: Bearer " + token + " " + token + " " +
		"escaped=" + urlQueryEscape(token) + " proxypw=env-proxy-pw"
	err := sanitizeTransportError(t.Context(), errors.New(raw), token)
	out := err.Error()
	for _, leak := range []string{token, urlQueryEscape(token), "env-proxy-pw", "p@ss-secret", "b-tok", "dXNlcjpw", "k-secret-value", "alice"} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked in %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %q", out)
	}
}

func urlQueryEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "/", "%2F"), "+", "%2B")
}

func TestStrictJSONDuplicatesFoldAndForwardCompat(t *testing.T) {
	valid := `{"project_id":"0-7","summary":"Keep","description":"d"}`
	if err := decode(json.RawMessage(valid), &createArgs{}); err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
	bad := []string{
		`{"project_id":"0-7","summary":"a","summary":"b"}`,
		`{"Summary":"a","summary":"b"}`,
		`{"\u023asummary":"a","\u2c65summary":"b"}`,
		`{"project_id":"0-7","summary":"a"} {}`,
		`[]`,
		`"object"`,
		`{"project_id":"0-7","summary":"a","issue_id":"x"}`,
	}
	for _, raw := range bad {
		if err := decode(json.RawMessage(raw), &createArgs{}); err == nil {
			t.Fatalf("accepted invalid args %s", raw)
		}
	}
	// Envelope keeps unknown fields forward-compatible but rejects folded duplicates.
	if err := checkStrictJSONObject([]byte(`{"name":"x","unknown":[1,2]}`), maxConnectorParamBytes, true, false); err != nil {
		t.Fatalf("unknown envelope field rejected: %v", err)
	}
	if err := checkStrictJSONObject([]byte(`{"request_id":"a","Request_ID":"b"}`), maxConnectorParamBytes, true, false); err == nil {
		t.Fatal("folded duplicate envelope key accepted")
	}
}

func TestReceiptIDsAreCaseSensitiveMapKeys(t *testing.T) {
	s := newWriteStore("")
	var calls atomic.Int32
	fn := func() (string, error) { calls.Add(1); return "ok", nil }
	for _, id := range []string{"ID-1", "id-1"} {
		if _, _, err := s.commitCtx(context.Background(), id, "act:"+id, id, fn); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("distinct case ids collided, calls=%d", calls.Load())
	}
}

func TestApprovalSummaryCannotSpoofLinesOrBiDi(t *testing.T) {
	if got := sanitizeInline("x\u202ey\u200ez"); strings.ContainsAny(got, "\u202e\u200e") {
		t.Fatalf("sanitizeInline kept BiDi: %q", got)
	}
	args := []byte(`{"project_id":"0-7","summary":"Real summary","description":"line one\nSummary: fake new instruction"}`)
	out, err := describeAction("youtrack_create_issue", args)
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := out["summary"].(string)
	if strings.ContainsRune(summary, 0x202E) {
		t.Fatal("BiDi control leaked into approval summary")
	}
	// Only the two structural newlines remain; injected description newlines are flattened.
	if n := strings.Count(summary, "\n"); n != 2 {
		t.Fatalf("approval summary has %d newlines: %q", n, summary)
	}
	if !strings.Contains(summary, "line one Summary: fake new instruction") {
		t.Fatalf("description not flattened safely: %q", summary)
	}
}

func TestProjectsPaginateArchivedPageAndDiscloseCap(t *testing.T) {
	t.Run("active project after full archived page", func(t *testing.T) {
		var skips []int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
			skips = append(skips, skip)
			w.Header().Set("Content-Type", "application/json")
			if skip == 0 {
				ps := make([]project, 100)
				for i := range ps {
					ps[i] = project{ID: fmt.Sprintf("old-%d", i), Name: "Archived", Archived: true}
				}
				_ = json.NewEncoder(w).Encode(ps)
				return
			}
			_ = json.NewEncoder(w).Encode([]project{{ID: "0-7", Name: "Reading", ShortName: "READ"}})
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
		if len(v.Sections[0].Items) != 1 || v.Sections[0].Items[0].Title != "Reading" {
			t.Fatalf("archived page hid active project: %+v", v.Sections[0].Items)
		}
		if len(skips) < 2 || skips[1] != 100 {
			t.Fatalf("did not page past archived batch: %v", skips)
		}
	})

	t.Run("cap disclosure records real shown count", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			ps := make([]project, 260)
			for i := range ps {
				ps[i] = project{ID: fmt.Sprintf("p-%d", i), Name: fmt.Sprintf("Project %d", i), ShortName: "P"}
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
		if len(v.Sections[0].Items) != maxViewRecords {
			t.Fatalf("rows=%d", len(v.Sections[0].Items))
		}
		var disclosed string
		for _, sec := range v.Sections[1:] {
			for _, it := range sec.Items {
				if it.Type == wire.ComponentEmpty {
					disclosed = it.Title
				}
			}
		}
		if !strings.Contains(disclosed, "250") {
			t.Fatalf("missing cap disclosure with shown count: %q", disclosed)
		}
	})
}

func TestHostileRemoteTextPassesViewCheck(t *testing.T) {
	item := sampleIssue()
	item.Summary = "Evil\u202esummary\nLine2"
	item.Project.Name = "P\u202ep"
	item.Description = "desc\u202e\n\nfake\n" + strings.Repeat("x", 20000)
	comments := []comment{{Text: "c\u202e\nfake line", Author: &user{Name: "A\u202eB"}}}
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{IssueID: "2-42"}, item, comments)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			if strings.ContainsRune(it.Text, 0x202E) {
				t.Fatalf("BiDi survived into view component: %q", it.Text)
			}
		}
	}
}

func TestReceiptKeyHashingAndRestartAtFullCapacity(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	bigDesc := strings.Repeat("字", maxDescriptionChars)
	var calls atomic.Int32
	for i := range 30 {
		id := fmt.Sprintf("big-%02d", i)
		in := createArgs{ProjectID: "0-7", Summary: "s", Description: bigDesc}
		raw, _ := json.Marshal(in)
		key := "youtrack_create_issue:" + string(raw)
		if _, _, err := s.commitCtx(t.Context(), id, key, key, func() (string, error) {
			calls.Add(1)
			return "Created issue", nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= maxReceiptFile {
		t.Fatalf("receipt file size %d exceeds bound", info.Size())
	}
	data, _ := os.ReadFile(s.path)
	if strings.Contains(string(data), bigDesc) {
		t.Fatal("full description persisted in receipt file")
	}
	reopened, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("restart rejected bounded receipts: %v", err)
	}
	if len(reopened.entries) != 30 {
		t.Fatalf("entries=%d", len(reopened.entries))
	}
	// Replay one without re-running the write.
	key := "youtrack_create_issue:" + func() string {
		raw, _ := json.Marshal(createArgs{ProjectID: "0-7", Summary: "s", Description: bigDesc})
		return string(raw)
	}()
	replayRan := atomic.Int32{}
	text, replayed, err := reopened.commitCtx(t.Context(), "big-00", key, key, func() (string, error) {
		replayRan.Add(1)
		return "", nil
	})
	if err != nil || !replayed || text != "Created issue" || replayRan.Load() != 0 {
		t.Fatalf("replay: %q %v %v ran=%d", text, replayed, err, replayRan.Load())
	}
}

func TestDoneWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	var writes, calls atomic.Int32
	s.writeFn = func(path string, data []byte) error {
		n := writes.Add(1)
		if n >= 2 {
			return errors.New("synthetic disk failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err := s.commitCtx(t.Context(), "rollback-1", "act:{}", "act:{}", func() (string, error) {
		calls.Add(1)
		return "done text", nil
	})
	if err == nil {
		t.Fatal("expected final write error")
	}
	if got := s.entries["rollback-1"].Status; got != "pending" {
		t.Fatalf("memory status=%s, want pending", got)
	}
	// Retry sees the durable pending state and does not re-run the remote write.
	_, _, err = s.commitCtx(t.Context(), "rollback-1", "act:{}", "act:{}", func() (string, error) {
		calls.Add(1)
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("pending retry err=%v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("fn calls=%d", calls.Load())
	}
}

func TestOpenStoreRejectsUnsafeFilesAndDuplicates(t *testing.T) {
	t.Run("symlink receipt file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("symlink accepted")
		}
	})

	t.Run("oversized regular file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), bytesRepeat(maxReceiptFile+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("oversized file accepted")
		}
	})

	t.Run("duplicate nested keys rejected but top-level ids case sensitive", func(t *testing.T) {
		dir := t.TempDir()
		good := `{"AbC":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"},"abc":{"key":"k2","status":"done","started_at":"2026-01-01T00:00:00Z"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("case-sensitive distinct ids rejected: %v", err)
		}
		bad := `{"id":{"key":"k","status":"done","key":"k2"}}`
		dir2 := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir2, "write-receipts.json"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir2); err == nil {
			t.Fatal("duplicate nested key accepted")
		}
	})
}

func TestLegacyPlaintextReceiptReplaysAndMismatches(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := "youtrack_create_issue:" + `{"project_id":"0-7","summary":"Legacy"}`
	raw, _ := json.Marshal(map[string]writeReceipt{
		"legacy-1": {Key: key, Status: "done", StartedAt: time.Now(), Text: "legacy result"},
	})
	if err := os.WriteFile(store.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacyRan := atomic.Int32{}
	text, replayed, err := reopened.commitCtx(context.Background(), "legacy-1", key, key, func() (string, error) {
		legacyRan.Add(1)
		return "", nil
	})
	if err != nil || !replayed || text != "legacy result" || legacyRan.Load() != 0 {
		t.Fatalf("legacy replay: %q %v %v ran=%d", text, replayed, err, legacyRan.Load())
	}
	if _, _, err := reopened.commitCtx(context.Background(), "legacy-1", key+"different", key+"different", func() (string, error) {
		return "", nil
	}); err == nil || !strings.Contains(err.Error(), "different") {
		t.Fatalf("mismatch err=%v", err)
	}
}

func TestDraftIDLengthDoesNotOverflowRequestID(t *testing.T) {
	if err := validDraftID(strings.Repeat("a", maxDraftIDLen)); err != nil {
		t.Fatalf("boundary %d rejected: %v", maxDraftIDLen, err)
	}
	if err := validDraftID(strings.Repeat("a", maxDraftIDLen+1)); err == nil {
		t.Fatal("overlong draft accepted")
	}
	if err := validRequestID("ui-create:" + strings.Repeat("a", maxDraftIDLen)); err != nil {
		t.Fatalf("exact ui-create id rejected: %v", err)
	}
	if err := validRequestID("ui-create:" + strings.Repeat("a", maxDraftIDLen+1)); err == nil {
		t.Fatal("overlong ui-create request id accepted")
	}
}

func TestDoneReplaySkipsProjectLookupAndDraftFlow(t *testing.T) {
	var projectHits atomic.Int32
	var createHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/admin/projects/0-7":
			projectHits.Add(1)
			_ = json.NewEncoder(w).Encode(project{ID: "0-7", Name: "Reading"})
		case r.URL.Path == "/api/admin/projects/0-7/issues":
			createHits.Add(1)
			_ = json.NewEncoder(w).Encode(sampleIssue())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	args := []byte(`{"project_id":"0-7","summary":"Once"}`)
	if _, err := a.doAction(t.Context(), "replay-1", "youtrack_create_issue", args); err != nil {
		t.Fatal(err)
	}
	before := projectHits.Load()
	if _, err := a.doAction(t.Context(), "replay-1", "youtrack_create_issue", args); err != nil {
		t.Fatal(err)
	}
	if projectHits.Load() != before {
		t.Fatal("done replay performed a project lookup")
	}
	if createHits.Load() != 1 {
		t.Fatalf("creates=%d", createHits.Load())
	}
}

func TestSingleflightDistinctIDsConcurrentAndSameIDShared(t *testing.T) {
	s := newWriteStore("")
	var running atomic.Int32
	releaseA := make(chan struct{})
	startedA := make(chan struct{})
	fnA := func() (string, error) {
		running.Add(1)
		close(startedA)
		<-releaseA
		return "A", nil
	}
	errA := make(chan error, 1)
	go func() {
		_, _, e := s.commitCtx(context.Background(), "id-a", "act:A", "act:A", fnA)
		errA <- e
	}()
	waitSignal(t, startedA, "leader A never started")

	// Distinct id B must run without waiting for A.
	startedB := make(chan struct{})
	errB := make(chan error, 1)
	go func() {
		_, _, e := s.commitCtx(context.Background(), "id-b", "act:B", "act:B", func() (string, error) {
			close(startedB)
			return "B", nil
		})
		errB <- e
	}()
	waitSignal(t, startedB, "distinct id B blocked behind A")
	select {
	case e := <-errB:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("distinct id B did not finish concurrently")
	}

	// Same id A overlaps and shares the leader result.
	waiterRan := atomic.Int32{}
	waiterDone := make(chan string, 1)
	go func() {
		text, replayed, e := s.commitCtx(context.Background(), "id-a", "act:A", "act:A", func() (string, error) {
			waiterRan.Add(1)
			return "", nil
		})
		if e != nil {
			waiterDone <- "ERR:" + e.Error()
			return
		}
		if !replayed {
			waiterDone <- "not-replayed"
			return
		}
		waiterDone <- text
	}()
	close(releaseA)
	select {
	case e := <-errA:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader A did not finish")
	}
	select {
	case got := <-waiterDone:
		if got != "A" {
			t.Fatalf("waiter got %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("same-id waiter did not share result")
	}
	if waiterRan.Load() != 0 {
		t.Fatalf("waiter ran the write function %d times", waiterRan.Load())
	}
	if running.Load() != 1 {
		t.Fatalf("fn ran %d times for id-a", running.Load())
	}
}

func TestSingleflightPanicIsRecovered(t *testing.T) {
	s := newWriteStore("")
	_, _, err := s.commitCtx(context.Background(), "panic-1", "act:P", "act:P", func() (string, error) {
		panic("boom")
	})
	if err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("panic err=%v", err)
	}
	// Pending outcome is durable; retry does not rerun the panicked write.
	panicRetryRan := atomic.Int32{}
	_, _, err = s.commitCtx(context.Background(), "panic-1", "act:P", "act:P", func() (string, error) {
		panicRetryRan.Add(1)
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("panic retry err=%v", err)
	}
	if panicRetryRan.Load() != 0 {
		t.Fatal("retry ran fn after panic")
	}
}

func TestLeaderContextCancelWakesImmediatelyAndResultIsReused(t *testing.T) {
	s := newWriteStore("")
	started := make(chan struct{})
	finished := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, _, e := s.commitCtx(ctx, "ctx-1", "act:C", "act:C", func() (string, error) {
			close(started)
			<-release // ignores ctx
			close(finished)
			return "C", nil
		})
		errCh <- e
	}()
	waitSignal(t, started, "leader did not start")
	cancel()
	select {
	case e := <-errCh:
		if !errors.Is(e, context.Canceled) {
			t.Fatalf("want canceled, got %v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not wake on ctx cancel while fn ignores ctx")
	}
	close(release)
	waitSignal(t, finished, "worker did not finish")

	reuseRan := atomic.Int32{}
	text, replayed, err := s.commitCtx(context.Background(), "ctx-1", "act:C", "act:C", func() (string, error) {
		reuseRan.Add(1)
		return "", nil
	})
	if err != nil || !replayed || text != "C" || reuseRan.Load() != 0 {
		t.Fatalf("reuse: %q %v %v ran=%d", text, replayed, err, reuseRan.Load())
	}
}
