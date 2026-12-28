package knowledge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"pgregory.net/rapid"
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

func TestKBRecentQueryParseProperties(t *testing.T) {
	allKinds := []string{
		kb.KindProject, kb.KindTopic, kb.KindChat, kb.KindPerson,
		kb.KindDoc, kb.KindMeeting, kb.KindEvent, kb.KindRecording,
	}
	validMap := make(map[string]bool, len(allKinds))
	for _, k := range allKinds {
		validMap[k] = true
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		pad := func(s string) string {
			ws := rapid.SampledFrom([]string{"", " ", "\t", "  ", "\n "})
			return ws.Draw(rt, "lead") + s + ws.Draw(rt, "trail")
		}

		// 1. since parsing invariants: blank -> default window; valid RFC3339(Nano) -> exact instant; invalid -> error.
		switch rapid.IntRange(0, 2).Draw(rt, "sinceMode") {
		case 0:
			got, err := parseKBRecentSince(pad(""), now)
			if err != nil || !got.Equal(now.Add(-defaultKBRecentWindow)) {
				rt.Fatalf("blank since = (%v, %v), want (%v, nil)", got, err, now.Add(-defaultKBRecentWindow))
			}
		case 1:
			sec := rapid.Int64Range(0, 2_000_000_000).Draw(rt, "sec")
			nsec := rapid.Int64Range(0, 999_999_999).Draw(rt, "nsec")
			offsetMin := rapid.IntRange(-12*60, 14*60).Draw(rt, "offsetMin")
			loc := time.FixedZone("Z", offsetMin*60)
			want := time.Unix(sec, nsec).In(loc)
			layout := rapid.SampledFrom([]string{time.RFC3339, time.RFC3339Nano}).Draw(rt, "layout")
			raw := pad(want.Format(layout))
			got, err := parseKBRecentSince(raw, now)
			if err != nil {
				rt.Fatalf("valid since %q failed: %v", raw, err)
			}
			expected := want
			if layout == time.RFC3339 {
				expected = want.Truncate(time.Second)
			}
			if !got.Equal(expected) {
				rt.Fatalf("since %q = %v, want %v", raw, got, expected)
			}
		case 2:
			raw := rapid.String().Draw(rt, "badSince")
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				got, err := parseKBRecentSince(raw, now)
				if err != nil || !got.Equal(now.Add(-defaultKBRecentWindow)) {
					rt.Fatalf("empty since %q = (%v, %v)", raw, got, err)
				}
			} else if _, stdErr := time.Parse(time.RFC3339Nano, trimmed); stdErr != nil {
				if _, err := parseKBRecentSince(raw, now); err == nil {
					rt.Fatalf("invalid since %q unexpectedly succeeded", raw)
				}
			}
		}

		// 2. limit parsing invariants: blank -> default; negative -> error; [0..max] -> exact; >max -> clamped; non-int -> error.
		switch rapid.IntRange(0, 2).Draw(rt, "limitMode") {
		case 0:
			got, err := parseKBRecentLimit(pad(""))
			if err != nil || got != defaultKBRecentLimit {
				rt.Fatalf("blank limit = (%d, %v), want (%d, nil)", got, err, defaultKBRecentLimit)
			}
		case 1:
			n := rapid.IntRange(-500, maxKBRecentLimit+500).Draw(rt, "limitVal")
			raw := pad(strconv.Itoa(n))
			got, err := parseKBRecentLimit(raw)
			if n < 0 {
				if err == nil {
					rt.Fatalf("negative limit %q unexpectedly succeeded with %d", raw, got)
				}
			} else {
				want := min(n, maxKBRecentLimit)
				if err != nil || got != want {
					rt.Fatalf("limit %q = (%d, %v), want (%d, nil)", raw, got, err, want)
				}
			}
		case 2:
			bad := rapid.SampledFrom([]string{"abc", "12.5", "1e3", "10ms", "NaN", "--1"}).Draw(rt, "badLimit")
			if got, err := parseKBRecentLimit(pad(bad)); err == nil {
				rt.Fatalf("non-numeric limit %q unexpectedly succeeded with %d", bad, got)
			}
		}

		// 3. kinds parsing invariants: empty/commas -> default; valid CSV -> deduped first-seen order; unknown kind -> error.
		switch rapid.IntRange(0, 2).Draw(rt, "kindsMode") {
		case 0:
			commas := strings.Repeat(",", rapid.IntRange(0, 5).Draw(rt, "commas"))
			got, err := parseKBRecentKinds(pad(commas), validMap)
			if err != nil || !slices.Equal(got, defaultKBRecentKinds) {
				rt.Fatalf("empty kinds %q = (%v, %v), want default", commas, got, err)
			}
		case 1:
			partCount := rapid.IntRange(1, 12).Draw(rt, "partCount")
			parts := make([]string, partCount)
			var want []string
			seen := map[string]bool{}
			for i := range partCount {
				if rapid.Bool().Draw(rt, "emptyPart") {
					parts[i] = pad("")
					continue
				}
				k := rapid.SampledFrom(allKinds).Draw(rt, "kind")
				parts[i] = pad(k)
				if !seen[k] {
					seen[k] = true
					want = append(want, k)
				}
			}
			raw := strings.Join(parts, ",")
			got, err := parseKBRecentKinds(raw, validMap)
			if err != nil {
				rt.Fatalf("valid kinds %q failed: %v", raw, err)
			}
			if len(want) == 0 {
				want = defaultKBRecentKinds
			}
			if !slices.Equal(got, want) {
				rt.Fatalf("kinds %q = %v, want %v", raw, got, want)
			}
		case 2:
			unknown := rapid.SampledFrom([]string{"unknown", "notes", "DOCS", "project", "x/y"}).Draw(rt, "unknownKind")
			prefix := rapid.SampledFrom([]string{"", "docs,", "projects, ,"}).Draw(rt, "prefix")
			suffix := rapid.SampledFrom([]string{"", ",chats", ", ,"}).Draw(rt, "suffix")
			raw := prefix + pad(unknown) + suffix
			if got, err := parseKBRecentKinds(raw, validMap); err == nil {
				rt.Fatalf("unknown kind CSV %q unexpectedly succeeded with %v", raw, got)
			}
		}
	})
}

func TestKBRecentQueryParseRegressions(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	valid := map[string]bool{
		kb.KindProject: true, kb.KindDoc: true, kb.KindRecording: true,
	}

	if got, err := parseKBRecentSince(" 2026-12-28T18:20:30+08:00 ", now); err != nil || !got.Equal(time.Date(2026, 12, 28, 10, 20, 30, 0, time.UTC)) {
		t.Fatalf("offset since = (%v, %v)", got, err)
	}
	if _, err := parseKBRecentSince("2026-12-28", now); err == nil {
		t.Fatal("date-only since must be rejected")
	}
	for _, tc := range []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{"", defaultKBRecentLimit, false},
		{"  ", defaultKBRecentLimit, false},
		{"0", 0, false},
		{"100", 100, false},
		{" 9999 ", maxKBRecentLimit, false},
		{"-1", 0, true},
		{"12x", 0, true},
	} {
		got, err := parseKBRecentLimit(tc.raw)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Fatalf("parseKBRecentLimit(%q) = (%d, %v), want (%d, err=%v)", tc.raw, got, err, tc.want, tc.wantErr)
		}
	}
	if got, err := parseKBRecentKinds(" , docs , docs , projects , ", valid); err != nil || !slices.Equal(got, []string{kb.KindDoc, kb.KindProject}) {
		t.Fatalf("deduped kinds = (%v, %v)", got, err)
	}
	if _, err := parseKBRecentKinds("docs,DOCS", valid); err == nil {
		t.Fatal("case-mismatched kind DOCS must be rejected")
	}
}
