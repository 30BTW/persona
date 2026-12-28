package knowledge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestKBRecentOrderingLimitWindowAndKinds(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-24 * time.Hour)

	writeProjectMeta := func(slug, name string, updated time.Time) {
		t.Helper()
		metaPath := e.Store.Path(kb.KindProject, slug, "meta.json")
		if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(&kb.Project{
			Slug: slug, Name: name, Status: "active", Updated: updated,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProjectMeta("p-new", "Project New", now.Add(-10*time.Minute))
	writeProjectMeta("p-old", "Project Old", now.Add(-48*time.Hour))
	if err := e.Store.PutChat(&kb.Chat{
		ID: "lark-c1", Source: "lark", SourceID: "c1", Kind: "group", Name: "Release Chat",
		Created: now.Add(-2 * time.Hour), LastAt: now.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{
		Kind: kb.KindDoc, ID: "d1", Title: "Launch Runbook",
		At: now.Add(-20 * time.Minute), Seen: now.Add(-20 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{
		Kind: kb.KindMeeting, ID: "m1", Title: "Sync",
		At: now.Add(-30 * time.Minute), Seen: now.Add(-30 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	recID := "11111111-1111-4111-8111-111111111111"
	recMeta := &kb.Recording{
		ID: recordingwire.ID(recID), Name: "Standup Recording", Kind: kb.RecordingMeeting,
		StartedAt: now.Add(-2 * time.Minute), Updated: now.Add(-1 * time.Minute), Complete: true,
	}
	recPath := e.Store.Path(kb.KindRecording, recID, "meta.json")
	if err := os.MkdirAll(filepath.Dir(recPath), 0o700); err != nil {
		t.Fatal(err)
	}
	rawRec, err := json.Marshal(recMeta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, rawRec, 0o600); err != nil {
		t.Fatal(err)
	}

	get := func(path string) (int, assistantwire.KBRecentResponse) {
		t.Helper()
		rec := httptest.NewRecorder()
		serveHTTP(s, rec, httptest.NewRequest(http.MethodGet, path, nil))
		var out assistantwire.KBRecentResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Default kinds match LIST_KINDS (excludes recordings) and honor limit while keeping full count.
	code, out := get("/api/v1/kb/recent?since=" + since.Format(time.RFC3339) + "&limit=2")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if out.Count != 4 {
		t.Fatalf("count = %d, want 4 (got %+v)", out.Count, out.Items)
	}
	if len(out.Items) != 2 {
		t.Fatalf("items len = %d, want 2 (%+v)", len(out.Items), out.Items)
	}
	if out.Items[0].Kind != assistantwire.KBEntityKind(kb.KindChat) || out.Items[0].ID != "lark-c1" || out.Items[0].Name != "Release Chat" {
		t.Fatalf("items[0] = %+v", out.Items[0])
	}
	if out.Items[1].Kind != assistantwire.KBEntityKind(kb.KindProject) || out.Items[1].ID != "p-new" || out.Items[1].Name != "Project New" {
		t.Fatalf("items[1] = %+v", out.Items[1])
	}

	// Explicit kinds including recordings returns recording first, deduplicating repeated kinds.
	code, recOut := get("/api/v1/kb/recent?since=" + since.Format(time.RFC3339) + "&limit=3&kinds=recordings,recordings,projects")
	if code != http.StatusOK || recOut.Count != 2 || len(recOut.Items) != 2 || recOut.Items[0].Kind != assistantwire.KBEntityKind(kb.KindRecording) || recOut.Items[0].ID != assistantwire.KBEntityID(recID) {
		t.Fatalf("explicit recordings = %d %+v", code, recOut)
	}

	// limit=0 returns accurate count and non-nil empty items slice.
	code, zeroOut := get("/api/v1/kb/recent?since=" + since.Format(time.RFC3339) + "&limit=0")
	if code != http.StatusOK || zeroOut.Count != 4 || zeroOut.Items == nil || len(zeroOut.Items) != 0 {
		t.Fatalf("limit=0 = %d %+v", code, zeroOut)
	}

	// Invalid query parameters return 400.
	for _, bad := range []string{
		"/api/v1/kb/recent?since=not-a-time",
		"/api/v1/kb/recent?limit=-1",
		"/api/v1/kb/recent?limit=abc",
		"/api/v1/kb/recent?kinds=projects,bogus",
	} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400", bad, code)
		}
	}
}

func TestKBRecentExtensionGrantFilteringAndDisabledKB(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{
		"plain-ext": docGrant{},
	}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	now := time.Now().UTC().Truncate(time.Second)

	if err := e.Store.PutProject(&kb.Project{
		Slug: "public-proj", Name: "Public", Status: "active", Updated: now.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{
		Slug: "secret-proj", Name: "Secret", Status: "active", Updated: now.Add(-1 * time.Minute),
		Tagging: kb.Tagging{SensitiveCategories: []string{"health"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Extension without sensitive grant must not see or count sensitive entries.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/recent?limit=10", nil)
	req.Header.Set(assistantwire.RoleHeader, roleExtension)
	req.Header.Set(assistantwire.ExtensionHeader, "plain-ext")
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ext status = %d %s", rec.Code, rec.Body.String())
	}
	var out assistantwire.KBRecentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || len(out.Items) != 1 || out.Items[0].ID != "public-proj" {
		t.Fatalf("ext should only see public-proj, got %+v", out)
	}

	// Disabled KB returns 503.
	off := newComponent(t, newFakeHub(), nil, Options{})
	recOff := httptest.NewRecorder()
	serveHTTP(off, recOff, httptest.NewRequest(http.MethodGet, "/api/v1/kb/recent", nil))
	if recOff.Code != http.StatusServiceUnavailable || !strings.Contains(recOff.Body.String(), assistantwire.CodeKBDisabled) {
		t.Fatalf("disabled KB status = %d %s, want 503", recOff.Code, recOff.Body.String())
	}
}
