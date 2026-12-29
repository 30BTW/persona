package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

type digestServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	offsets []int
	paths   []string
	queries []string
	status  int
	docs    map[string]document
}

func newDigestServer(t *testing.T, pages map[int][]searchResult, next map[int]int) *digestServer {
	t.Helper()
	d := &digestServer{docs: map[string]document{}}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.paths = append(d.paths, r.URL.Path)
		fail := d.status
		d.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.URL.Path != "/api/documents.search" && r.URL.Path != "/api/documents.info" && r.URL.Path != "/api/collections.list" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/api/collections.list" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(envelope[[]collection]{OK: true, Data: []collection{{ID: collectionID, Name: "Reading notes", Permission: "read_write"}}})
			return
		}
		if r.URL.Path == "/api/documents.info" {
			id, _ := in["id"].(string)
			d.mu.Lock()
			item, ok := d.docs[id]
			d.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(envelope[document]{OK: true, Data: item})
			return
		}
		offset, _ := in["offset"].(float64)
		query, _ := in["query"].(string)
		d.mu.Lock()
		d.offsets = append(d.offsets, int(offset))
		d.queries = append(d.queries, query)
		d.mu.Unlock()
		pag := pagination{Offset: int(offset), Limit: 25}
		if n, ok := next[int(offset)]; ok {
			pag.NextPath = fmt.Sprintf("/api/documents.search?offset=%d&limit=25", n)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope[[]searchResult]{OK: true, Data: pages[int(offset)], Pagination: pag})
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *digestServer) addDoc(item document) {
	d.mu.Lock()
	d.docs[item.ID] = item
	d.mu.Unlock()
}

func (d *digestServer) appWithToken(token string) *app {
	return &app{client: newClient(d.srv.URL, token), receipts: newWriteStore("")}
}

func (d *digestServer) offsetsCopy() []int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]int(nil), d.offsets...)
}

func (d *digestServer) pathsCopy() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.paths...)
}

func (d *digestServer) resetOffsets() {
	d.mu.Lock()
	d.offsets = nil
	d.mu.Unlock()
}

func digestDoc(id, collection, title, updated, published, snippet string) searchResult {
	return searchResult{Context: snippet, Document: document{
		ID: id, CollectionID: collection, Title: title, UpdatedAt: updated, PublishedAt: published,
	}}
}

func TestDigestToolRegisteredReadOnlyWithStrictSchema(t *testing.T) {
	var found *tool
	for i := range readTools {
		if readTools[i].Name == "outline_digest" {
			found = &readTools[i]
		}
	}
	if found == nil {
		t.Fatal("outline_digest is not registered in readTools")
	}
	if v, ok := found.InputSchema["additionalProperties"]; !ok || v != false {
		t.Fatalf("additionalProperties = %v, want false", v)
	}
	required, ok := found.InputSchema["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "query" {
		t.Fatalf("required = %v", found.InputSchema["required"])
	}
	props := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"query", "collection_id", "status", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("missing property %s", key)
		}
	}
	if enum := props["status"].(map[string]any)["enum"].([]string); strings.Join(enum, ",") != "all,published,draft" {
		t.Fatalf("status enum = %v", enum)
	}
	if props["pages"].(map[string]any)["maximum"] != maxDigestPages || props["limit"].(map[string]any)["maximum"] != maxDigestLimit {
		t.Fatalf("unexpected bounds: %+v", props)
	}
	if desc, _ := props["collection_id"].(map[string]any)["description"].(string); strings.Contains(strings.ToLower(desc), "personal") || !strings.Contains(desc, "collection UUID") {
		t.Fatalf("collection_id schema description = %q", desc)
	}
	if len(actionTools) != 1 || actionTools[0].Name != "outline_create_document" {
		t.Fatalf("write actions changed: %+v", actionTools)
	}
	if strings.Contains(strings.ToLower(actionTools[0].Description), "explicit confirmation") {
		t.Fatalf("write tool description is not tier-neutral: %s", actionTools[0].Description)
	}
}

func TestDigestRejectsMalformedArgumentsBeforeConfiguration(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{0: {digestDoc("doc-1", "personal", "Title", "2026-01-01T00:00:00Z", "", "ctx")}}, nil)
	configured := d.appWithToken(testToken)
	unconfigured := newApp()
	bad := []string{
		``, `null`, `[]`, `"x"`, `{`, `{}`, `{"query":"a"} trailing`,
		`{"query":"a","unknown":1}`,
		`{"query":"a","query":"b"}`,
		`{"query":"a","QUERY":"b"}`,
		`{"query":"a","ſtatus":"all"}`,
		`{"Query":"a"}`,
		`{"query":null}`,
		`{"query":""}`,
		`{"query":"   "}`,
		`{"query":"\u200b\u202e \u0007"}`,
		`{"query":` + `"` + strings.Repeat("a", 201) + `"}`,
		`{"query":123}`,
		`{"query":true}`,
		`{"query":["a"]}`,
		`{"query":"a","collection_id":""}`,
		`{"query":"a","collection_id":null}`,
		`{"query":"a","collection_id":"../evil"}`,
		`{"query":"a","collection_id":"personal"}`,
		`{"query":"a","collection_id":"Personal"}`,
		`{"query":"a","collection_id":"` + strings.Repeat("x", 129) + `"}`,
		`{"query":"a","collection_id":123}`,
		`{"query":"a","status":""}`,
		`{"query":"a","status":null}`,
		`{"query":"a","status":"PUBLISHED"}`,
		`{"query":"a","status":"drafts"}`,
		`{"query":"a","status":1}`,
		`{"query":"a","pages":0}`,
		`{"query":"a","pages":6}`,
		`{"query":"a","pages":-1}`,
		`{"query":"a","pages":1.5}`,
		`{"query":"a","pages":1.0}`,
		`{"query":"a","pages":1e1}`,
		`{"query":"a","pages":1E1}`,
		`{"query":"a","pages":"2"}`,
		`{"query":"a","pages":null}`,
		`{"query":"a","pages":999999999999999999999999}`,
		`{"query":"a","limit":0}`,
		`{"query":"a","limit":51}`,
		`{"query":"a","limit":2.0}`,
		`{"query":"a","limit":2e1}`,
		`{"query":"a","limit":null}`,
		`{"query":"a","limit":true}`,
		`{"query":"\ud800"}`,
		`{"query":"\udc00"}`,
		`{"query":"\ud800x"}`,
		`{"query":"a","status":"\ud800"}`,
	}
	for _, raw := range bad {
		if _, err := configured.callTool(t.Context(), "outline_digest", json.RawMessage(raw)); err == nil {
			t.Fatalf("configured app accepted invalid arguments %q", raw)
		}
		if _, err := unconfigured.callTool(t.Context(), "outline_digest", json.RawMessage(raw)); err == nil || strings.Contains(err.Error(), "not configured") {
			t.Fatalf("unconfigured app checked configuration before arguments for %q: %v", raw, err)
		}
	}
	invalidUTF8 := []byte("{\"query\":\"\xff\"}")
	if _, err := configured.callTool(t.Context(), "outline_digest", invalidUTF8); err == nil {
		t.Fatal("accepted invalid UTF-8 arguments")
	}
	if _, err := unconfigured.callTool(t.Context(), "outline_digest", invalidUTF8); err == nil || strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured app checked configuration before UTF-8 validation: %v", err)
	}
	// Valid surrogate pairs and control characters inside a nonempty query are accepted.
	if args, err := decodeDigestArgs(json.RawMessage(`{"query":"😀 ok"}`)); err != nil || args.Query != "😀 ok" {
		t.Fatalf("valid surrogate pair rejected: %+v %v", args, err)
	}
	if args, err := decodeDigestArgs(json.RawMessage(`{"query":"a\u0007b"}`)); err != nil || args.Query != "a b" {
		t.Fatalf("control characters were not cleaned before the nonempty check: %+v %v", args, err)
	}
	if _, err := decodeDigestArgs(json.RawMessage(`{"query":"reading","collection_id":"personal"}`)); err == nil || !strings.Contains(err.Error(), "collection UUID from outline_collections") {
		t.Fatalf("personal alias error = %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid args on unconfigured app = %v", err)
	}
	if len(d.offsetsCopy()) != 0 || len(d.pathsCopy()) != 0 {
		t.Fatalf("invalid arguments reached the network: offsets=%v paths=%v", d.offsetsCopy(), d.pathsCopy())
	}
}

func TestDigestScansBoundedPagesDeduplicatesAndReportsMore(t *testing.T) {
	pages := map[int][]searchResult{}
	next := map[int]int{}
	for p := 0; p < 6; p++ {
		offset := p * 25
		var results []searchResult
		for i := 0; i < 25; i++ {
			id := fmt.Sprintf("doc-%d", offset+i+1)
			if p == 1 && i == 0 {
				id = "doc-1" // duplicate from page 0
			}
			results = append(results, digestDoc(id, "col-a", id, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "ctx"))
		}
		if p == 2 {
			results = append(results, digestDoc("../bad id", "col-a", "bad", "2026-01-01T00:00:00Z", "", "ctx"))
		}
		pages[offset] = results
		if p < 5 {
			next[offset] = offset + 25
		}
	}
	d := newDigestServer(t, pages, next)
	a := d.appWithToken(testToken)

	text, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	offsets := d.offsetsCopy()
	if len(offsets) != 2 || offsets[0] != 0 || offsets[1] != 25 {
		t.Fatalf("default pages scanned offsets = %v, want [0 25]", offsets)
	}
	if !strings.Contains(text, "pages scanned: 2") || !strings.Contains(text, "documents scanned: 49") || !strings.Contains(text, "more pages: yes") {
		t.Fatalf("unexpected digest header: %s", text)
	}
	if strings.Count(text, "- Document doc-1:") != 1 {
		t.Fatalf("duplicate document was not deduplicated: %s", text)
	}
	if strings.Contains(text, "../bad id") {
		t.Fatalf("invalid document ID was included: %s", text)
	}
	for _, path := range d.pathsCopy() {
		if path != "/api/documents.search" {
			t.Fatalf("unexpected endpoint requested: %s", path)
		}
	}

	d.resetOffsets()
	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	offsets = d.offsetsCopy()
	if len(offsets) != 5 || !strings.Contains(text, "pages scanned: 5") || !strings.Contains(text, "more pages: yes") {
		t.Fatalf("pages=5 offsets=%v text=%s", offsets, text)
	}

	d.resetOffsets()
	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	offsets = d.offsetsCopy()
	if len(offsets) != 1 || offsets[0] != 0 || !strings.Contains(text, "pages scanned: 1") {
		t.Fatalf("pages=1 offsets=%v text=%s", offsets, text)
	}

	colB := "22222222-3333-4444-5555-666666666666"
	colA := "11111111-2222-3333-4444-555555555555"
	nomatch := newDigestServer(t, pages, next)
	text, err = nomatch.appWithToken(testToken).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+colA+`","pages":5}`))
	if err != nil || !strings.Contains(text, "matched: 0") || !strings.Contains(text, "more pages: yes") {
		t.Fatalf("max pages no-match digest: %v %s", err, text)
	}
	if strings.Contains(text, "increase pages") || !strings.Contains(text, "narrow query, collection_id or status") {
		t.Fatalf("max pages no-match hint wrong: %s", text)
	}
	_ = colB

	last := newDigestServer(t, map[int][]searchResult{0: {digestDoc("doc-1", "col-a", "Only", "2026-01-01T00:00:00Z", "", "ctx")}}, nil)
	text, err = last.appWithToken(testToken).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`))
	if err != nil || !strings.Contains(text, "more pages: no") {
		t.Fatalf("single page digest: %v %s", err, text)
	}

	spoof := newDigestServer(t, map[int][]searchResult{0: {digestDoc("doc-1", "col-a", "Spoof", "2026-01-01T00:00:00Z", "", "ctx")}}, nil)
	spoof.srv.Close()
	spoof.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": []searchResult{digestDoc("doc-1", "col-a", "Spoof", "2026-01-01T00:00:00Z", "", "ctx")}, "pagination": map[string]any{"offset": 0, "limit": 25, "nextPath": "/api/documents.search?offset=0&limit=25"}})
	}))
	defer spoof.srv.Close()
	if _, err := (&app{client: newClient(spoof.srv.URL, testToken), receipts: newWriteStore("")}).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`)); err == nil {
		t.Fatal("accepted non-advancing nextPath")
	}
}

func TestDigestCollectionScopeIsolatesRealCounts(t *testing.T) {
	colA := "11111111-2222-3333-4444-555555555555"
	colB := "22222222-3333-4444-5555-666666666666"
	colP := "44444444-5555-6666-7777-888888888888"
	docs := []searchResult{
		digestDoc("doc-a1", colA, "A published", "2026-01-05T00:00:00Z", "2026-01-01T00:00:00Z", "a1"),
		digestDoc("doc-a2", colA, "A draft", "2026-01-04T00:00:00Z", "", "a2"),
		digestDoc("doc-a3", colA, "A blank published", "2026-01-03T00:00:00Z", " \u200b\u206a\u200c ", "a3"),
		digestDoc("doc-b1", colB, "B published", "2026-01-02T00:00:00Z", "2026-01-01T00:00:00Z", "b1"),
		digestDoc("doc-b2", colB, "B draft", "2026-01-01T00:00:00Z", "", "b2"),
		digestDoc("doc-p1", colP, "Personal published", "2025-12-31T00:00:00Z", "2025-12-30T00:00:00Z", "p1"),
	}
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	a := d.appWithToken(testToken)

	text, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+colA+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"collection: " + colA, "status: all", "documents scanned: 6", "in scope: 3",
		"published: 1", "draft: 2", "matched: 3", "more pages: no",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("collection-scoped digest missing %q: %s", want, text)
		}
	}
	for _, forbidden := range []string{"doc-b1", "doc-b2", "doc-p1"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("other collection document %q leaked into scoped digest: %s", forbidden, text)
		}
	}
	for _, id := range []string{"doc-a1", "doc-a2", "doc-a3"} {
		if !strings.Contains(text, id) {
			t.Fatalf("in-scope document %s missing: %s", id, text)
		}
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+colA+`","status":"published"}`))
	if err != nil || !strings.Contains(text, "in scope: 3") || !strings.Contains(text, "published: 1") || !strings.Contains(text, "draft: 2") || !strings.Contains(text, "matched: 1") {
		t.Fatalf("published scoped digest: %v %s", err, text)
	}
	if strings.Contains(text, "doc-a2") || strings.Contains(text, "doc-a3") || strings.Contains(text, "doc-b1") {
		t.Fatalf("published filter leaked drafts or other collections: %s", text)
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+colA+`","status":"draft"}`))
	if err != nil || !strings.Contains(text, "matched: 2") || !strings.Contains(text, "published: 1") || !strings.Contains(text, "draft: 2") {
		t.Fatalf("draft scoped digest: %v %s", err, text)
	}
	if strings.Contains(text, "doc-a1") || strings.Contains(text, "doc-b2") {
		t.Fatalf("draft filter leaked published or other collections: %s", text)
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`))
	if err != nil || !strings.Contains(text, "in scope: 6") || !strings.Contains(text, "published: 3") || !strings.Contains(text, "draft: 3") || !strings.Contains(text, "matched: 6") {
		t.Fatalf("unscoped digest: %v %s", err, text)
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+strings.ToUpper(colA)+`"}`))
	if err != nil || !strings.Contains(text, "in scope: 3") || !strings.Contains(text, "matched: 3") || !strings.Contains(text, "doc-a1") || strings.Contains(text, "doc-b1") {
		t.Fatalf("uppercase UUID collection scope: %v %s", err, text)
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+colP+`","status":"published"}`))
	if err != nil || !strings.Contains(text, "in scope: 1") || !strings.Contains(text, "matched: 1") || !strings.Contains(text, "doc-p1") || strings.Contains(text, "doc-a1") {
		t.Fatalf("real collection UUID scoped digest: %v %s", err, text)
	}

	beforeRejected := len(d.offsetsCopy())
	if _, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"personal"}`)); err == nil || !strings.Contains(err.Error(), "collection UUID from outline_collections") {
		t.Fatalf("personal alias error = %v", err)
	}
	if len(d.offsetsCopy()) != beforeRejected {
		t.Fatal("rejected personal alias still reached the network")
	}

	emptyCol := "33333333-4444-5555-6666-777777777777"
	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","collection_id":"`+emptyCol+`"}`))
	if err != nil || !strings.Contains(text, "in scope: 0") || !strings.Contains(text, "published: 0") || !strings.Contains(text, "draft: 0") || !strings.Contains(text, "matched: 0") || !strings.Contains(text, "documents scanned: 6") {
		t.Fatalf("empty collection digest: %v %s", err, text)
	}
}

func TestDigestSortsByUpdatedAtDescendingThenID(t *testing.T) {
	docs := []searchResult{
		digestDoc("doc-b", "col", "b", "2026-01-01T00:00:00Z", "", ""),
		digestDoc("doc-c", "col", "c", "2026-01-03T00:00:00Z", "", ""),
		digestDoc("doc-a", "col", "a", "2026-01-03T00:00:00Z", "", ""),
		digestDoc("doc-d", "col", "d", "2026-01-02T01:00:00+02:00", "", ""),
		digestDoc("doc-e", "col", "e", "aaa", "", ""),
		digestDoc("doc-f", "col", "f", "zzz", "", ""),
	}
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	text, err := d.appWithToken(testToken).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	order := []string{"doc-a", "doc-c", "doc-d", "doc-b", "doc-f", "doc-e"}
	last := -1
	for _, id := range order {
		idx := strings.Index(text, "- Document "+id+":")
		if idx < 0 {
			t.Fatalf("missing %s in %s", id, text)
		}
		if idx <= last {
			t.Fatalf("document %s is out of order in %s", id, text)
		}
		last = idx
	}
}

func TestDigestLimitDefaultsAndPaginationHints(t *testing.T) {
	var docs []searchResult
	for i := 0; i < 60; i++ {
		docs = append(docs, digestDoc(fmt.Sprintf("doc-%02d", i+1), "col", fmt.Sprintf("Title %d", i+1), "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "ctx"))
	}
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	a := d.appWithToken(testToken)

	text, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "- Document ") != 20 {
		t.Fatalf("default limit did not show 20 documents: %d", strings.Count(text, "- Document "))
	}
	if !strings.Contains(text, "raise limit to see more.") {
		t.Fatalf("default limit missing raise hint: %s", text)
	}

	text, err = a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "- Document ") != 50 {
		t.Fatalf("limit=50 did not show 50 documents: %d", strings.Count(text, "- Document "))
	}
	if strings.Contains(text, "raise limit") {
		t.Fatalf("limit=50 suggested raising limit: %s", text)
	}
	for _, want := range []string{"narrow query, collection_id or status", "Showing first 50 of 60"} {
		if !strings.Contains(text, want) {
			t.Fatalf("limit=50 hint missing %q: %s", want, text)
		}
	}

	fifty := docs[:50]
	d2 := newDigestServer(t, map[int][]searchResult{0: fifty}, nil)
	text, err = d2.appWithToken(testToken).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading","limit":50}`))
	if err != nil || strings.Contains(text, "Showing first") || strings.Contains(text, "raise limit") || strings.Contains(text, "narrow query") {
		t.Fatalf("exact fit at limit=50 produced a hint: %v %s", err, text)
	}
}

func parseOutputCapHint(t *testing.T, text string) (int, int) {
	t.Helper()
	re := regexp.MustCompile(`Showing first ([0-9]+) of ([0-9]+) matched documents \(output cap reached\); narrow query, collection_id or status to see more\.\n$`)
	m := re.FindStringSubmatch(text)
	if len(m) != 3 {
		start := max(0, len(text)-200)
		t.Fatalf("output cap hint missing or malformed: tail=%q", clipText(text[start:], 200))
	}
	emitted, err1 := strconv.Atoi(m[1])
	total, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		t.Fatalf("output cap hint numbers = %q", m[1:])
	}
	return emitted, total
}

func TestDigestOutputCapEmitsCompleteEntriesAndReportsCap(t *testing.T) {
	cases := []struct {
		name      string
		nDocs     int
		limit     int
		multibyte bool
	}{
		{"limit_above_matched_byte_cap", 30, 50, true},
		{"limit_below_matched_byte_cap", 60, 50, true},
		{"limit_above_matched_rune_cap", 50, 50, false},
		{"default_limit_byte_cap", 30, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docs := make([]searchResult, 0, tc.nDocs)
			for i := 0; i < tc.nDocs; i++ {
				title, snippet := strings.Repeat("a", 600), strings.Repeat("x", 3000)
				if tc.multibyte {
					title, snippet = strings.Repeat("标题", 300), strings.Repeat("字", 3000)
				}
				docs = append(docs, digestDoc(fmt.Sprintf("doc-%02d", i+1), "col", title, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", snippet))
			}
			d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
			raw := json.RawMessage(`{"query":"reading"}`)
			if tc.limit > 0 {
				raw = json.RawMessage(fmt.Sprintf(`{"query":"reading","limit":%d}`, tc.limit))
			}
			text, err := d.appWithToken(testToken).callTool(t.Context(), "outline_digest", raw)
			if err != nil {
				t.Fatal(err)
			}
			if len([]rune(text)) > maxDigestOutputRunes || len(text) > maxDigestOutputBytes {
				t.Fatalf("output exceeded caps: runes=%d bytes=%d", len([]rune(text)), len(text))
			}
			if !utf8.ValidString(text) || !strings.HasPrefix(text, "Outline digest |") {
				t.Fatalf("output invalid or header lost: %q", clipText(text, 120))
			}
			emitted, total := parseOutputCapHint(t, text)
			limit := tc.limit
			if limit == 0 {
				limit = defaultDigestLimit
			}
			shown := min(limit, tc.nDocs)
			if emitted >= shown || emitted <= 0 || total != tc.nDocs {
				t.Fatalf("emitted=%d total=%d, want 0<emitted<%d and total=%d", emitted, total, shown, tc.nDocs)
			}
			if strings.Contains(text, "raise limit") || strings.Contains(text, fmt.Sprintf("Showing first %d of", shown)) {
				t.Fatalf("unexpected limit hint under output cap: %q", clipText(text[max(0, len(text)-200):], 200))
			}
			if got := strings.Count(text, "- Document "); got != emitted {
				t.Fatalf("document entries = %d, want emitted %d", got, emitted)
			}
			if got := strings.Count(text, "  Snippet: "); got != emitted {
				t.Fatalf("snippet lines = %d, want emitted %d", got, emitted)
			}
			hintStart := strings.LastIndex(text, "Showing first ")
			if hintStart <= 0 {
				t.Fatalf("missing hint: %q", clipText(text, 200))
			}
			before := text[:hintStart]
			if got := strings.Count(before, "\n"); got != 1+3*emitted {
				t.Fatalf("entries were cut mid-entry: newlines=%d, want %d", got, 1+3*emitted)
			}
			for i := 1; i <= emitted; i++ {
				if id := fmt.Sprintf("doc-%02d", i); !strings.Contains(before, "- Document "+id+":") {
					t.Fatalf("emitted document %s missing", id)
				}
			}
			if emitted < tc.nDocs {
				if id := fmt.Sprintf("doc-%02d", emitted+1); strings.Contains(text, "- Document "+id+":") {
					t.Fatalf("document %s past the output cap was partially emitted", id)
				}
			}
		})
	}
}

func TestDigestRedactsNormalizedSecretsAndKeepsProse(t *testing.T) {
	token := "ol_api/secret+key=value&x?y"
	t.Setenv("HTTPS_PROXY", "http://proxyuser:p%40ss%2Fword@proxy.example:8080")
	encodedQuery := url.QueryEscape(token)
	encodedPath := url.PathEscape(token)
	docs := []searchResult{
		digestDoc("doc-1", "col", "Split ol_api\u200b/secret\u202e+key=value&x?y title", "2026-01-02T00:00:00Z", "2026-01-01T00:00:00Z",
			"raw "+token+" and "+encodedQuery+" and "+lowerHexEscapes(encodedPath)+" and proxy p%40ss%2fword and proxyuser"),
		digestDoc("doc-2", "col", "Prose", "2026-01-01T00:00:00Z", "",
			"Basic setup instructions stay; Bearer abc12345; https://user:pass@example.com/x; https://example.com/@user"),
		digestDoc("doc-3", "col", "Header", "2026-01-01T00:00:00Z", "",
			"Authorization: Bearer xyz12345"),
	}
	d := newDigestServer(t, map[int][]searchResult{0: docs}, nil)
	text, err := d.appWithToken(token).callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{token, encodedQuery, lowerHexEscapes(encodedPath), "p%40ss%2fword", "proxyuser", "xyz12345", "abc12345"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("secret %q leaked: %s", leaked, text)
		}
	}
	for _, want := range []string{
		"Basic setup instructions stay",
		"Authorization: [REDACTED]",
		"Bearer [REDACTED]",
		"https://[REDACTED]@example.com/x",
		"https://example.com/@user",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in digest output: %s", want, text)
		}
	}
}

func TestDigestErrorsAndConcurrentCallsAreSafe(t *testing.T) {
	d := newDigestServer(t, map[int][]searchResult{0: {digestDoc("doc-1", "col", "Title", "2026-01-01T00:00:00Z", "", "ctx")}}, nil)
	a := d.appWithToken(testToken)
	var wg sync.WaitGroup
	outputs := make(chan string, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw := fmt.Sprintf(`{"query":"reading","status":"%s","limit":%d}`, []string{"all", "published", "draft"}[i%3], 1+i%5)
			out, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(raw))
			if err != nil {
				t.Errorf("concurrent digest %d: %v", i, err)
				return
			}
			outputs <- out
		}(i)
	}
	wg.Wait()
	close(outputs)
	for out := range outputs {
		if !strings.Contains(out, "Outline digest |") {
			t.Fatalf("unexpected concurrent output: %s", out)
		}
	}

	d.mu.Lock()
	d.status = http.StatusUnauthorized
	d.mu.Unlock()
	if _, err := a.callTool(t.Context(), "outline_digest", json.RawMessage(`{"query":"reading"}`)); !errors.Is(err, errToken) {
		t.Fatalf("401 err = %v, want %v", err, errToken)
	}
}
