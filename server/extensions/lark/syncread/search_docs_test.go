package syncread

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// searchPlatform is a documents-tier platform whose own Drive and wiki are empty: everything the owner can read
// is shared with them and found by time-windowed open_time document search.
//   - Window 0 (most recent 30d): page 1 has doxS and doxL, page 2 has wiki node wikX (wrapping doxW)
//   - Window 2 (60..90d ago): shared folder fldS (holding doxF) and forbidden folder fldNo
//   - Later incremental passes return doxS in the incremental open_time window.
type searchPlatform struct {
	*syncreadtest.Open
	mu     sync.Mutex
	bodies []map[string]any
	// onPage, when set, runs before a page is answered (the budget tests move the clock there).
	onPage func(winStart, winEnd int64, page string)
	// fail, when set, answers instead of the platform.
	fail func(w http.ResponseWriter, winStart, winEnd int64, page string) bool
}

var searchEdited = syncreadtest.Now.Add(-10 * time.Minute)

func searchUnitOf(entity, token, docTypes, url string, edited time.Time) map[string]any {
	return map[string]any{"entity_type": entity, "title_highlighted": "<h>" + token + "</h>", "result_meta": map[string]any{
		"token": token, "doc_types": docTypes, "url": url, "update_time": syncreadtest.Secs(edited),
	}}
}

// docSearchRange validates that a doc_wiki/search body carries either bounded open_time on both doc_filter and
// wiki_filter (mode="open_time") or creator_ids + bounded create_time on both filters (mode="creator").
func docSearchRange(t *testing.T, body map[string]any) (int64, int64, string) {
	t.Helper()
	df, _ := body["doc_filter"].(map[string]any)
	wf, _ := body["wiki_filter"].(map[string]any)
	if df == nil || wf == nil {
		t.Fatalf("search body missing doc_filter or wiki_filter: %v", body)
	}
	readPair := func(key string) (int64, int64, bool) {
		r1, _ := df[key].(map[string]any)
		r2, _ := wf[key].(map[string]any)
		if r1 == nil && r2 == nil {
			return 0, 0, false
		}
		if r1 == nil || r2 == nil {
			t.Fatalf("asymmetric %s filter doc=%v wiki=%v", key, df, wf)
		}
		s1, _ := r1["start"].(float64)
		e1, _ := r1["end"].(float64)
		s2, _ := r2["start"].(float64)
		e2, _ := r2["end"].(float64)
		if s1 != s2 || e1 != e2 || s1 <= 0 || e1 < s1 {
			t.Fatalf("invalid %s range doc=%v wiki=%v", key, r1, r2)
		}
		return int64(s1), int64(e1), true
	}
	if s, e, ok := readPair("open_time"); ok {
		return s, e, "open_time"
	}
	if s, e, ok := readPair("create_time"); ok {
		if df["creator_ids"] == nil || wf["creator_ids"] == nil {
			t.Fatalf("create_time search without creator_ids: %v", body)
		}
		return s, e, "creator"
	}
	t.Fatalf("search body missing open_time or creator_ids+create_time filter: %v", body)
	return 0, 0, ""
}

func newSearchPlatform(t *testing.T, clk *syncreadtest.Clock) *searchPlatform {
	p := &searchPlatform{Open: syncreadtest.NewOpen(t, clk)}
	syncreadtest.EmptyDocs(p.Open)
	p.Handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("folder_token") {
		case "":
			syncreadtest.WriteData(w, map[string]any{"files": []any{}})
		case "fldNo":
			syncreadtest.WriteCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
		case "fldS":
			syncreadtest.WriteData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000017xxxxxxxxxxxx", "name": "In a shared folder", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000017xxxxxxxxxxxx", "modified_time": syncreadtest.Secs(syncreadtest.Now.Add(-400 * 24 * time.Hour))},
			}})
		default:
			t.Errorf("folder %q", r.URL.Query().Get("folder_token"))
		}
	})
	w0Start := syncreadtest.Now.Add(-docSearchWindow).Unix()
	w2At := syncreadtest.Now.Add(-75 * 24 * time.Hour).Unix()
	p.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("search body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.mu.Unlock()
		ws, we, mode := docSearchRange(t, body)
		page, _ := body["page_token"].(string)
		if p.onPage != nil {
			p.onPage(ws, we, page)
		}
		if p.fail != nil && p.fail(w, ws, we, page) {
			return
		}
		if mode == "creator" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		switch {
		case ws >= w0Start && we >= syncreadtest.Now.Unix() && we-ws <= int64(docSearchWindow/time.Second) && ws > syncreadtest.Now.Add(-2*time.Hour).Unix():
			// Narrow incremental window: only the recent edit.
			if page != "" {
				t.Errorf("unexpected incremental page %q", page)
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "dox000000000048xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000048xxxxxxxxxxxx", searchEdited),
			}})
		case ws == w0Start && page == "":
			syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "p2", "res_units": []any{
				searchUnitOf("DOC", "dox000000000048xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000048xxxxxxxxxxxx", searchEdited),
				searchUnitOf("DOC", "dox000000000025xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000025xxxxxxxxxxxx", syncreadtest.Now.Add(-200*24*time.Hour)),
			}})
		case ws == w0Start && page == "p2":
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitOf("WIKI", "wik000000000018xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000018xxxxxxxxxxxx", syncreadtest.Now.Add(-300*24*time.Hour)),
			}})
		case ws <= w2At && w2At <= we:
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "fldS", "FOLDER", "https://personal.example.test/drive/folder/fldS", syncreadtest.Now.Add(-24*time.Hour)),
				searchUnitOf("DOC", "fldNo", "FOLDER", "https://personal.example.test/drive/folder/fldNo", syncreadtest.Now.Add(-24*time.Hour)), // visible, not listable
			}})
		default:
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
		}
	})
	p.Data(metaPath, map[string]any{"metas": []any{personalMeta("doxW", "docx")}})
	p.Data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{"node_token": "wik000000000018xxxxxxxxxxxx", "obj_token": "doxW", "obj_type": "docx", "title": "Shared wiki page", "obj_edit_time": syncreadtest.Secs(syncreadtest.Now.Add(-300 * 24 * time.Hour))}})
	syncreadtest.DocxDoc(p.Open, "dox000000000048xxxxxxxxxxxx", 2, "shared body")
	syncreadtest.DocxDoc(p.Open, "dox000000000025xxxxxxxxxxxx", 3, "linked body")
	syncreadtest.DocxDoc(p.Open, "doxW", 5, "wiki body")
	syncreadtest.DocxDoc(p.Open, "dox000000000017xxxxxxxxxxxx", 1, "folder body")
	return p
}

func (p *searchPlatform) seen() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.bodies)
}

func searchCursor(t *testing.T, raw string) docSearchProgress {
	t.Helper()
	var prog docSearchProgress
	if err := json.Unmarshal([]byte(raw), &prog); err != nil {
		t.Fatalf("docs_search cursor %q: %v", raw, err)
	}
	return prog
}

// Documents shared with the owner (outside their own Drive, which is empty here) are found by open_time windowed
// document search across multiple windows: a docx, a wiki node (resolved to its obj_token) and a shared folder's
// documents. A document a message link already put in the knowledge base at the same revision is not read again or
// handed over: it only gains the doc_search source. The second pass queries only the incremental open_time window.
func TestDocSearchFindsSharedDocumentsAndDedupsLinkedOnes(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	idx := newMemIndex()
	linkRef := wire.SourceRef{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryMessage, SeenAt: syncreadtest.Now.Add(-time.Hour)}
	idx.recs[wire.KeyDoc+"dox000000000025xxxxxxxxxxxx"] = wire.IndexRecord{Key: wire.KeyDoc + "dox000000000025xxxxxxxxxxxx", Kind: recDoc, Revision: 3, BodyHash: hashOf("linked body"), Sources: []wire.SourceRef{linkRef}}

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	for tok, body := range map[string]string{"dox000000000048xxxxxxxxxxxx": "shared body", "doxW": "wiki body", "dox000000000017xxxxxxxxxxxx": "folder body"} {
		d, ok := docByKey(res.Docs, wire.KeyDoc+tok)
		if !ok || d.Body != body {
			t.Errorf("%s = %+v (docs %d)", tok, d, len(res.Docs))
			continue
		}
		if got := entries(d.Sources); !slices.Equal(got, []string{b.Key + "/doc_search"}) {
			t.Errorf("%s sources = %v", tok, got)
		}
	}
	if w, _ := docByKey(res.Docs, wire.KeyDoc+"doxW"); !slices.Equal(w.Aliases, []string{"wik000000000018xxxxxxxxxxxx"}) || w.URL != "https://tenant.feishu.cn/wiki/wik000000000018xxxxxxxxxxxx" {
		t.Errorf("wiki hit = %+v, want known by its node token", w)
	}
	if _, again := docByKey(res.Docs, wire.KeyDoc+"dox000000000025xxxxxxxxxxxx"); again {
		t.Error("a document the knowledge base holds at this revision was handed over again")
	}
	if n := p.Count("/open-apis/docx/v1/documents/dox000000000025xxxxxxxxxxxx/blocks"); n != 0 {
		t.Errorf("dox000000000025xxxxxxxxxxxx's body read %d times, want 0", n)
	}
	rec, _ := idx.get(wire.KeyDoc + "dox000000000025xxxxxxxxxxxx")
	if got := entries(rec.Sources); rec.Revision != 3 || !slices.Equal(got, []string{b.Key + "/doc_search", b.Key + "/message_link"}) {
		t.Errorf("dox000000000025xxxxxxxxxxxx record = rev %d sources %v", rec.Revision, got)
	}
	prog := searchCursor(t, res.Cursors[wire.ResDocSearch])
	if prog.Version != searchProgressV2 || !prog.Done || prog.Since != syncreadtest.Now.Unix() || prog.Newest != searchEdited.Unix() || prog.LastHits != 5 || prog.WindowsChecked == 0 || prog.ZeroRuns != 0 {
		t.Errorf("cursor = %+v", prog)
	}
	var sawActive, sawWidened, sawOpenMode, sawCreatorMode bool
	for _, body := range p.seen() {
		if body["query"] != "" || body["page_size"] != float64(docSearchPageSize) {
			t.Errorf("body = %v", body)
		}
		ws, we, mode := docSearchRange(t, body)
		span := we - ws
		if span > int64(docSearchEmptyWindow/time.Second) {
			t.Errorf("window wider than docSearchEmptyWindow: [%d, %d]", ws, we)
		}
		if span == int64(docSearchWindow/time.Second) {
			sawActive = true
		}
		if span == int64(docSearchEmptyWindow/time.Second) {
			sawWidened = true
		}
		if mode == "open_time" {
			sawOpenMode = true
		}
		if mode == "creator" {
			sawCreatorMode = true
		}
	}
	if !sawActive || !sawWidened || !sawOpenMode || !sawCreatorMode {
		t.Errorf("expected active/widened windows and open_time/creator phases, got active=%v widened=%v open=%v creator=%v", sawActive, sawWidened, sawOpenMode, sawCreatorMode)
	}

	// The later pass: incremental window [Since - editOverlap, now] across open_time + creator phases, without re-reading unchanged docs.
	n := len(p.seen())
	blocks := p.Count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks")
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %d documents, want none (nothing changed)", len(res.Docs))
	}
	if p.Count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks") != blocks {
		t.Error("an unchanged shared document was read again")
	}
	later := p.seen()[n:]
	if len(later) != 2 {
		t.Fatalf("second pass made %d searches, want 2 (open_time + creator_ids)", len(later))
	}
	for i, wantMode := range []string{"open_time", "creator"} {
		ws, we, mode := docSearchRange(t, later[i])
		if mode != wantMode || ws != syncreadtest.Now.Add(-editOverlap).Unix() || we != syncreadtest.Now.Unix() {
			t.Errorf("incremental[%d] = (%s [%d, %d]), want (%s [%d, %d])", i, mode, ws, we, wantMode, syncreadtest.Now.Add(-editOverlap).Unix(), syncreadtest.Now.Unix())
		}
	}
}

// A search the platform refuses (a missing scope) fails only its own resource: nothing it found counts and its cursor
// stays, so the next run searches from the same place. A rate limit is waited out and the pass goes on.
func TestDocSearchFailureKeepsTheCursorAndRateLimitIsWaitedOut(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	p.fail = func(w http.ResponseWriter, _, _ int64, page string) bool {
		if page == "p2" {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 99991679, "no search:docs:read")
			return true
		}
		return false
	}
	prev := map[string]string{wire.ResDocSearch: `{"v":2}`}
	res, err := s.Run(t.Context(), b, staticToken("tok"), prev, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != wire.ResDocSearch || res.Errors[0].Kind != wire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[wire.ResDocSearch]; moved {
		t.Errorf("a failed search moved its cursor: %v", res.Cursors)
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); ok {
		t.Error("what a failed search found was handed over")
	}

	limited := 0
	p.fail = func(w http.ResponseWriter, _, _ int64, page string) bool {
		if page == "" && limited == 0 {
			limited++
			w.Header().Set("Retry-After", "3")
			syncreadtest.WriteCode(w, http.StatusTooManyRequests, 99991400, "too many requests")
			return true
		}
		return false
	}
	res, err = s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("rate limited run: %v %+v", err, res.Errors)
	}
	if !slices.Contains(s.slept(), 3*time.Second) {
		t.Errorf("slept %v, want the 3 s Retry-After", s.slept())
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); !ok || !searchCursor(t, res.Cursors[wire.ResDocSearch]).Done {
		t.Errorf("after the wait: docs %d, cursor %q", len(res.Docs), res.Cursors[wire.ResDocSearch])
	}
}

// The first pass goes on across runs: a run whose budget ends keeps what it read and saves the window + page it
// stopped at; the next run asks for that page and does not read again what is held.
func TestDocSearchResumesWhereTheBudgetStopped(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	b.Budget = time.Minute
	p.onPage = func(_, _ int64, page string) {
		if page == "p2" {
			clk.Advance(2 * time.Minute)
		}
	}
	idx := newMemIndex()
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Error("a run that ran out of budget is not partial")
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); !ok {
		t.Fatal("what the first page read was dropped")
	}
	prog := searchCursor(t, res.Cursors[wire.ResDocSearch])
	if prog.Version != searchProgressV2 || prog.Done || prog.Page != "p2" || prog.WindowEnd != syncreadtest.Now.Unix() {
		t.Fatalf("cursor = %+v, want v2 window0 page p2", prog)
	}
	p.onPage = nil
	n := len(p.seen())
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if first := p.seen()[n]; first["page_token"] != "p2" {
		t.Errorf("second run began with %v, want page p2", first)
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"doxW"); !ok {
		t.Error("the rest of the pass was not read")
	}
	if c := p.Count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks"); c != 1 {
		t.Errorf("dox000000000048xxxxxxxxxxxx read %d times, want once", c)
	}
	if !searchCursor(t, res.Cursors[wire.ResDocSearch]).Done {
		t.Error("the pass did not finish")
	}
}

// When the budget runs out partway through an incremental doc_search page, what was already read is kept, the run is
// marked partial, and the docs_search cursor stays put so the next run picks up the skipped hits on that page.
func TestDocSearchIncrementalMidPageBudgetKeepsCursorAndMarksPartial(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	prevSince := syncreadtest.Now.Add(-10 * time.Hour)
	new1Edited := syncreadtest.Now.Add(-5 * time.Minute)
	new2Edited := syncreadtest.Now.Add(-5 * time.Hour)
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode != "open_time" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{
			searchUnitOf("DOC", "dox000000000034xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000034xxxxxxxxxxxx", new1Edited),
			searchUnitOf("DOC", "dox000000000035xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000035xxxxxxxxxxxx", new2Edited),
			searchUnitOf("DOC", "dox000000000040xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000040xxxxxxxxxxxx", syncreadtest.Now.Add(-30*24*time.Hour)),
		}})
	})
	syncreadtest.DocxDoc(f, "dox000000000034xxxxxxxxxxxx", 1, "first body")
	syncreadtest.DocxDoc(f, "dox000000000035xxxxxxxxxxxx", 1, "second body")
	syncreadtest.DocxDoc(f, "dox000000000040xxxxxxxxxxxx", 1, "old body")
	f.Handle("/open-apis/docx/v1/documents/dox000000000034xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		clk.Advance(2 * time.Minute) // exhaust budget after reading the first hit on the page
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "dox000000000034xxxxxxxxxxxx", "block_type": 1, "children": []string{"x"}},
			map[string]any{"block_id": "x", "parent_id": "dox000000000034xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": "first body"}}}}},
		}})
	})

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	b.Budget = time.Minute
	idx := newMemIndex()
	cursors := map[string]string{
		wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
		wire.ResDrive + fullSuffix: "1",
		wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
		wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("first run: %v %+v", err, res.Errors)
	}
	if !res.Partial {
		t.Fatal("incremental run that ran out of budget mid-page was not marked partial")
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000034xxxxxxxxxxxx"); !ok {
		t.Fatal("dox000000000034xxxxxxxxxxxx read before budget ran out was dropped")
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000035xxxxxxxxxxxx"); ok {
		t.Fatal("dox000000000035xxxxxxxxxxxx should not have been read after budget expired")
	}
	if raw, moved := res.Cursors[wire.ResDocSearch]; moved {
		t.Fatalf("docs_search cursor advanced past unread hits on mid-page budget exhaustion: %s", raw)
	}

	// Next run with fresh budget re-reads the page without re-fetching doxNew1, delivers doxNew2, and advances cursor.
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("second run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000035xxxxxxxxxxxx"); !ok || d.Body != "second body" {
		t.Fatalf("dox000000000035xxxxxxxxxxxx = %+v (ok=%v), want delivered on next run", d, ok)
	}
	if c := f.Count("/open-apis/docx/v1/documents/dox000000000034xxxxxxxxxxxx/blocks"); c != 1 {
		t.Errorf("dox000000000034xxxxxxxxxxxx blocks read %d times, want 1", c)
	}
	if prog := searchCursor(t, res.Cursors[wire.ResDocSearch]); !prog.Done || prog.Newest != new1Edited.Unix() || prog.LastHits != 3 {
		t.Errorf("cursor = %+v, want done with newest=%d last_hits=3", prog, new1Edited.Unix())
	}
}

// An incremental doc_search page whose units omit update_time/edit_time continues to subsequent pages cleanly.
func TestDocSearchIncrementalContinuesPastTimestampLessPage(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	prevSince := syncreadtest.Now.Add(-10 * time.Hour)
	page2Edited := syncreadtest.Now.Add(-5 * time.Minute)
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode != "open_time" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		page, _ := body["page_token"].(string)
		switch page {
		case "":
			syncreadtest.WriteData(w, map[string]any{
				"has_more":   true,
				"page_token": "inc2",
				"res_units": []any{
					map[string]any{
						"entity_type":       "DOC",
						"title_highlighted": "No Timestamp",
						"result_meta": map[string]any{
							"token":     "dox000000000038xxxxxxxxxxxx",
							"doc_types": "DOCX",
							"url":       "https://tenant.feishu.cn/docx/dox000000000038xxxxxxxxxxxx",
						},
					},
				},
			})
		case "inc2":
			syncreadtest.WriteData(w, map[string]any{
				"res_units": []any{
					searchUnitOf("DOC", "dox000000000047xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000047xxxxxxxxxxxx", page2Edited),
				},
			})
		default:
			t.Errorf("unexpected page_token %q", page)
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
		}
	})
	syncreadtest.DocxDoc(f, "dox000000000038xxxxxxxxxxxx", 1, "no time body")
	syncreadtest.DocxDoc(f, "dox000000000047xxxxxxxxxxxx", 1, "page two body")

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	cursors := map[string]string{
		wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
		wire.ResDrive + fullSuffix: "1",
		wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
		wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000047xxxxxxxxxxxx"); !ok || d.Body != "page two body" {
		t.Fatalf("dox000000000047xxxxxxxxxxxx = %+v (ok=%v), want delivered from page 2", d, ok)
	}
	if prog := searchCursor(t, res.Cursors[wire.ResDocSearch]); !prog.Done || prog.Newest != page2Edited.Unix() || prog.LastHits != 2 {
		t.Errorf("cursor = %+v, want done with newest=%d last_hits=2", prog, page2Edited.Unix())
	}
}

// A legacy v0 docs_search cursor (written before open_time windowing) automatically upgrades into a v2 time-windowed
// pass so bindings that previously got 0 or truncated results backfill cleanly.
func TestDocSearchLegacyCursorUpgradesToTimeWindowedPass(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	legacy := map[string]string{
		wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
		wire.ResDrive + fullSuffix: "1",
		wire.ResDocSearch:          fmt.Sprintf(`{"done":true,"newest":%d}`, syncreadtest.Now.Unix()),
		wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
	}
	res, err := s.Run(t.Context(), b, staticToken("tok"), legacy, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	if _, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000017xxxxxxxxxxxx"); !ok {
		t.Fatal("legacy cursor upgrade did not backfill historical window document dox000000000017xxxxxxxxxxxx")
	}
	if prog := searchCursor(t, res.Cursors[wire.ResDocSearch]); prog.Version != searchProgressV2 || !prog.Done {
		t.Fatalf("upgraded cursor = %+v", prog)
	}
}

// A binding whose first run read only the last 30 days (an older hub) has a Drive cursor but no complete walk: its
// next run walks the whole Drive and the wiki again, reading what is older and not held yet, and only then moves the
// cursors. After that a walk reads only recent edits.
func TestDriveAndWikiCatchUpBeforeTheirFirstCompleteWalk(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	idx := newMemIndex()
	// What the older hub's 30-day first run left: cursors at the newest edit, doxA and doxM held.
	cursors := map[string]string{"drive": syncreadtest.Secs(syncreadtest.Now.Add(-10 * time.Minute)), "wiki:sp1": syncreadtest.Secs(syncreadtest.Now.Add(-10 * time.Minute))}
	for tok, rev := range map[string]int64{"dox000000000004xxxxxxxxxxxx": 1, "doxM": 4} {
		idx.recs[wire.KeyDoc+tok] = wire.IndexRecord{Key: wire.KeyDoc + tok, Kind: recDoc, Revision: rev, BodyHash: "held"}
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("catch-up run: %v %+v", err, res.Errors)
	}
	if od, ok := docByKey(res.Docs, wire.KeyDoc+"old"); !ok || od.Body != "old body" {
		t.Fatalf("catch-up: old = %+v, want read", od)
	}
	for _, held := range []string{"dox000000000004xxxxxxxxxxxx", "doxM"} {
		if _, again := docByKey(res.Docs, wire.KeyDoc+held); again {
			t.Errorf("%s, held at its revision, was handed over again", held)
		}
	}
	if res.Cursors["drive:full"] != "1" || res.Cursors["wiki:sp1:full"] != "1" {
		t.Fatalf("cursors after the catch-up = %v", res.Cursors)
	}
	for k, v := range res.Cursors {
		cursors[k] = v
	}

	oldMeta := p.Count("/open-apis/docx/v1/documents/old")
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("later run: %v %+v", err, res.Errors)
	}
	if p.Count("/open-apis/docx/v1/documents/old") != oldMeta {
		t.Error("a walk after the complete one went back past its cursor")
	}
	if _, moved := res.Cursors["drive:full"]; moved {
		t.Errorf("the complete-walk mark was written again: %v", res.Cursors)
	}
}

// A Drive walk that fails part way moves neither its cursor nor the complete-walk mark: the next run walks it all
// again.
func TestDriveWalkFailureKeepsTheCatchUpPending(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	p.Handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("folder_token") == "fldF" {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"files": []any{
			map[string]any{"token": "fldF", "name": "Folder", "type": "folder", "url": "https://personal.example.test/drive/folder/fldF", "modified_time": syncreadtest.Secs(syncreadtest.Now)},
		}})
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Errors, func(e wire.ResourceError) bool { return e.Resource == wire.ResDrive }) {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, ok := res.Cursors["drive"]; ok {
		t.Errorf("a failed walk moved its cursor: %v", res.Cursors)
	}
	if _, ok := res.Cursors["drive:full"]; ok {
		t.Errorf("a failed walk marked itself complete: %v", res.Cursors)
	}
}

// When readWiki encounters large personal wiki spaces that exceed its budget share, readWiki stops partway without
// starving readDocSearch, readMinuteSearch, or readLinkedDocs, and unfinished spaces are prioritized ahead of
// already-walked spaces.
func TestWikiBudgetCapPreventsStarvingSearchAndLinkedDocs(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	var walked []string
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{
		map[string]any{"space_id": "spDone", "space_type": "person", "visibility": "private"},
		map[string]any{"space_id": "spSlow", "space_type": "my_library", "visibility": "private"},
	}})
	f.Handle("/open-apis/wiki/v2/spaces/spSlow/nodes", func(w http.ResponseWriter, _ *http.Request) {
		walked = append(walked, "spSlow")
		// Exhaust readWiki's 50% share (10m of 20m) but leave plenty of run budget for search and links.
		clk.Advance(11 * time.Minute)
		syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "more", "items": []any{}})
	})
	f.Handle("/open-apis/wiki/v2/spaces/spDone/nodes", func(w http.ResponseWriter, _ *http.Request) {
		walked = append(walked, "spDone")
		syncreadtest.WriteData(w, map[string]any{"items": []any{}})
	})
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, we, mode := docSearchRange(t, body)
		if mode == "open_time" && we >= syncreadtest.Now.Unix() && ws == syncreadtest.Now.Add(-docSearchWindow).Unix() {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "dox000000000005xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000005xxxxxxxxxxxx", searchEdited),
			}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
	})
	syncreadtest.DocxDoc(f, "dox000000000005xxxxxxxxxxxx", 1, "found despite slow wiki")

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	b.Budget = 20 * time.Minute
	cursors := map[string]string{
		wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
		wire.ResDrive + fullSuffix: "1",
		"wiki:spDone":              syncreadtest.Secs(syncreadtest.Now),
		"wiki:spDone" + fullSuffix: "1",
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}
	if !res.Partial {
		t.Fatal("expected partial run because readWiki hit its share")
	}
	if len(walked) == 0 || walked[0] != "spSlow" {
		t.Fatalf("walked order = %v, want unfinished spSlow prioritized before spDone", walked)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000005xxxxxxxxxxxx"); !ok || d.Body != "found despite slow wiki" {
		t.Fatalf("doc_search was starved by readWiki: docs=%+v", res.Docs)
	}
	if res.Cursors[wire.ResDocSearch] == "" || res.Cursors[wire.ResMinuteSearch] == "" {
		t.Fatalf("search cursors missing after slow wiki: %v", res.Cursors)
	}
}

// minutesPlatform lists minutes in bounded create_time windows across three phases:
//   - phase 0 (create_time only): obcnM40000000000 (visible/shared minute not in owner/participant) and obcnM10000000000
//   - phase 1 (owner_ids + create_time): obcnM10000000000 (page 1) and obcnM20000000000 (page 2, permission denied)
//   - phase 2 (participant_ids + create_time): obcnM10000000000 again and obcnM30000000000 (transcript export forbidden)
type minutesPlatform struct {
	*syncreadtest.Open
	mu     sync.Mutex
	bodies []map[string]any
	pages  []string
}

func newMinutesPlatform(t *testing.T, clk *syncreadtest.Clock) *minutesPlatform {
	p := &minutesPlatform{Open: syncreadtest.NewOpen(t, clk)}
	syncreadtest.EmptyDocs(p.Open)
	item := func(tok string) map[string]any {
		return map[string]any{"token": tok, "display_info": "<h>" + tok + "</h>", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/" + tok}}
	}
	w0Start := syncreadtest.Now.Add(-minuteSearchWindow).UTC().Format(time.RFC3339)
	p.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("minutes body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.pages = append(p.pages, r.URL.Query().Get("page_token"))
		p.mu.Unlock()
		if body["sorter"] != "create_time_desc" {
			t.Errorf("sorter = %v", body["sorter"])
		}
		filter, _ := body["filter"].(map[string]any)
		ct, _ := filter["create_time"].(map[string]any)
		if ct == nil || ct["start_time"] == "" || ct["end_time"] == "" {
			t.Errorf("minutes search missing bounded create_time: %v", filter)
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		inActiveWindow := ct["start_time"] == w0Start || ct["start_time"] == syncreadtest.Now.Add(-minuteSearchOverlap).UTC().Format(time.RFC3339)
		if !inActiveWindow {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		switch {
		case filter["owner_ids"] == nil && filter["participant_ids"] == nil:
			syncreadtest.WriteData(w, map[string]any{"items": []any{item("obcnM40000000000"), item("obcnM10000000000")}})
		case filter["owner_ids"] != nil && r.URL.Query().Get("page_token") == "":
			syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "o2", "items": []any{item("obcnM10000000000")}})
		case filter["owner_ids"] != nil:
			syncreadtest.WriteData(w, map[string]any{"items": []any{item("obcnM20000000000")}})
		case filter["participant_ids"] != nil:
			syncreadtest.WriteData(w, map[string]any{"items": []any{item("obcnM10000000000"), item("obcnM30000000000")}})
		default:
			t.Errorf("filter = %v", filter)
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		}
	})
	created := syncreadtest.Now.Add(-5 * 24 * time.Hour)
	for _, tok := range []string{"obcnM10000000000", "obcnM30000000000", "obcnM40000000000"} {
		p.Data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": syncreadtest.MsgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
	}
	p.Handle("/open-apis/minutes/v1/minutes/obcnM10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 1: hello\n"))
	})
	p.Handle("/open-apis/minutes/v1/minutes/obcnM40000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 2: shared minute\n"))
	})
	p.Handle("/open-apis/minutes/v1/minutes/obcnM30000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 2091005, "export not allowed")
	})
	p.Handle("/open-apis/minutes/v1/minutes/obcnM20000000000", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	return p
}

// Minutes are listed with bounded create_time windows across visible-window, owner_ids, and participant_ids phases,
// deduplicated per run so each minute is fetched once. Unreadable minutes keep their link/title and reason at
// revision 0. Subsequent passes query [Since - minuteSearchOverlap, now].
func TestMinuteSearchListsTheOwnersMinutesAndRecordsWhyOneIsUnreadable(t *testing.T) {
	clk := syncreadtest.NewClock()
	p := newMinutesPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.Open, "primary~a1", wire.TierDocs)
	idx := newMemIndex()

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m1, ok := docByKey(res.Docs, wire.KeyMinute+"obcnM10000000000")
	if !ok || m1.Body != "" || m1.Note != transcriptDisabled || m1.Kind != "meetings" || m1.Revision <= 0 {
		t.Fatalf("obcnM10000000000 = %+v", m1)
	}
	m4, ok := docByKey(res.Docs, wire.KeyMinute+"obcnM40000000000")
	if !ok || m4.Body != "" || m4.Note != transcriptDisabled || m4.Kind != "meetings" || m4.Revision <= 0 {
		t.Fatalf("obcnM40000000000 (time-window-only phase) = %+v", m4)
	}
	if got := entries(m1.Sources); !slices.Equal(got, []string{b.Key + "/minute_search"}) {
		t.Errorf("obcnM10000000000 sources = %v", got)
	}
	if n := p.Count("/open-apis/minutes/v1/minutes/obcnM10000000000"); n != 1 {
		t.Errorf("obcnM10000000000 read %d times, want once though listed across all three phases", n)
	}
	m2, ok := docByKey(res.Docs, wire.KeyMinute+"obcnM20000000000")
	if !ok || m2.Revision != 0 || !strings.HasPrefix(m2.Note, "unreadable: get minute") || m2.Title != "https://tenant.feishu.cn/minutes/obcnM20000000000" {
		t.Errorf("unreadable minute = %+v, want its link and the reason at revision 0", m2)
	}
	m3, ok := docByKey(res.Docs, wire.KeyMinute+"obcnM30000000000")
	if !ok || m3.Revision <= 0 || m3.Title != "Meeting obcnM30000000000" || m3.Body != "" || m3.Note != transcriptDisabled {
		t.Errorf("minute without its transcript = %+v", m3)
	}
	var prog minuteSearchProgress
	if err := json.Unmarshal([]byte(res.Cursors[wire.ResMinuteSearch]), &prog); err != nil || prog.Version != searchProgressV2 || !prog.Done || prog.Since != syncreadtest.Now.Unix() || prog.LastHits != 6 {
		t.Fatalf("cursor %q: %v", res.Cursors[wire.ResMinuteSearch], err)
	}
	for _, body := range p.bodies {
		filter := body["filter"].(map[string]any)
		ct, _ := filter["create_time"].(map[string]any)
		if ct == nil || ct["start_time"] == "" || ct["end_time"] == "" {
			t.Errorf("first pass filter missing bounded create_time = %v", filter)
		}
	}

	n := len(p.bodies)
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if len(p.bodies[n:]) == 0 {
		t.Fatal("second pass made no minute search requests")
	}
	for _, body := range p.bodies[n:] {
		ct, _ := body["filter"].(map[string]any)["create_time"].(map[string]any)
		if wantStart, wantEnd := syncreadtest.Now.Add(-minuteSearchOverlap).UTC().Format(time.RFC3339), syncreadtest.Now.UTC().Format(time.RFC3339); ct == nil || ct["start_time"] != wantStart || ct["end_time"] != wantEnd {
			t.Errorf("later pass create_time = %v, want [%s, %s]", ct, wantStart, wantEnd)
		}
	}
	if n := p.Count("/open-apis/minutes/v1/minutes/obcnM10000000000"); n != 1 {
		t.Errorf("a held minute was read again (%d)", n)
	}
	if n := p.Count("/open-apis/minutes/v1/minutes/obcnM20000000000"); n != 2 {
		t.Errorf("the unreadable minute was tried %d times, want again on the second run", n)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %+v, want nothing new", res.Docs)
	}
}

// A minutes listing that fails (a missing scope) keeps its cursor and fails only itself.
func TestMinuteSearchFailureKeepsTheCursor(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusBadRequest, 99991679, "no minutes:minutes.search:read")
	})
	s := newTestSyncer(t, clk)
	res, err := s.Run(t.Context(), binding(f, "primary~a1", wire.TierDocs), staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != wire.ResMinuteSearch || res.Errors[0].Kind != wire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[wire.ResMinuteSearch]; moved {
		t.Errorf("cursors = %v", res.Cursors)
	}
}

// A minute linked in a message that cannot be read is no longer skipped silently either.
func TestLinkedMinuteUnreadableIsKeptWithItsReason(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_a"}}})
	f.Data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_a", "ou_peer", "notes: https://tenant.feishu.cn/minutes/obcnX00000000000", syncreadtest.Now.Add(-time.Hour)),
	}})
	emptySearch(f)
	syncreadtest.EmptyDocs(f)
	f.Handle("/open-apis/minutes/v1/minutes/obcnX00000000000", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m, ok := docByKey(res.Docs, wire.KeyMinute+"obcnX00000000000")
	if !ok || m.Revision != 0 || !strings.Contains(m.Note, "permission denied") || !slices.Equal(entries(m.Sources), []string{b.Key + "/message_link"}) {
		t.Fatalf("linked unreadable minute = %+v", m)
	}
}

// A persisted minutes_search page_token rejected as expired or invalid (in either the first-pass backfill or a
// resumed incremental pass) is discarded and pagination restarts from page 1 of the current window and phase.
// Already-indexed minutes are skipped without re-fetching or duplicating writes, and the cursor advances cleanly.
func TestMinuteSearchRecoversFromExpiredPageToken(t *testing.T) {
	item := func(tok string) map[string]any {
		return map[string]any{"token": tok, "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/" + tok}}
	}
	t.Run("first_pass", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		w0Start := syncreadtest.Now.Add(-minuteSearchWindow).UTC().Format(time.RFC3339)
		var phase0Pages []string
		f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			filter, _ := body["filter"].(map[string]any)
			ct, _ := filter["create_time"].(map[string]any)
			if ct == nil || ct["start_time"] != w0Start || filter["owner_ids"] != nil || filter["participant_ids"] != nil {
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
				return
			}
			tok := r.URL.Query().Get("page_token")
			phase0Pages = append(phase0Pages, tok)
			switch tok {
			case "stale_tok":
				syncreadtest.WriteCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
			case "":
				syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "fresh_2", "items": []any{item("obcnOld000000000")}})
			case "fresh_2":
				syncreadtest.WriteData(w, map[string]any{"items": []any{item("obcnNew000000000")}})
			default:
				t.Errorf("unexpected page_token %q", tok)
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})
		created := syncreadtest.Now.Add(-2 * time.Hour)
		for _, tok := range []string{"obcnOld000000000", "obcnNew000000000"} {
			f.Data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": syncreadtest.MsgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
			f.Handle("/open-apis/minutes/v1/minutes/"+tok+"/transcript", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("Speaker: " + tok + "\n"))
			})
		}

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		idx := newMemIndex()
		idx.recs[wire.KeyMinute+"obcnOld000000000"] = wire.IndexRecord{
			Key:      wire.KeyMinute + "obcnOld000000000",
			Kind:     recMinute,
			Revision: created.Unix(),
			BodyHash: hashOf("Speaker: obcnOld000000000"),
			Sources:  []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryMinuteSearch, SeenAt: syncreadtest.Now.Add(-time.Hour)}},
		}
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version:    searchProgressV2,
			WindowEnd:  syncreadtest.Now.Unix(),
			Floor:      syncreadtest.Now.Add(-minuteSearchLookback).Unix(),
			Phase:      0,
			Page:       "stale_tok",
			WindowHits: 1,
			Started:    syncreadtest.Now.Unix(),
			PassHits:   1,
		})
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
			wire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"stale_tok", "", "fresh_2"}; !slices.Equal(phase0Pages, want) {
			t.Errorf("phase 0 page_tokens = %v, want %v", phase0Pages, want)
		}
		if c := f.Count("/open-apis/minutes/v1/minutes/obcnOld000000000"); c != 0 {
			t.Errorf("already-indexed obcnOld000000000 fetched %d times, want 0", c)
		}
		if _, dup := docByKey(res.Docs, wire.KeyMinute+"obcnOld000000000"); dup {
			t.Error("already-indexed obcnOld000000000 was handed over again")
		}
		if m, ok := docByKey(res.Docs, wire.KeyMinute+"obcnNew000000000"); !ok || m.Body != "" || m.Note != transcriptDisabled {
			t.Fatalf("obcnNew000000000 = %+v (ok=%v), want delivered after restart", m, ok)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[wire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Page != "" {
			t.Fatalf("cursor = %+v err=%v, want done with empty page", prog, err)
		}
	})

	t.Run("incremental_pass", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		prevSince := syncreadtest.Now.Add(-2 * time.Hour)
		resumedEnd := syncreadtest.Now.Add(-time.Hour)
		var phase0Pages []string
		f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			filter, _ := body["filter"].(map[string]any)
			if filter["owner_ids"] != nil || filter["participant_ids"] != nil {
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
				return
			}
			tok := r.URL.Query().Get("page_token")
			phase0Pages = append(phase0Pages, tok)
			switch tok {
			case "inc_stale":
				syncreadtest.WriteCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
			case "":
				syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "inc_fresh", "items": []any{item("obcnInc100000000")}})
			case "inc_fresh":
				syncreadtest.WriteData(w, map[string]any{"items": []any{item("obcnInc200000000")}})
			default:
				t.Errorf("unexpected incremental page_token %q", tok)
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})
		created := syncreadtest.Now.Add(-90 * time.Minute)
		for _, tok := range []string{"obcnInc100000000", "obcnInc200000000"} {
			f.Data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": syncreadtest.MsgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
			f.Handle("/open-apis/minutes/v1/minutes/"+tok+"/transcript", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("Speaker: " + tok + "\n"))
			})
		}

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		idx := newMemIndex()
		idx.recs[wire.KeyMinute+"obcnInc100000000"] = wire.IndexRecord{
			Key:      wire.KeyMinute + "obcnInc100000000",
			Kind:     recMinute,
			Revision: created.Unix(),
			BodyHash: hashOf("Speaker: obcnInc100000000"),
			Sources:  []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryMinuteSearch, SeenAt: resumedEnd}},
		}
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version: searchProgressV2,
			Done:    true,
			Since:   prevSince.Unix(),
			Started: resumedEnd.Unix(),
			Phase:   0,
			Page:    "inc_stale",
		})
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
			wire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("incremental run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"inc_stale", "", "inc_fresh"}; !slices.Equal(phase0Pages, want) {
			t.Errorf("incremental phase 0 page_tokens = %v, want %v", phase0Pages, want)
		}
		if c := f.Count("/open-apis/minutes/v1/minutes/obcnInc100000000"); c != 0 {
			t.Errorf("already-indexed obcnInc100000000 fetched %d times, want 0", c)
		}
		if m, ok := docByKey(res.Docs, wire.KeyMinute+"obcnInc200000000"); !ok || m.Body != "" || m.Note != transcriptDisabled {
			t.Fatalf("obcnInc200000000 = %+v (ok=%v), want delivered", m, ok)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[wire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Page != "" || prog.Started != 0 || prog.Since != resumedEnd.Unix() {
			t.Fatalf("incremental cursor = %+v err=%v", prog, err)
		}
	})
}

// A persisted docs_search page_token rejected as expired/invalid (including via OpenAPI v2 error.field_violations)
// is discarded and pagination restarts from page 1 of the current window and phase without duplicating indexed docs.
// If budget expires right after clearing the stale token, the cleared cursor is still saved as partial.
func TestDocSearchRecoversFromExpiredPageToken(t *testing.T) {
	t.Run("field_violations_restart", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		w0Start := syncreadtest.Now.Add(-docSearchWindow).Unix()
		var openPages []string
		f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, _, mode := docSearchRange(t, body)
			if mode != "open_time" || ws != w0Start {
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
				return
			}
			page, _ := body["page_token"].(string)
			openPages = append(openPages, page)
			switch page {
			case "stale_doc_tok":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99992402,
					"msg":  "field validation failed",
					"error": map[string]any{
						"field_violations": []any{
							map[string]any{"field": "page_token", "description": "page_token is expired", "value": "secret_should_not_appear"},
						},
					},
				})
			case "":
				syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "fresh_doc_2", "res_units": []any{
					searchUnitOf("DOC", "dox000000000022xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000022xxxxxxxxxxxx", searchEdited),
				}})
			case "fresh_doc_2":
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000021xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000021xxxxxxxxxxxx", searchEdited),
				}})
			default:
				t.Errorf("unexpected docs page_token %q", page)
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			}
		})
		syncreadtest.DocxDoc(f, "dox000000000022xxxxxxxxxxxx", 2, "held body")
		syncreadtest.DocxDoc(f, "dox000000000021xxxxxxxxxxxx", 1, "fresh body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		idx := newMemIndex()
		idx.recs[wire.KeyDoc+"dox000000000022xxxxxxxxxxxx"] = wire.IndexRecord{
			Key:      wire.KeyDoc + "dox000000000022xxxxxxxxxxxx",
			Kind:     recDoc,
			Revision: 2,
			BodyHash: hashOf("held body"),
			Sources:  []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryDocSearch, SeenAt: syncreadtest.Now.Add(-time.Hour)}},
		}
		staleCursor, _ := json.Marshal(docSearchProgress{
			Version:    searchProgressV2,
			WindowEnd:  syncreadtest.Now.Unix(),
			Floor:      syncreadtest.Now.Add(-docSearchMaxLookback).Unix(),
			Phase:      0,
			Page:       "stale_doc_tok",
			WindowHits: 1,
			Started:    syncreadtest.Now.Unix(),
			PassHits:   1,
		})
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          string(staleCursor),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"stale_doc_tok", "", "fresh_doc_2"}; !slices.Equal(openPages, want) {
			t.Errorf("doc_search page_tokens = %v, want %v", openPages, want)
		}
		if c := f.Count("/open-apis/docx/v1/documents/dox000000000022xxxxxxxxxxxx/blocks"); c != 0 {
			t.Errorf("already-indexed dox000000000022xxxxxxxxxxxx blocks read %d times, want 0", c)
		}
		if _, dup := docByKey(res.Docs, wire.KeyDoc+"dox000000000022xxxxxxxxxxxx"); dup {
			t.Error("already-indexed dox000000000022xxxxxxxxxxxx was handed over again")
		}
		if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000021xxxxxxxxxxxx"); !ok || d.Body != "fresh body" {
			t.Fatalf("dox000000000021xxxxxxxxxxxx = %+v (ok=%v), want delivered", d, ok)
		}
		if prog := searchCursor(t, res.Cursors[wire.ResDocSearch]); !prog.Done || prog.Page != "" {
			t.Fatalf("cursor = %+v, want done with empty page", prog)
		}
	})

	t.Run("budget_exhausted_after_clearing_stale_token", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if page, _ := body["page_token"].(string); page == "stale_doc_tok" {
				clk.Advance(2 * time.Minute)
				syncreadtest.WriteCode(w, http.StatusBadRequest, 10003, "page_token is invalid or expired, please start a new search")
				return
			}
			t.Errorf("unexpected retry after budget expired: %v", body)
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		b.Budget = time.Minute
		staleCursor, _ := json.Marshal(docSearchProgress{
			Version:   searchProgressV2,
			WindowEnd: syncreadtest.Now.Unix(),
			Floor:     syncreadtest.Now.Add(-docSearchMaxLookback).Unix(),
			Phase:     0,
			Page:      "stale_doc_tok",
			Started:   syncreadtest.Now.Unix(),
		})
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          string(staleCursor),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil || len(res.Errors) != 0 || !res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		prog := searchCursor(t, res.Cursors[wire.ResDocSearch])
		if prog.Done || prog.Page != "" || prog.WindowEnd != syncreadtest.Now.Unix() {
			t.Fatalf("cursor = %+v, want page cleared while keeping current window", prog)
		}
	})
}

// If the platform keeps rejecting fresh page_tokens within the same window/phase, both minutes_search and docs_search
// restart at most once and then fail cleanly instead of looping indefinitely.
func TestSearchStalePageTokenRestartsAtMostOncePerPhase(t *testing.T) {
	t.Run("minutes_search", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		var seenPages []string
		f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			tok := r.URL.Query().Get("page_token")
			seenPages = append(seenPages, tok)
			if tok != "" {
				syncreadtest.WriteCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
				return
			}
			syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "always_bad", "items": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version:   searchProgressV2,
			WindowEnd: syncreadtest.Now.Unix(),
			Floor:     syncreadtest.Now.Add(-minuteSearchLookback).Unix(),
			Phase:     0,
			Page:      "stale_tok",
			Started:   syncreadtest.Now.Unix(),
		})
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
			wire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"stale_tok", "", "always_bad"}; !slices.Equal(seenPages, want) {
			t.Errorf("minutes page_tokens = %v, want %v", seenPages, want)
		}
		if len(res.Errors) != 1 || res.Errors[0].Resource != wire.ResMinuteSearch || res.Errors[0].Kind != wire.ErrKindOther {
			t.Fatalf("errors = %+v, want single minutes_search other error", res.Errors)
		}
	})

	t.Run("docs_search_incremental", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		var seenPages []string
		f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			page, _ := body["page_token"].(string)
			seenPages = append(seenPages, page)
			if page != "" {
				syncreadtest.WriteCode(w, http.StatusBadRequest, 10003, "invalid page_token")
				return
			}
			syncreadtest.WriteData(w, map[string]any{"has_more": true, "page_token": "always_bad", "res_units": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Add(-time.Hour).Unix()),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"", "always_bad", "", "always_bad"}; !slices.Equal(seenPages, want) {
			t.Errorf("docs incremental page_tokens = %v, want %v", seenPages, want)
		}
		if len(res.Errors) != 1 || res.Errors[0].Resource != wire.ResDocSearch || res.Errors[0].Kind != wire.ErrKindOther {
			t.Fatalf("errors = %+v, want single docs_search other error", res.Errors)
		}
	})
}

func TestIsStalePageTokenError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"minutes_expired_msg", &wire.Error{Kind: wire.ErrKindOther, Msg: "page_token is invalid or expired, please start a new search"}, true},
		{"field_violation_msg", &wire.Error{Kind: wire.ErrKindOther, Msg: "field validation failed (page_token: page_token is expired)"}, true},
		{"space_page_token", &wire.Error{Kind: wire.ErrKindOther, Msg: "invalid page token"}, true},
		{"auth_kind_ignored", &wire.Error{Kind: wire.ErrKindAuth, Msg: "page_token expired"}, false},
		{"scope_kind_ignored", &wire.Error{Kind: wire.ErrKindScope, Msg: "page_token invalid"}, false},
		{"rate_limit_ignored", &wire.Error{Kind: wire.ErrKindRateLimited, Msg: "page_token expired"}, false},
		{"unrelated_other", &wire.Error{Kind: wire.ErrKindOther, Msg: "invalid filter parameter"}, false},
		{"nil_error", nil, false},
	}
	for _, tc := range cases {
		if got := isStalePageTokenError(tc.err); got != tc.want {
			t.Errorf("%s: isStalePageTokenError(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
	if got := errorEnvelopeDetail(json.RawMessage(`{"field_violations":[{"field":"page_token","description":"invalid","value":"tok_secret"}]}`)); got != "page_token: invalid" {
		t.Errorf("errorEnvelopeDetail = %q, want %q", got, "page_token: invalid")
	}
}

// When an incremental doc_search pass hits docSearchIncPages (either mid-phase 0 or right as phase 0 finishes before
// phase 1 starts), it marks the run partial, preserves Since, and saves resumable cursor state so the next run picks
// up the remaining open_time pages and the creator_ids phase without permanently skipping documents.
func TestDocSearchIncrementalPageCapMarksPartialAndResumes(t *testing.T) {
	t.Run("phase0_overflow_resumes_page_and_creator_phase", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		prevSince := syncreadtest.Now.Add(-10 * time.Hour)
		overflowEdited := syncreadtest.Now.Add(-3 * time.Minute)
		createdEdited := syncreadtest.Now.Add(-2 * time.Minute)
		totalOpenPages := docSearchIncPages + 1
		var seen []string
		f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, we, mode := docSearchRange(t, body)
			page, _ := body["page_token"].(string)
			seen = append(seen, fmt.Sprintf("%s:%d..%d:%s", mode, ws, we, page))
			if mode == "creator" {
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", createdEdited),
				}})
				return
			}
			idx := 1
			if page != "" {
				_, _ = fmt.Sscanf(page, "p%d", &idx)
			}
			tok := fmt.Sprintf("doxP%d", idx)
			edited := syncreadtest.Now.Add(-time.Duration(idx) * time.Minute)
			if idx == totalOpenPages {
				tok = "doxOverflow"
				edited = overflowEdited
			}
			resp := map[string]any{"res_units": []any{
				searchUnitOf("DOC", tok, "DOCX", "https://tenant.feishu.cn/docx/"+tok, edited),
			}}
			if idx < totalOpenPages {
				resp["has_more"] = true
				resp["page_token"] = fmt.Sprintf("p%d", idx+1)
			}
			syncreadtest.WriteData(w, resp)
		})
		for i := 1; i < totalOpenPages; i++ {
			syncreadtest.DocxDoc(f, fmt.Sprintf("doxP%d", i), 1, fmt.Sprintf("body %d", i))
		}
		syncreadtest.DocxDoc(f, "doxOverflow", 1, "overflow body")
		syncreadtest.DocxDoc(f, "dox000000000009xxxxxxxxxxxx", 1, "created body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		idx := newMemIndex()
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 hitting docSearchIncPages was not marked partial")
		}
		if _, ok := docByKey(res1.Docs, wire.KeyDoc+"doxOverflow"); ok {
			t.Fatal("doxOverflow should not have been fetched in run 1")
		}
		if _, ok := docByKey(res1.Docs, wire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); ok {
			t.Fatal("dox000000000009xxxxxxxxxxxx should not have been fetched in run 1")
		}
		prog1 := searchCursor(t, res1.Cursors[wire.ResDocSearch])
		if !prog1.Done || prog1.Since != prevSince.Unix() || prog1.Started != syncreadtest.Now.Unix() || prog1.Phase != 0 || prog1.Page != fmt.Sprintf("p%d", totalOpenPages) {
			t.Fatalf("run 1 cursor = %+v, want done=true since=%d started=%d phase=0 page=p%d", prog1, prevSince.Unix(), syncreadtest.Now.Unix(), totalOpenPages)
		}

		// Run 2 resumes the exact same window from p26 and then completes phase 1 before advancing Since.
		clk.Advance(5 * time.Minute)
		seenBeforeRun2 := len(seen)
		res2, err := s.Run(t.Context(), b, staticToken("tok"), res1.Cursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if d, ok := docByKey(res2.Docs, wire.KeyDoc+"doxOverflow"); !ok || d.Body != "overflow body" {
			t.Fatalf("doxOverflow = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		if d, ok := docByKey(res2.Docs, wire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); !ok || d.Body != "created body" {
			t.Fatalf("dox000000000009xxxxxxxxxxxx = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		wantWindow := fmt.Sprintf("%d..%d", prevSince.Add(-editOverlap).Unix(), syncreadtest.Now.Unix())
		wantRun2 := []string{
			fmt.Sprintf("open_time:%s:p%d", wantWindow, totalOpenPages),
			fmt.Sprintf("creator:%s:", wantWindow),
		}
		if gotRun2 := seen[seenBeforeRun2:]; !slices.Equal(gotRun2, wantRun2) {
			t.Fatalf("run 2 searches = %v, want %v", gotRun2, wantRun2)
		}
		prog2 := searchCursor(t, res2.Cursors[wire.ResDocSearch])
		if !prog2.Done || prog2.Since != syncreadtest.Now.Unix() || prog2.Started != 0 || prog2.Phase != 0 || prog2.Page != "" || prog2.LastHits != totalOpenPages+1 {
			t.Fatalf("run 2 cursor = %+v, want completed since=%d last_hits=%d", prog2, syncreadtest.Now.Unix(), totalOpenPages+1)
		}
	})

	t.Run("phase0_exact_cap_resumes_creator_phase", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		prevSince := syncreadtest.Now.Add(-10 * time.Hour)
		createdEdited := syncreadtest.Now.Add(-2 * time.Minute)
		var seen []string
		f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, we, mode := docSearchRange(t, body)
			page, _ := body["page_token"].(string)
			seen = append(seen, fmt.Sprintf("%s:%d..%d:%s", mode, ws, we, page))
			if mode == "creator" {
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", createdEdited),
				}})
				return
			}
			idx := 1
			if page != "" {
				_, _ = fmt.Sscanf(page, "p%d", &idx)
			}
			tok := fmt.Sprintf("doxExact%d", idx)
			resp := map[string]any{"res_units": []any{
				searchUnitOf("DOC", tok, "DOCX", "https://tenant.feishu.cn/docx/"+tok, syncreadtest.Now.Add(-time.Duration(idx)*time.Minute)),
			}}
			if idx < docSearchIncPages {
				resp["has_more"] = true
				resp["page_token"] = fmt.Sprintf("p%d", idx+1)
			}
			syncreadtest.WriteData(w, resp)
		})
		for i := 1; i <= docSearchIncPages; i++ {
			syncreadtest.DocxDoc(f, fmt.Sprintf("doxExact%d", i), 1, fmt.Sprintf("exact body %d", i))
		}
		syncreadtest.DocxDoc(f, "dox000000000009xxxxxxxxxxxx", 1, "created body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		idx := newMemIndex()
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, syncreadtest.Now.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 ending phase 0 right at docSearchIncPages was not marked partial")
		}
		prog1 := searchCursor(t, res1.Cursors[wire.ResDocSearch])
		if !prog1.Done || prog1.Since != prevSince.Unix() || prog1.Started != syncreadtest.Now.Unix() || prog1.Phase != 1 || prog1.Page != "" {
			t.Fatalf("run 1 cursor = %+v, want done=true since=%d started=%d phase=1 page=''", prog1, prevSince.Unix(), syncreadtest.Now.Unix())
		}

		clk.Advance(5 * time.Minute)
		seenBeforeRun2 := len(seen)
		res2, err := s.Run(t.Context(), b, staticToken("tok"), res1.Cursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if d, ok := docByKey(res2.Docs, wire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); !ok || d.Body != "created body" {
			t.Fatalf("dox000000000009xxxxxxxxxxxx = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		wantWindow := fmt.Sprintf("%d..%d", prevSince.Add(-editOverlap).Unix(), syncreadtest.Now.Unix())
		wantRun2 := []string{fmt.Sprintf("creator:%s:", wantWindow)}
		if gotRun2 := seen[seenBeforeRun2:]; !slices.Equal(gotRun2, wantRun2) {
			t.Fatalf("run 2 searches = %v, want %v", gotRun2, wantRun2)
		}
		prog2 := searchCursor(t, res2.Cursors[wire.ResDocSearch])
		if !prog2.Done || prog2.Since != syncreadtest.Now.Unix() || prog2.Started != 0 || prog2.Phase != 0 || prog2.Page != "" || prog2.LastHits != docSearchIncPages+1 {
			t.Fatalf("run 2 cursor = %+v, want completed since=%d last_hits=%d", prog2, syncreadtest.Now.Unix(), docSearchIncPages+1)
		}
	})
}

func TestMinuteSearchIncrementalMidPageBudgetDoesNotPinCursor(t *testing.T) {
	t.Run("mid-page-0 budget exhaustion leaves cursor unpinned so next run advances end_time", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		prevSince := syncreadtest.Now.Add(-10 * time.Hour)
		var endTimes []string
		f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if filter, ok := body["filter"].(map[string]any); ok {
				if ct, ok := filter["create_time"].(map[string]any); ok {
					if endStr, ok := ct["end_time"].(string); ok {
						endTimes = append(endTimes, endStr)
					}
				}
			}
			syncreadtest.WriteData(w, map[string]any{"items": []any{
				map[string]any{"token": "obcnB10000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnB10000000000"}},
				map[string]any{"token": "obcnB20000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnB20000000000"}},
			}})
		})
		for _, tok := range []string{"obcnB10000000000", "obcnB20000000000"} {
			tok := tok
			f.Handle("/open-apis/minutes/v1/minutes/"+tok, func(w http.ResponseWriter, _ *http.Request) {
				if tok == "obcnB10000000000" {
					clk.Advance(2 * time.Minute) // exhaust budget mid-page-0 after first hit
				}
				syncreadtest.WriteData(w, map[string]any{"minute": map[string]any{
					"title": "Meeting " + tok, "create_time": fmt.Sprintf("%d", syncreadtest.Now.Add(-time.Hour).UnixMilli()),
					"url": "https://tenant.feishu.cn/minutes/" + tok,
				}})
			})
		}
		f.Handle("/open-apis/minutes/v1/minutes/obcnB10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
			t.Error("unexpected transcript request")
		})
		f.Handle("/open-apis/minutes/v1/minutes/obcnB20000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("Speaker 2: second minute\n"))
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		b.Budget = time.Minute
		idx := newMemIndex()
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, syncreadtest.Now.Unix(), syncreadtest.Now.Unix()),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, prevSince.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 exhausting budget mid-page-0 was not marked partial")
		}
		if _, ok := docByKey(res1.Docs, wire.KeyMinute+"obcnB10000000000"); !ok {
			t.Fatal("obcnB10000000000 read before budget ran out was dropped")
		}
		if _, ok := docByKey(res1.Docs, wire.KeyMinute+"obcnB20000000000"); ok {
			t.Fatal("obcnB20000000000 should not have been read after budget expired")
		}
		if raw, moved := res1.Cursors[wire.ResMinuteSearch]; moved {
			t.Fatalf("minutes_search cursor was pinned on mid-page-0 budget exhaustion: %s", raw)
		}

		// Merge moved cursors and run again 3 hours later: the window end must advance to the new run start.
		nextCursors := map[string]string{}
		for k, v := range cursors {
			nextCursors[k] = v
		}
		for k, v := range res1.Cursors {
			nextCursors[k] = v
		}
		clk.Set(syncreadtest.Now.Add(3 * time.Hour))
		laterStart := clk.Now()
		endTimes = nil
		b.Budget = 0
		res2, err := s.Run(t.Context(), b, staticToken("tok"), nextCursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if len(endTimes) == 0 {
			t.Fatal("run 2 made no minute search requests")
		}
		wantEnd := laterStart.UTC().Format(time.RFC3339)
		if endTimes[0] != wantEnd {
			t.Fatalf("run 2 end_time = %q, want %q (not pinned to aborted run)", endTimes[0], wantEnd)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res2.Cursors[wire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Since != laterStart.Unix() {
			t.Fatalf("run 2 cursor = %q (%+v), want done with since=%d", res2.Cursors[wire.ResMinuteSearch], prog, laterStart.Unix())
		}
	})

	t.Run("clock behind Since clamps Started to winStart", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		syncreadtest.EmptyDocs(f)
		f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		})

		futureSince := syncreadtest.Now.Add(48 * time.Hour)
		wantMinSince := futureSince.Add(-minuteSearchOverlap).Unix()
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierDocs)
		cursors := map[string]string{
			wire.ResDrive:              syncreadtest.Secs(syncreadtest.Now),
			wire.ResDrive + fullSuffix: "1",
			wire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, syncreadtest.Now.Unix(), syncreadtest.Now.Unix()),
			wire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, futureSince.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[wire.ResMinuteSearch]), &prog); err != nil {
			t.Fatalf("decode cursor %q: %v", res.Cursors[wire.ResMinuteSearch], err)
		}
		if prog.Since != wantMinSince {
			t.Fatalf("prog.Since = %d, want clamped %d (not moved back to %d)", prog.Since, wantMinSince, syncreadtest.Now.Unix())
		}
	})
}

// A 0-hit doc_search or minute_search pass records explicit telemetry in its cursor (last_hits=0, windows_checked,
// zero_runs incrementing across runs).
func TestSearchZeroHitsLeaveVisibleCursor(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("first run: %v %+v", err, res.Errors)
	}
	dp := searchCursor(t, res.Cursors[wire.ResDocSearch])
	if !dp.Done || dp.LastHits != 0 || dp.WindowsChecked != docSearchEmptyStop || dp.ZeroRuns != 1 || dp.LastRunAt != syncreadtest.Now.Unix() {
		t.Fatalf("docs_search zero-hit cursor = %+v", dp)
	}
	var mp minuteSearchProgress
	if err := json.Unmarshal([]byte(res.Cursors[wire.ResMinuteSearch]), &mp); err != nil || !mp.Done || mp.LastHits != 0 || mp.WindowsChecked != minuteSearchEmpty || mp.ZeroRuns != 1 {
		t.Fatalf("minutes_search zero-hit cursor = %+v err=%v", mp, err)
	}

	// Second 0-hit run increments ZeroRuns to 2 and checks 1 incremental window.
	clk.Advance(time.Hour)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), res.Cursors, newMemIndex())
	if err != nil || len(res2.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res2.Errors)
	}
	dp2 := searchCursor(t, res2.Cursors[wire.ResDocSearch])
	if dp2.ZeroRuns != 2 || dp2.WindowsChecked != 1 || dp2.LastHits != 0 {
		t.Fatalf("second docs_search cursor = %+v", dp2)
	}
}
