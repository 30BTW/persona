package sessioncache

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
)

var legacyETagRE = regexp.MustCompile(`^W/"s1-[0-9a-f]{32}"$`)

func gunzipTestBody(t *testing.T, raw []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip read: %v", err)
	}
	return out
}

func serveLegacy(c *LegacyListCache, scope LegacyListScope, machines []LegacyMachineInput, wantGzip bool, inm ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	for _, v := range inm {
		req.Header.Add("If-None-Match", v)
	}
	rec := httptest.NewRecorder()
	c.Serve(rec, req, scope, machines, wantGzip)
	return rec
}

func TestLegacyListCacheETagAnd304(t *testing.T) {
	var c LegacyListCache
	scope := NewLegacyListScope("", "", "", "", i18n.En, "full", false, false)
	rows := []proto.Session{
		{MachineID: "m1", SessionID: "s1", Title: "Alpha", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: time.Unix(1700000000, 0).UTC()},
	}
	machines := []LegacyMachineInput{NewLegacyMachineInput("m1", "assistant", rows, nil, Told{})}

	first := serveLegacy(&c, scope, machines, false)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", first.Code)
	}
	tag := first.Header().Get("ETag")
	if !legacyETagRE.MatchString(tag) {
		t.Fatalf("ETag = %q, want W/\"s1-<32 hex>\"", tag)
	}
	if ct := first.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}

	c.mu.Lock()
	cached := c.kept[scope]
	c.mu.Unlock()
	if cached == nil {
		t.Fatal("expected cached entry after first GET")
	}

	// Repeat with matching weak, strong, multi-value, and wildcard If-None-Match -> 304 empty body.
	strong := strings.TrimPrefix(tag, "W/")
	for _, inm := range []string{tag, strong, `"other", ` + tag, "*"} {
		rec := serveLegacy(&c, scope, machines, false, inm)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match %q: status = %d, want 304", inm, rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q: body len = %d, want 0", inm, rec.Body.Len())
		}
		if rec.Header().Get("ETag") != tag {
			t.Fatalf("If-None-Match %q: ETag = %q, want %q", inm, rec.Header().Get("ETag"), tag)
		}
	}

	// Verify cached pointer stayed identical (served directly from cache without re-encoding).
	c.mu.Lock()
	still := c.kept[scope]
	c.mu.Unlock()
	if still != cached {
		t.Fatal("expected cache hit to reuse existing entry without re-encoding")
	}

	// Mismatched If-None-Match returns 200 with full cached payload and current ETag.
	miss := serveLegacy(&c, scope, machines, false, `W/"s1-00000000000000000000000000000000"`)
	if miss.Code != http.StatusOK || miss.Header().Get("ETag") != tag || !bytes.Equal(miss.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("mismatched If-None-Match: code=%d etag=%q body=%q", miss.Code, miss.Header().Get("ETag"), miss.Body.String())
	}
}

func TestLegacyListCacheInvalidation(t *testing.T) {
	var c LegacyListCache
	scopeAll := LegacyListScope{lang: i18n.En, role: "full"}
	scopeM2 := LegacyListScope{machineID: "m2", lang: i18n.En, role: "full"}

	m1Rows := []proto.Session{{MachineID: "m1", SessionID: "s1", Title: "Before", Status: proto.StatusIdle, UpdatedAt: time.Unix(100, 0).UTC()}}
	m2Rows := []proto.Session{{MachineID: "m2", SessionID: "s2", Title: "Steady", Status: proto.StatusIdle, UpdatedAt: time.Unix(100, 0).UTC()}}

	allIn := []LegacyMachineInput{
		{id: "m1", owner: "assistant", kept: m1Rows},
		{id: "m2", owner: "assistant", kept: m2Rows},
	}
	m2In := []LegacyMachineInput{{id: "m2", owner: "assistant", kept: m2Rows}}

	r1 := serveLegacy(&c, scopeAll, allIn, false)
	tag1 := r1.Header().Get("ETag")
	rM2 := serveLegacy(&c, scopeM2, m2In, false)
	tagM2 := rM2.Header().Get("ETag")
	c.mu.Lock()
	m2Entry := c.kept[scopeM2]
	c.mu.Unlock()

	// 1. Replacing m1's slice invalidates scopeAll even without InvalidateMachine, leaving scopeM2 cached.
	m1Updated := []proto.Session{{MachineID: "m1", SessionID: "s1", Title: "After", Status: proto.StatusWorking, UpdatedAt: time.Unix(200, 0).UTC()}}
	allIn2 := []LegacyMachineInput{
		{id: "m1", owner: "assistant", kept: m1Updated},
		{id: "m2", owner: "assistant", kept: m2Rows},
	}
	r2 := serveLegacy(&c, scopeAll, allIn2, false, tag1)
	if r2.Code != http.StatusOK {
		t.Fatalf("after slice replacement: status = %d, want 200", r2.Code)
	}
	tag2 := r2.Header().Get("ETag")
	if tag2 == tag1 || !strings.Contains(r2.Body.String(), `"After"`) {
		t.Fatalf("after slice replacement: etag=%q (prev %q), body=%s", tag2, tag1, r2.Body.String())
	}

	// scopeM2 is still a cache hit.
	if rec := serveLegacy(&c, scopeM2, m2In, false, tagM2); rec.Code != http.StatusNotModified {
		t.Fatalf("unrelated scopeM2: status = %d, want 304", rec.Code)
	}
	c.mu.Lock()
	if c.kept[scopeM2] != m2Entry {
		c.mu.Unlock()
		t.Fatal("unrelated machine scopeM2 entry was unexpectedly evicted/rebuilt")
	}
	c.mu.Unlock()

	// 2. Explicit InvalidateMachine("m1") catches even an in-place mutation (test-style) without affecting m2.
	m1Updated[0].Title = "InPlace"
	c.InvalidateMachine("m1")
	r3 := serveLegacy(&c, scopeAll, allIn2, false, tag2)
	if r3.Code != http.StatusOK || r3.Header().Get("ETag") == tag2 || !strings.Contains(r3.Body.String(), `"InPlace"`) {
		t.Fatalf("after InvalidateMachine: code=%d etag=%q body=%s", r3.Code, r3.Header().Get("ETag"), r3.Body.String())
	}
	tag3 := r3.Header().Get("ETag")
	c.mu.Lock()
	if c.kept[scopeM2] != m2Entry {
		c.mu.Unlock()
		t.Fatal("InvalidateMachine(m1) should not invalidate scopeM2")
	}
	c.mu.Unlock()

	// 3. Owner change invalidates immediately.
	allOwnerChanged := []LegacyMachineInput{
		{id: "m1", owner: "work", kept: m1Updated},
		{id: "m2", owner: "assistant", kept: m2Rows},
	}
	r4 := serveLegacy(&c, scopeAll, allOwnerChanged, false, tag3)
	if r4.Code != http.StatusOK || r4.Header().Get("ETag") == tag3 || !strings.Contains(r4.Body.String(), `"manager":"work"`) {
		t.Fatalf("after owner change: code=%d etag=%q body=%s", r4.Code, r4.Header().Get("ETag"), r4.Body.String())
	}
	tag4 := r4.Header().Get("ETag")

	// 4. Deleted map change invalidates immediately and hides a finished deleted session.
	m1Idle := []proto.Session{{MachineID: "m1", SessionID: "s1", Title: "InPlace", Status: proto.StatusIdle, UpdatedAt: time.Unix(200, 0).UTC()}}
	allOwnerIdle := []LegacyMachineInput{
		{id: "m1", owner: "work", kept: m1Idle},
		{id: "m2", owner: "assistant", kept: m2Rows},
	}
	r4b := serveLegacy(&c, scopeAll, allOwnerIdle, false, tag4)
	tag4b := r4b.Header().Get("ETag")
	del := map[string]time.Time{"s1": time.Unix(500, 0).UTC()}
	allDeleted := []LegacyMachineInput{
		{id: "m1", owner: "work", kept: m1Idle, deleted: del},
		{id: "m2", owner: "assistant", kept: m2Rows},
	}
	r5 := serveLegacy(&c, scopeAll, allDeleted, false, tag4b)
	if r5.Code != http.StatusOK || r5.Header().Get("ETag") == tag4b || strings.Contains(r5.Body.String(), `"s1"`) {
		t.Fatalf("after delete: code=%d etag=%q body=%s", r5.Code, r5.Header().Get("ETag"), r5.Body.String())
	}
	tag5 := r5.Header().Get("ETag")

	// 5. Machine removal invalidates immediately when a machine with visible sessions disappears.
	r6 := serveLegacy(&c, scopeAll, allDeleted[:1], false, tag5)
	if r6.Code != http.StatusOK || r6.Header().Get("ETag") == tag5 || strings.Contains(r6.Body.String(), `"s2"`) {
		t.Fatalf("after machine removal: code=%d etag=%q body=%s", r6.Code, r6.Header().Get("ETag"), r6.Body.String())
	}

	// 6. Told change invalidates restricted extension scope immediately.
	extScope := LegacyListScope{role: "extension", extensionManager: "assistant", extension: "ext-a", lang: i18n.En, spacesHidden: true, toldRestricted: true}
	todoRows := []proto.Session{{
		MachineID: "m1", SessionID: "s-todo", Title: "Task work", Status: proto.StatusIdle,
		UpdatedAt: time.Unix(100, 0).UTC(), Todo: &proto.TodoRef{ID: "todo_1", Title: "Secret task"},
	}}
	extHidden := []LegacyMachineInput{{id: "m1", owner: "assistant", kept: todoRows, told: Told{}}}
	extShown := []LegacyMachineInput{{id: "m1", owner: "assistant", kept: todoRows, told: ToldOf([]wireids.TodoID{"todo_1"})}}

	re1 := serveLegacy(&c, extScope, extHidden, false)
	if strings.Contains(re1.Body.String(), "todo_1") {
		t.Fatalf("non-told todo leaked: %s", re1.Body.String())
	}
	re2 := serveLegacy(&c, extScope, extShown, false, re1.Header().Get("ETag"))
	if re2.Code != http.StatusOK || re2.Header().Get("ETag") == re1.Header().Get("ETag") || !strings.Contains(re2.Body.String(), "todo_1") {
		t.Fatalf("after told granted: code=%d etag=%q body=%s", re2.Code, re2.Header().Get("ETag"), re2.Body.String())
	}
	re3 := serveLegacy(&c, extScope, extHidden, false, re2.Header().Get("ETag"))
	if re3.Code != http.StatusOK || re3.Header().Get("ETag") != re1.Header().Get("ETag") || strings.Contains(re3.Body.String(), "todo_1") {
		t.Fatalf("after told revoked: code=%d etag=%q body=%s", re3.Code, re3.Header().Get("ETag"), re3.Body.String())
	}

	// 7. InvalidateAll forces rebuild on next request.
	c.InvalidateAll()
	c.mu.Lock()
	prevEntry := c.kept[scopeM2]
	c.mu.Unlock()
	_ = serveLegacy(&c, scopeM2, m2In, false)
	c.mu.Lock()
	if c.kept[scopeM2] == prevEntry {
		c.mu.Unlock()
		t.Fatal("InvalidateAll did not force rebuild")
	}
	c.mu.Unlock()
}

func TestLegacyListCacheGzipPrecompression(t *testing.T) {
	var c LegacyListCache
	scope := LegacyListScope{lang: i18n.En, role: "full"}
	largeRows := legacyBenchList(25)
	machines := []LegacyMachineInput{{id: "box", owner: "assistant", kept: largeRows}}

	// Plain first request populates cache without compressing yet.
	plain := serveLegacy(&c, scope, machines, false)
	if plain.Code != http.StatusOK || plain.Header().Get("Content-Encoding") != "" || plain.Body.Len() < legacyGzipMinSize {
		t.Fatalf("plain: code=%d enc=%q len=%d", plain.Code, plain.Header().Get("Content-Encoding"), plain.Body.Len())
	}
	tag := plain.Header().Get("ETag")

	// 304 with wantGzip=true must NOT trigger gzip compression and must not set Content-Encoding.
	notMod := serveLegacy(&c, scope, machines, true, tag)
	if notMod.Code != http.StatusNotModified || notMod.Body.Len() != 0 ||
		notMod.Header().Get("Content-Encoding") != "" || notMod.Header().Get("Vary") != "Accept-Encoding" ||
		notMod.Header().Get("ETag") != tag {
		t.Fatalf("304 gzip: code=%d len=%d headers=%v", notMod.Code, notMod.Body.Len(), notMod.Header())
	}
	c.mu.Lock()
	entry := c.kept[scope]
	hadGZ := entry.gz != nil
	c.mu.Unlock()
	if hadGZ {
		t.Fatal("304 response unexpectedly triggered gzip compression")
	}

	// First gzip 200 compresses once with DefaultCompression (XFL == 0) and matches raw JSON.
	gz1 := serveLegacy(&c, scope, machines, true)
	if gz1.Code != http.StatusOK || gz1.Header().Get("Content-Encoding") != "gzip" ||
		gz1.Header().Get("Vary") != "Accept-Encoding" || gz1.Header().Get("ETag") != tag {
		t.Fatalf("gz1: code=%d headers=%v", gz1.Code, gz1.Header())
	}
	if gz1.Body.Len() < 10 || gz1.Body.Bytes()[8] != 0 {
		t.Fatalf("gz1 header XFL = %d, want 0 (DefaultCompression)", gz1.Body.Bytes()[8])
	}
	if !bytes.Equal(gunzipTestBody(t, gz1.Body.Bytes()), plain.Body.Bytes()) {
		t.Fatal("gunzipped body differs from plain JSON")
	}

	// Second gzip 200 reuses exact pre-compressed byte slice.
	firstGZPtr := &c.gzipped(entry)[0]
	gz2 := serveLegacy(&c, scope, machines, true)
	secondGZPtr := &c.gzipped(entry)[0]
	if firstGZPtr != secondGZPtr {
		t.Fatal("pre-compressed gzip slice was not reused")
	}
	if !bytes.Equal(gz1.Body.Bytes(), gz2.Body.Bytes()) {
		t.Fatal("second gzip response bytes differ from first")
	}

	// Small payload (< legacyGzipMinSize) stays uncompressed even when wantGzip=true.
	smallScope := LegacyListScope{machineID: "tiny", lang: i18n.En, role: "full"}
	small := serveLegacy(&c, smallScope, nil, true)
	if small.Code != http.StatusOK || small.Header().Get("Content-Encoding") != "" || small.Body.String() != "{\"sessions\":[]}\n" {
		t.Fatalf("small payload: code=%d enc=%q body=%q", small.Code, small.Header().Get("Content-Encoding"), small.Body.String())
	}
}

func TestLegacyListCacheScopeIsolation(t *testing.T) {
	var c LegacyListCache
	const eligKey = "rpc-errors.agy_eligibility"
	rows := []proto.Session{
		{
			MachineID: "m1", SessionID: "public-1", Title: "Public chat", Cwd: "/code/app",
			Status: proto.StatusIdle, UpdatedAt: time.Unix(100, 0).UTC(),
			AttentionReason: i18n.T(i18n.En, eligKey),
			Todo:            &proto.TodoRef{ID: "todo_secret", Title: "Private todo"},
		},
		{
			MachineID: "m1", SessionID: "space-1", Title: "Health chat", Cwd: "/code/app",
			Space: "health-space", Status: proto.StatusIdle, UpdatedAt: time.Unix(100, 0).UTC(),
		},
	}
	machines := []LegacyMachineInput{{id: "m1", owner: "assistant", kept: rows}}

	scopes := []struct {
		name  string
		scope LegacyListScope
	}{
		{"full-en", LegacyListScope{lang: i18n.En, role: "full"}},
		{"full-ja", LegacyListScope{lang: i18n.Ja, role: "full"}},
		{"full-zh", LegacyListScope{lang: i18n.ZhHans, role: "full"}},
		{"full-named", LegacyListScope{named: "assistant", lang: i18n.En, role: "full"}},
		{"full-mid", LegacyListScope{machineID: "m1", lang: i18n.En, role: "full"}},
		{"readonly", LegacyListScope{lang: i18n.En, role: "read_only", spacesHidden: true}},
		{"scoped", LegacyListScope{lang: i18n.En, role: "scoped", spacesHidden: true}},
		{"ext-owner", LegacyListScope{extensionManager: "assistant", extension: "owner-ext", lang: i18n.En, role: "extension"}},
		{"ext-a", LegacyListScope{extensionManager: "assistant", extension: "ext-a", lang: i18n.En, role: "extension", spacesHidden: true, toldRestricted: true}},
		{"ext-b", LegacyListScope{extensionManager: "assistant", extension: "ext-b", lang: i18n.En, role: "extension", spacesHidden: true, toldRestricted: true}},
		{"ext-other-mgr", LegacyListScope{extensionManager: "work", extension: "ext-a", lang: i18n.En, role: "extension", spacesHidden: true, toldRestricted: true}},
	}

	tags := make(map[string]string, len(scopes))
	seenTags := make(map[string]string, len(scopes))
	for _, sc := range scopes {
		rec := serveLegacy(&c, sc.scope, machines, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", sc.name, rec.Code)
		}
		tag := rec.Header().Get("ETag")
		if prev, dup := seenTags[tag]; dup {
			t.Fatalf("scope %q collided ETag %q with %q", sc.name, tag, prev)
		}
		seenTags[tag] = sc.name
		tags[sc.name] = tag

		body := rec.Body.String()
		hasSpace := strings.Contains(body, `"space-1"`)
		if hasSpace == sc.scope.spacesHidden {
			t.Fatalf("%s: hasSpace=%v, spacesHidden=%v", sc.name, hasSpace, sc.scope.spacesHidden)
		}
		hasTodo := strings.Contains(body, `"todo_secret"`)
		if hasTodo == sc.scope.toldRestricted {
			t.Fatalf("%s: hasTodo=%v, toldRestricted=%v", sc.name, hasTodo, sc.scope.toldRestricted)
		}
		if sc.scope.lang == i18n.Ja && !strings.Contains(body, i18n.T(i18n.Ja, eligKey)) {
			t.Fatalf("%s: missing Japanese attention localization: %s", sc.name, body)
		}
	}

	// Cross-scope If-None-Match must NEVER return 304, even when two scopes have identical empty JSON.
	for _, sc := range scopes {
		for otherName, otherTag := range tags {
			if otherName == sc.name {
				continue
			}
			rec := serveLegacy(&c, sc.scope, machines, false, otherTag)
			if rec.Code != http.StatusOK {
				t.Fatalf("scope %q with %q's ETag returned %d, want 200", sc.name, otherName, rec.Code)
			}
		}
	}

	// Identical empty JSON bodies across distinct scopes still have distinct ETags.
	emptyA := serveLegacy(&c, LegacyListScope{named: "a", lang: i18n.En, role: "full"}, nil, false)
	emptyB := serveLegacy(&c, LegacyListScope{named: "b", lang: i18n.En, role: "full"}, nil, false)
	if emptyA.Body.String() != emptyB.Body.String() {
		t.Fatalf("expected identical empty bodies")
	}
	if emptyA.Header().Get("ETag") == emptyB.Header().Get("ETag") {
		t.Fatalf("distinct scopes with empty lists shared ETag %q", emptyA.Header().Get("ETag"))
	}
	if rec := serveLegacy(&c, LegacyListScope{named: "b", lang: i18n.En, role: "full"}, nil, false, emptyA.Header().Get("ETag")); rec.Code != http.StatusOK {
		t.Fatalf("cross-scope empty ETag returned %d, want 200", rec.Code)
	}
}

func TestLegacyListCacheParityWithLegacyList(t *testing.T) {
	var c LegacyListCache
	now := time.Unix(1700000000, 0).UTC()
	deleted := map[string]time.Time{"deleted-by-note": now.Add(time.Minute)}
	told := ToldOf([]wireids.TodoID{"todo_keep"})
	rows := []proto.Session{
		{MachineID: "m1", SessionID: "keep-1", Title: "A <b>&\"c\"", Cwd: "/code", Status: proto.StatusIdle, UpdatedAt: now, Todo: &proto.TodoRef{ID: "todo_keep", Title: "Visible"}},
		{MachineID: "m1", SessionID: "keep-2", Title: "Hide todo", Cwd: "/code", Status: proto.StatusIdle, UpdatedAt: now, Todo: &proto.TodoRef{ID: "todo_hide", Title: "Hidden"}},
		{MachineID: "m1", SessionID: "space-row", Title: "Space", Cwd: "/code", Space: "sp1", Status: proto.StatusIdle, UpdatedAt: now},
		{MachineID: "m1", SessionID: "deleted-row", Title: "Del", Cwd: "/code", Status: proto.StatusIdle, Hierarchy: &proto.SessionHierarchy{Deleted: true}, UpdatedAt: now},
		{MachineID: "m1", SessionID: "archived-row", Title: "Arch", Cwd: "/code", Status: proto.StatusIdle, Archived: true, UpdatedAt: now},
		{MachineID: "m1", SessionID: "archived-asst", Title: "Asst", Cwd: "/code", Status: proto.StatusIdle, Archived: true, Assistant: true, UpdatedAt: now},
		{MachineID: "m1", SessionID: "deleted-by-note", Title: "NoteDel", Cwd: "/code", Status: proto.StatusOffline, UpdatedAt: now},
	}

	for _, spacesHidden := range []bool{false, true} {
		for _, toldRestricted := range []bool{false, true} {
			for _, lang := range []i18n.Lang{i18n.En, i18n.Ja} {
				// Reference pipeline: shown -> withoutSpaceSessions -> told.Rows -> NewLegacyList.
				var shown []proto.Session
				for i := range rows {
					s := rows[i]
					if s.IsDeleted() || (s.Archived && !s.Assistant) || proto.SessionHiddenByDeletion(s, deleted) {
						continue
					}
					shown = append(shown, s)
				}
				visible := shown
				if spacesHidden {
					visible = sessionlist.WithoutSpaces(visible)
				}
				if toldRestricted {
					visible = told.Rows(visible)
				}
				var want bytes.Buffer
				out := NewLegacyList(&want, lang)
				out.Add(visible, "assistant")
				out.Close()

				scope := LegacyListScope{lang: lang, role: "extension", spacesHidden: spacesHidden, toldRestricted: toldRestricted}
				got := serveLegacy(&c, scope, []LegacyMachineInput{{id: "m1", owner: "assistant", kept: rows, deleted: deleted, told: told}}, false)
				if !bytes.Equal(got.Body.Bytes(), want.Bytes()) {
					t.Fatalf("spacesHidden=%v told=%v lang=%s:\n got %s\nwant %s", spacesHidden, toldRestricted, lang, got.Body.String(), want.String())
				}
			}
		}
	}
}

func TestLegacyListCacheBoundsAndEviction(t *testing.T) {
	var c LegacyListCache
	rows := legacyBenchList(5)
	for i := range legacyAnswersMax + 4 {
		scope := LegacyListScope{machineID: fmt.Sprintf("m-%02d", i), lang: i18n.En, role: "full"}
		_ = serveLegacy(&c, scope, []LegacyMachineInput{{id: scope.machineID, owner: "assistant", kept: rows}}, true)
	}
	c.mu.Lock()
	keptCount := len(c.kept)
	keptSize := c.size
	_, hasOldest := c.kept[LegacyListScope{machineID: "m-00", lang: i18n.En, role: "full"}]
	newest := c.kept[LegacyListScope{machineID: fmt.Sprintf("m-%02d", legacyAnswersMax+3), lang: i18n.En, role: "full"}]
	c.mu.Unlock()
	if keptCount != legacyAnswersMax || hasOldest || newest == nil || keptSize <= 0 {
		t.Fatalf("bounds: count=%d hasOldest=%v newest=%v size=%d", keptCount, hasOldest, newest != nil, keptSize)
	}
	// Dropping all entries returns size accounting to 0.
	c.mu.Lock()
	for k := range c.kept {
		c.drop(k)
	}
	finalSize := c.size
	c.mu.Unlock()
	if finalSize != 0 {
		t.Fatalf("size after dropping all = %d, want 0", finalSize)
	}
}

func TestLegacyListCacheConcurrentRace(t *testing.T) {
	var c LegacyListCache
	var mu sync.RWMutex
	rows := legacyBenchList(20)

	var wg sync.WaitGroup
	// Writer goroutines updating rows and invalidating concurrently.
	for w := range 2 {
		wg.Go(func() {
			for i := range 60 {
				mu.Lock()
				next := make([]proto.Session, len(rows))
				copy(next, rows)
				next[0].Title = fmt.Sprintf("w%d-iter%d", w, i)
				rows = next
				mu.Unlock()
				c.InvalidateMachine("box")
			}
		})
	}
	// Reader goroutines polling plain, gzip, and conditional requests across scopes.
	scopes := []LegacyListScope{
		{lang: i18n.En, role: "full"},
		{lang: i18n.Ja, role: "full"},
		{lang: i18n.En, role: "extension", extensionManager: "assistant", extension: "ext-1", spacesHidden: true, toldRestricted: true},
	}
	for rIdx := range 4 {
		scope := scopes[rIdx%len(scopes)]
		wg.Go(func() {
			var lastTag string
			for i := range 80 {
				mu.RLock()
				cur := rows
				mu.RUnlock()
				rec := serveLegacy(&c, scope, []LegacyMachineInput{{id: "box", owner: "assistant", kept: cur}}, i%2 == 0, lastTag)
				switch rec.Code {
				case http.StatusOK:
					lastTag = rec.Header().Get("ETag")
					if !legacyETagRE.MatchString(lastTag) {
						t.Errorf("invalid ETag %q", lastTag)
						return
					}
					raw := rec.Body.Bytes()
					if rec.Header().Get("Content-Encoding") == "gzip" {
						raw = gunzipTestBody(t, raw)
					}
					var decoded struct {
						Sessions []proto.Session `json:"sessions"`
					}
					if err := json.Unmarshal(raw, &decoded); err != nil {
						t.Errorf("invalid JSON: %v", err)
						return
					}
				case http.StatusNotModified:
					if rec.Body.Len() != 0 {
						t.Errorf("304 returned non-empty body")
						return
					}
				default:
					t.Errorf("unexpected status %d", rec.Code)
					return
				}
			}
		})
	}
	wg.Wait()
}
