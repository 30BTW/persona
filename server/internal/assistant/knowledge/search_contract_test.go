package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSearchRPCFailureNeverEntersCache(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"reader": docGrant{}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "one", Title: "Quartz local"}); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "required")
	e.ExtraDirs = []string{folder}
	ctx := assistantwire.WithEntriesReader(t.Context(), "reader")
	params := json.RawMessage(`{"query":"Quartz","limit":20}`)
	for range 2 {
		out, ok, err := s.Request(ctx, assistantwire.MethodKBSearch, params)
		var failure *rpc.Error
		if !ok || out != nil || !errors.As(err, &failure) || !strings.Contains(string(failure.Data), `"retryable":true`) || s.extReads.hits.Load() != 0 {
			t.Fatalf("failed search out=%v err=%v", out, err)
		}
	}
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "note.md"), []byte("Quartz required"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, ok, err := s.Request(ctx, assistantwire.MethodKBSearch, params)
		if !ok || err != nil || len(out.(assistantwire.KBSearchResult).Hits) < 2 {
			t.Fatalf("retry out=%v err=%v", out, err)
		}
	}
	if s.extReads.hits.Load() != 1 {
		t.Fatalf("cache hits=%d", s.extReads.hits.Load())
	}
}

func TestSearchHTTPRequiredSourceFailure(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	e.ExtraDirs = []string{filepath.Join(t.TempDir(), "missing")}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "one", Title: "Quartz local"}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"Quartz", "missing"} {
		for _, suffix := range []string{"", "&results=1&tiered=1"} {
			rec := httptest.NewRecorder()
			serveHTTP(s, rec, httptest.NewRequest(http.MethodGet, "/api/v1/kb-search?q="+query+suffix, nil))
			body := rec.Body.String()
			if rec.Code != 503 || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, `"retryable":true`) {
				t.Fatalf("status=%d body=%s", rec.Code, body)
			}
			for _, key := range []string{`"hits"`, `"results"`, `"partial"`, "Quartz local"} {
				if strings.Contains(body, key) {
					t.Fatalf("leaked %s", body)
				}
			}
		}
	}
}

func TestRejectLegacyIncompleteFolderPage(t *testing.T) {
	f := newFakeHub()
	c := newKBService(t, f)
	withRemoteFolders(f, assistantwire.KBRemoteFolder{Name: "notes", Machine: "device", KnowledgeFolder: devicewire.KnowledgeFolder{Path: "~/notes"}})
	for _, page := range []devicewire.KnowledgeSearchResult{{Paths: []string{}, Truncated: true}, {Paths: []string{"a.md"}, Truncated: true}, {}} {
		f.HandleCalls(func(context.Context, string, string, any) (any, error) { return page, nil })
		out, err := c.FolderTool(t.Context(), FolderSearchTool, json.RawMessage(`{"query":"sample","source":"notes","limit":1}`))
		if err == nil || out != "" {
			t.Fatalf("legacy result leaked: %q %v", out, err)
		}
	}
}
