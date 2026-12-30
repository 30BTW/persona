package syncread

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// When readLinkedDocs runs out of budget partway through (res.Partial == true) after chat cursors have already
// advanced, unfinished links are persisted in links_queue and drained on the next run (including ModeIM with zero new
// messages). The same applies if an earlier step (such as readDrive) exhausts budget before readLinkedDocs even runs.
func TestPendingLinkedDocsResumeAcrossBudgetTruncationAndModeIM(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Budget = 5 * time.Minute
	idx := newMemIndex()

	edited := syncreadtest.Secs(syncreadtest.Now.Add(-5 * time.Minute))
	var messagesServed atomic.Bool
	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_1", "name": "Team", "chat_mode": "group"},
	}})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if messagesServed.Swap(true) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			textMsg("om_1", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000041xxxxxxxxxxxx", syncreadtest.Now.Add(-10*24*time.Hour)),
			textMsg("om_2", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000042xxxxxxxxxxxx", syncreadtest.Now.Add(-5*24*time.Hour)),
			textMsg("om_3", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000032xxxxxxxxxxxx", syncreadtest.Now.Add(-2*time.Hour)),
			textMsg("om_4", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000033xxxxxxxxxxxx", syncreadtest.Now.Add(-10*time.Minute)),
		}})
	})
	emptySearch(f)
	syncreadtest.EmptyDocs(f)

	allTokens := []string{"dox000000000041xxxxxxxxxxxx", "dox000000000042xxxxxxxxxxxx", "dox000000000032xxxxxxxxxxxx", "dox000000000033xxxxxxxxxxxx"}
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequestDocs []struct {
				DocToken string `json:"doc_token"`
			} `json:"request_docs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var metas []any
		for _, rd := range body.RequestDocs {
			metas = append(metas, map[string]any{
				"doc_token":          rd.DocToken,
				"doc_type":           "docx",
				"title":              "Title " + rd.DocToken,
				"latest_modify_time": edited,
				"url":                "https://my.feishu.cn/docx/" + rd.DocToken,
			})
		}
		syncreadtest.WriteData(w, map[string]any{"metas": metas})
	})

	var orderMu sync.Mutex
	var fetchOrder []string
	var run1DocsFetched atomic.Int32
	for _, tok := range allTokens {
		tok := tok
		f.Handle("/open-apis/docx/v1/documents/"+tok, func(w http.ResponseWriter, _ *http.Request) {
			orderMu.Lock()
			fetchOrder = append(fetchOrder, tok)
			orderMu.Unlock()
			syncreadtest.WriteData(w, map[string]any{"document": map[string]any{"revision_id": 2, "title": "Title " + tok}})
		})
		f.Handle("/open-apis/docx/v1/documents/"+tok+"/blocks", func(w http.ResponseWriter, _ *http.Request) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{
				map[string]any{"block_id": tok, "block_type": 1, "children": []string{"p1"}},
				map[string]any{"block_id": "p1", "parent_id": tok, "block_type": 2, "text": map[string]any{"elements": []any{
					map[string]any{"text_run": map[string]any{"content": "body " + tok}},
				}}},
			}})
			// Exhaust Run 1 budget right after the 2nd doc is fetched.
			if run1DocsFetched.Add(1) == 2 {
				clk.Advance(6 * time.Minute)
			}
		})
	}

	// Run 1: ModeFull fetches the 2 newest links (doxNew, doxMid) and stops on budget; im:oc_1 cursor already moved.
	res1, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res1.Partial {
		t.Fatalf("run 1 should be partial when readLinkedDocs hits budget")
	}
	if res1.Cursors["im:oc_1"] == "" {
		t.Fatalf("im:oc_1 cursor did not advance: %v", res1.Cursors)
	}
	if len(res1.Docs) != 2 {
		t.Fatalf("run 1 docs = %+v, want 2 newest docs", res1.Docs)
	}
	if _, ok := docByKey(res1.Docs, wire.KeyDoc+"dox000000000033xxxxxxxxxxxx"); !ok {
		t.Fatalf("run 1 missing dox000000000033xxxxxxxxxxxx: %+v", res1.Docs)
	}
	if _, ok := docByKey(res1.Docs, wire.KeyDoc+"dox000000000032xxxxxxxxxxxx"); !ok {
		t.Fatalf("run 1 missing dox000000000032xxxxxxxxxxxx: %+v", res1.Docs)
	}
	qRaw := res1.Cursors[wire.PendingLinksCursor]
	st := parsePendingLinksState(qRaw)
	if len(st.Items) != 2 || st.Items[0].Token != "dox000000000042xxxxxxxxxxxx" || st.Items[1].Token != "dox000000000041xxxxxxxxxxxx" {
		t.Fatalf("persisted links_queue after run 1 = %+v, want [dox000000000042xxxxxxxxxxxx, dox000000000041xxxxxxxxxxxx]", st.Items)
	}

	// Run 2 (ModeIM, 15 minutes later): zero new messages arrive, yet ModeIM resumes and drains links_queue in
	// newest-first order (doxOld2 then doxOld1) without calling Drive/Wiki.
	clk.Advance(15 * time.Minute)
	bIM := b
	bIM.Mode = wire.ModeIM
	bIM.Budget = 5 * time.Minute
	driveBefore := f.Count("/open-apis/drive/v1/files")
	wikiBefore := f.Count("/open-apis/wiki/v2/spaces")

	res2, err := s.Run(t.Context(), bIM, staticToken("tok"), res1.Cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Partial {
		t.Fatalf("run 2 should finish draining links_queue without partial")
	}
	if len(res2.Docs) != 2 {
		t.Fatalf("run 2 docs = %+v, want 2 remaining docs", res2.Docs)
	}
	if _, ok := docByKey(res2.Docs, wire.KeyDoc+"dox000000000042xxxxxxxxxxxx"); !ok {
		t.Fatalf("run 2 missing dox000000000042xxxxxxxxxxxx: %+v", res2.Docs)
	}
	if _, ok := docByKey(res2.Docs, wire.KeyDoc+"dox000000000041xxxxxxxxxxxx"); !ok {
		t.Fatalf("run 2 missing dox000000000041xxxxxxxxxxxx: %+v", res2.Docs)
	}
	if res2.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("run 2 links_queue = %q, want cleared \"{}\"", res2.Cursors[wire.PendingLinksCursor])
	}
	if f.Count("/open-apis/drive/v1/files") != driveBefore || f.Count("/open-apis/wiki/v2/spaces") != wikiBefore {
		t.Fatalf("ModeIM unexpectedly walked Drive or Wiki")
	}

	orderMu.Lock()
	gotOrder := slices.Clone(fetchOrder)
	orderMu.Unlock()
	if want := []string{"dox000000000033xxxxxxxxxxxx", "dox000000000032xxxxxxxxxxxx", "dox000000000042xxxxxxxxxxxx", "dox000000000041xxxxxxxxxxxx"}; !slices.Equal(gotOrder, want) {
		t.Fatalf("fetch order = %v, want %v (newest first)", gotOrder, want)
	}
}

// Even if ModeFull runs out of budget in readDrive before readLinkedDocs starts, links discovered in committed chat
// messages are still persisted into links_queue during finish() and drained on the next ModeIM run.
func TestPendingLinkedDocsPersistedWhenBudgetExhaustedBeforeReadLinkedDocs(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Budget = 5 * time.Minute
	idx := newMemIndex()

	var served atomic.Bool
	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if served.Swap(true) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			textMsg("om_1", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000049xxxxxxxxxxxx", syncreadtest.Now.Add(-5*time.Minute)),
		}})
	})
	var burned atomic.Bool
	f.Handle("/open-apis/search/v2/message", func(w http.ResponseWriter, _ *http.Request) {
		// Burn budget during Run 1's message search (after the chats) so readLinkedDocs never even runs in Run 1.
		if !burned.Swap(true) {
			clk.Advance(10 * time.Minute)
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{}})
	})
	f.Data("/open-apis/drive/v1/files", map[string]any{"files": []any{}})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	f.Data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{
		map[string]any{"doc_token": "dox000000000049xxxxxxxxxxxx", "doc_type": "docx", "title": "Saved Doc", "latest_modify_time": syncreadtest.Secs(syncreadtest.Now.Add(-5 * time.Minute)), "url": "https://my.feishu.cn/docx/dox000000000049xxxxxxxxxxxx"},
	}})
	f.Data("/open-apis/docx/v1/documents/dox000000000049xxxxxxxxxxxx", map[string]any{"document": map[string]any{"revision_id": 1, "title": "Saved Doc"}})
	f.Data("/open-apis/docx/v1/documents/dox000000000049xxxxxxxxxxxx/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "dox000000000049xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
		map[string]any{"block_id": "p1", "parent_id": "dox000000000049xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "saved body"}},
		}}},
	}})

	res1, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res1.Partial || len(res1.Docs) != 0 {
		t.Fatalf("run 1 partial=%v docs=%+v, want partial with 0 docs", res1.Partial, res1.Docs)
	}
	st := parsePendingLinksState(res1.Cursors[wire.PendingLinksCursor])
	if len(st.Items) != 1 || st.Items[0].Token != "dox000000000049xxxxxxxxxxxx" {
		t.Fatalf("run 1 failed to persist dox000000000049xxxxxxxxxxxx into links_queue: %+v", st.Items)
	}

	clk.Advance(15 * time.Minute)
	bIM := b
	bIM.Mode = wire.ModeIM
	res2, err := s.Run(t.Context(), bIM, staticToken("tok"), res1.Cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := docByKey(res2.Docs, wire.KeyDoc+"dox000000000049xxxxxxxxxxxx")
	if !ok || d.Body != "saved body" || res2.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("run 2 doc=%+v cursors=%v", d, res2.Cursors)
	}
}

// Live links from recent messages always run ahead of historical backfill links, and within each tier newer messages
// run before older ones.
func TestPendingLinkedDocsNewerLivePriorityOverHistoricalBackfill(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Mode = wire.ModeIM
	b.Budget = 5 * time.Minute
	idx := newMemIndex()

	// Seed links_queue with two historical backfill links.
	seeded, added := mergeForBinding(s.Syncer, b, []wire.PendingLinkCandidate{
		{Token: "dox000000000024xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000024xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-15 * 24 * time.Hour)},
		{Token: "dox000000000023xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000023xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-5 * 24 * time.Hour)},
	})
	if added != 2 {
		t.Fatalf("seeded added = %d, want 2", added)
	}

	var msgRound atomic.Int32
	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if msgRound.Add(1) == 1 {
			syncreadtest.WriteData(w, map[string]any{"items": []any{
				textMsg("om_live1", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000031xxxxxxxxxxxx", syncreadtest.Now.Add(-10*time.Minute)),
				textMsg("om_live2", "oc_1", "ou_peer", "https://my.feishu.cn/docx/dox000000000030xxxxxxxxxxxx", syncreadtest.Now.Add(-1*time.Minute)),
			}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{}})
	})
	emptySearch(f)
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequestDocs []struct {
				DocToken string `json:"doc_token"`
			} `json:"request_docs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var metas []any
		for _, rd := range body.RequestDocs {
			metas = append(metas, map[string]any{
				"doc_token":          rd.DocToken,
				"doc_type":           "docx",
				"title":              rd.DocToken,
				"latest_modify_time": syncreadtest.Secs(syncreadtest.Now),
				"url":                "https://my.feishu.cn/docx/" + rd.DocToken,
			})
		}
		syncreadtest.WriteData(w, map[string]any{"metas": metas})
	})

	var orderMu sync.Mutex
	var fetchOrder []string
	var stopAfter atomic.Int32
	var fetchedThisRound atomic.Int32
	for _, tok := range []string{"dox000000000024xxxxxxxxxxxx", "dox000000000023xxxxxxxxxxxx", "dox000000000031xxxxxxxxxxxx", "dox000000000030xxxxxxxxxxxx"} {
		tok := tok
		f.Handle("/open-apis/docx/v1/documents/"+tok, func(w http.ResponseWriter, _ *http.Request) {
			orderMu.Lock()
			fetchOrder = append(fetchOrder, tok)
			orderMu.Unlock()
			syncreadtest.WriteData(w, map[string]any{"document": map[string]any{"revision_id": 1, "title": tok}})
		})
		f.Handle("/open-apis/docx/v1/documents/"+tok+"/blocks", func(w http.ResponseWriter, _ *http.Request) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{
				map[string]any{"block_id": tok, "block_type": 1, "children": []string{"p1"}},
				map[string]any{"block_id": "p1", "parent_id": tok, "block_type": 2, "text": map[string]any{"elements": []any{
					map[string]any{"text_run": map[string]any{"content": "content " + tok}},
				}}},
			}})
			if limit := stopAfter.Load(); limit > 0 && fetchedThisRound.Add(1) >= limit {
				clk.Advance(6 * time.Minute)
			}
		})
	}

	cursors := map[string]string{
		"im:oc_1":               syncreadtest.MsgTime(syncreadtest.Now.Add(-20 * time.Minute)),
		"search:p2p":            syncreadtest.Secs(syncreadtest.Now.Add(-20 * time.Minute)),
		wire.PendingLinksCursor: seeded,
	}

	// Round 1: budget fits 2 docs -> fetches both live links (doxLiveNew, doxLiveOld) before historical backfill.
	stopAfter.Store(2)
	res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res1.Partial || len(res1.Docs) != 2 {
		t.Fatalf("round 1 partial=%v docs=%d", res1.Partial, len(res1.Docs))
	}
	cursors = mergeTestCursors(cursors, res1.Cursors)

	// Round 2: budget fits 1 doc -> fetches newer backfill link (doxHistNewer) before doxHistOlder.
	clk.Advance(15 * time.Minute)
	fetchedThisRound.Store(0)
	stopAfter.Store(1)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Partial || len(res2.Docs) != 1 || res2.Docs[0].ObjToken != "dox000000000023xxxxxxxxxxxx" {
		t.Fatalf("round 2 partial=%v docs=%+v, want [dox000000000023xxxxxxxxxxxx]", res2.Partial, res2.Docs)
	}
	cursors = mergeTestCursors(cursors, res2.Cursors)

	// Round 3: drains final backfill link (doxHistOlder) and empties links_queue.
	clk.Advance(15 * time.Minute)
	fetchedThisRound.Store(0)
	stopAfter.Store(0)
	res3, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res3.Partial || len(res3.Docs) != 1 || res3.Docs[0].ObjToken != "dox000000000024xxxxxxxxxxxx" || res3.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("round 3 partial=%v docs=%+v cursors=%v", res3.Partial, res3.Docs, res3.Cursors)
	}

	orderMu.Lock()
	gotOrder := slices.Clone(fetchOrder)
	orderMu.Unlock()
	if want := []string{"dox000000000030xxxxxxxxxxxx", "dox000000000031xxxxxxxxxxxx", "dox000000000023xxxxxxxxxxxx", "dox000000000024xxxxxxxxxxxx"}; !slices.Equal(gotOrder, want) {
		t.Fatalf("fetch order = %v, want %v", gotOrder, want)
	}
}

// Pending links deduplicate by obj_token (including when a wiki link resolves to the same obj_token as a direct link,
// or when a backfill link is referenced again in a newer live message), and MergePendingLinks is idempotent.
func TestPendingLinkedDocsDeduplicationByObjTokenAndWikiAlias(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Mode = wire.ModeIM
	idx := newMemIndex()

	// Seed a backfill entry for doxDup1; a fresh message links both /docx/doxDup1 and /wiki/wikDup1 -> doxDup1.
	seeded, added := mergeForBinding(s.Syncer, b, []wire.PendingLinkCandidate{
		{Token: "dox000000000015xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000015xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-10 * 24 * time.Hour)},
	})
	if added != 1 {
		t.Fatalf("added = %d, want 1", added)
	}
	// Repeating MergePendingLinks with the same token is a no-op (idempotent).
	again, addedAgain := s.MergePendingLinks(seeded, []wire.PendingLinkCandidate{
		{Token: "dox000000000015xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000015xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-10 * 24 * time.Hour)},
	})
	if addedAgain != 0 || again != seeded {
		t.Fatalf("duplicate MergePendingLinks added=%d cursor=%q", addedAgain, again)
	}

	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.Data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_1", "ou_peer",
			"https://my.feishu.cn/docx/dox000000000015xxxxxxxxxxxx and https://my.feishu.cn/wiki/wik000000000004xxxxxxxxxxxx and https://my.feishu.cn/docx/dox000000000015xxxxxxxxxxxx",
			syncreadtest.Now.Add(-2*time.Minute)),
	}})
	emptySearch(f)
	f.Data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{
		"node_token": "wik000000000004xxxxxxxxxxxx", "obj_token": "dox000000000015xxxxxxxxxxxx", "obj_type": "docx", "title": "Unified Doc",
		"obj_edit_time": syncreadtest.Secs(syncreadtest.Now.Add(-2 * time.Minute)),
	}})
	f.Data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{
		map[string]any{"doc_token": "dox000000000015xxxxxxxxxxxx", "doc_type": "docx", "title": "Unified Doc", "latest_modify_time": syncreadtest.Secs(syncreadtest.Now.Add(-2 * time.Minute)), "url": "https://my.feishu.cn/docx/dox000000000015xxxxxxxxxxxx"},
	}})
	f.Data("/open-apis/docx/v1/documents/dox000000000015xxxxxxxxxxxx", map[string]any{"document": map[string]any{"revision_id": 3, "title": "Unified Doc"}})
	f.Data("/open-apis/docx/v1/documents/dox000000000015xxxxxxxxxxxx/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "dox000000000015xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
		map[string]any{"block_id": "p1", "parent_id": "dox000000000015xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "deduped body"}},
		}}},
	}})

	cursors := map[string]string{
		"im:oc_1":               syncreadtest.MsgTime(syncreadtest.Now.Add(-10 * time.Minute)),
		"search:p2p":            syncreadtest.Secs(syncreadtest.Now.Add(-10 * time.Minute)),
		wire.PendingLinksCursor: seeded,
	}
	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Docs) != 1 || res.Docs[0].ObjToken != "dox000000000015xxxxxxxxxxxx" || !slices.Equal(res.Docs[0].Aliases, []string{"wik000000000004xxxxxxxxxxxx"}) {
		t.Fatalf("docs = %+v, want 1 unified dox000000000015xxxxxxxxxxxx with alias wik000000000004xxxxxxxxxxxx", res.Docs)
	}
	if got := f.Count("/open-apis/docx/v1/documents/dox000000000015xxxxxxxxxxxx/blocks"); got != 1 {
		t.Fatalf("dox000000000015xxxxxxxxxxxx blocks fetched %d times, want 1", got)
	}
	if res.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("links_queue = %q, want \"{}\"", res.Cursors[wire.PendingLinksCursor])
	}
}

// Links that fail with 403 forbidden or scope_missing record their reason, remain in links_queue without permanent
// abandonment, skip redundant retries during backoff, and automatically retry and succeed once permissions recover
// (either immediately via updated GrantedScopes/AuthorizedAt or after the retry backoff elapses for 403 docs).
func TestPendingLinkedDocsForbiddenAndScopeMissingAutoRetryOnRecovery(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.AuthorizedAt = syncreadtest.Now.Add(-time.Hour)
	b.GrantedScopes = []string{"drive:drive:readonly", "docx:document:readonly"}
	idx := newMemIndex()

	var allowDoc403, allowSheetScope, allowWikiScope, allowMetaScope atomic.Bool
	var msgsServed atomic.Bool

	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if msgsServed.Swap(true) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			textMsg("om_1", "oc_1", "ou_peer",
				"1. https://my.feishu.cn/docx/dox000000000003xxxxxxxxxxxx\n"+
					"2. https://my.feishu.cn/sheets/sht000000000005xxxxxxx\n"+
					"3. https://my.feishu.cn/wiki/wik000000000012xxxxxxxxxxxx\n"+
					"4. https://my.feishu.cn/file/boxMetaScope1000\n"+
					"5. https://my.feishu.cn/docx/dox000000000039xxxxxxxxxxxx",
				syncreadtest.Now.Add(-5*time.Minute)),
		}})
	})
	emptySearch(f)
	syncreadtest.EmptyDocs(f)

	f.Handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, _ *http.Request) {
		if !allowWikiScope.Load() {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 99991672, "missing wiki scope")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"node": map[string]any{
			"node_token": "wik000000000012xxxxxxxxxxxx", "obj_token": "doxFromWik1", "obj_type": "docx",
			"title": "Recovered Wiki Doc", "obj_edit_time": syncreadtest.Secs(syncreadtest.Now),
		}})
	})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		if !allowMetaScope.Load() {
			syncreadtest.WriteData(w, map[string]any{
				"metas":       []any{personalMeta("dox000000000003xxxxxxxxxxxx", "docx"), personalMeta("dox000000000039xxxxxxxxxxxx", "docx"), personalMeta("sht000000000005xxxxxxx", "sheets")},
				"failed_list": []any{map[string]any{"token": "boxMetaScope1000", "code": 99991672}},
			})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			personalMeta("dox000000000003xxxxxxxxxxxx", "docx"), personalMeta("doxFromWik1", "docx"),
			map[string]any{"doc_token": "boxMetaScope1000", "doc_type": "file", "title": "notes.md", "latest_modify_time": syncreadtest.Secs(syncreadtest.Now), "url": "https://my.feishu.cn/file/boxMetaScope1000"},
			map[string]any{"doc_token": "sht000000000005xxxxxxx", "doc_type": "sheet", "title": "Metrics", "latest_modify_time": "0", "url": "https://my.feishu.cn/sheets/sht000000000005xxxxxxx"},
		}})
	})
	f.Handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		if !allowDoc403.Load() {
			syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"document": map[string]any{"revision_id": 5, "title": "Unlocked Doc"}})
	})
	f.Handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		if !allowDoc403.Load() {
			syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "dox000000000003xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": "dox000000000003xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": "now unlocked"}},
			}}},
		}})
	})
	f.Handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx/raw_content", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	for _, pair := range [][2]string{{"dox000000000039xxxxxxxxxxxx", "ok body"}, {"doxFromWik1", "wiki recovered body"}} {
		id, text := pair[0], pair[1]
		f.Data("/open-apis/docx/v1/documents/"+id, map[string]any{"document": map[string]any{"revision_id": 2, "title": id}})
		f.Data("/open-apis/docx/v1/documents/"+id+"/blocks", map[string]any{"items": []any{
			map[string]any{"block_id": id, "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": id, "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": text}},
			}}},
		}})
	}
	f.Handle("/open-apis/sheets/v3/spreadsheets/sht000000000005xxxxxxx/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
		if !allowSheetScope.Load() {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 99991672, "missing sheets scope")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"sheets": []any{
			map[string]any{"sheet_id": "s1", "title": "Summary", "resource_type": "sheet"},
		}})
	})
	f.Data("/open-apis/sheets/v2/spreadsheets/sht000000000005xxxxxxx/values/s1!A1:T200", map[string]any{
		"valueRange": map[string]any{"values": [][]any{{"Col"}, {"Val"}}},
	})
	f.Handle("/open-apis/drive/v1/files/boxMetaScope1000/download", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("recovered markdown file"))
	})

	// Run 1: doxOK succeeds; all 4 blocked links record their reason (rev-0 stubs + links_queue entries).
	res1, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := docByKey(res1.Docs, wire.KeyDoc+"dox000000000039xxxxxxxxxxxx"); !ok || d.Body != "ok body" {
		t.Fatalf("run 1 dox000000000039xxxxxxxxxxxx = %+v", d)
	}
	q1 := parsePendingLinksState(res1.Cursors[wire.PendingLinksCursor])
	byTok1 := map[string]pendingLink{}
	for _, it := range q1.Items {
		byTok1[it.Token] = it
	}
	if len(byTok1) != 4 {
		t.Fatalf("run 1 links_queue = %+v, want 4 blocked links", q1.Items)
	}
	if byTok1["dox000000000003xxxxxxxxxxxx"].Status != linkStatusForbidden || !strings.Contains(byTok1["dox000000000003xxxxxxxxxxxx"].Reason, "forbidden") {
		t.Fatalf("dox000000000003xxxxxxxxxxxx queued state = %+v", byTok1["dox000000000003xxxxxxxxxxxx"])
	}
	for _, tok := range []string{"sht000000000005xxxxxxx", "wik000000000012xxxxxxxxxxxx", "boxMetaScope1000"} {
		if byTok1[tok].Status != linkStatusScopeMissing || byTok1[tok].Reason == "" {
			t.Fatalf("%s queued state = %+v, want scope_missing with reason", tok, byTok1[tok])
		}
	}

	// Run 2 (5 minutes later, ModeIM, NO permission change): all 4 are in retry backoff -> zero doc/wiki/sheet calls.
	clk.Advance(5 * time.Minute)
	bIM := b
	bIM.Mode = wire.ModeIM
	cursors := res1.Cursors
	dox403Before := f.Count("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx")
	sheetBefore := f.Count("/open-apis/sheets/v3/spreadsheets/sht000000000005xxxxxxx/sheets/query")
	wikiBefore := f.Count("/open-apis/wiki/v2/spaces/get_node")
	res2, err := s.Run(t.Context(), bIM, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Partial || len(res2.Docs) != 0 {
		t.Fatalf("run 2 during backoff: partial=%v docs=%+v", res2.Partial, res2.Docs)
	}
	if f.Count("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx") != dox403Before ||
		f.Count("/open-apis/sheets/v3/spreadsheets/sht000000000005xxxxxxx/sheets/query") != sheetBefore ||
		f.Count("/open-apis/wiki/v2/spaces/get_node") != wikiBefore {
		t.Fatalf("run 2 retried blocked links before RetryAfter elapsed")
	}

	// Run 3 (10 minutes later, scopes recovered via re-auth / expanded GrantedScopes):
	// shtScope1, wikScope1, and boxMetaScope1000 immediately wake up and succeed (even with edited==0 on shtScope1!),
	// while dox403 is still 403 and remains queued without emitting a duplicate rev-0 stub.
	clk.Advance(10 * time.Minute)
	allowSheetScope.Store(true)
	allowWikiScope.Store(true)
	allowMetaScope.Store(true)
	bIM.AuthorizedAt = clk.Now()
	bIM.GrantedScopes = append(slices.Clone(bIM.GrantedScopes), "sheets:spreadsheet:readonly", "wiki:node:retrieve", "drive:drive.metadata:readonly")

	res3, err := s.Run(t.Context(), bIM, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Errors) != 0 {
		t.Fatalf("run 3 errors = %+v", res3.Errors)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"sht000000000005xxxxxxx"); !ok || !strings.Contains(d.Body, "## Summary") || d.Revision < 1 {
		t.Fatalf("run 3 recovered sht000000000005xxxxxxx = %+v", d)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"doxFromWik1"); !ok || d.Body != "wiki recovered body" || !slices.Equal(d.Aliases, []string{"wik000000000012xxxxxxxxxxxx"}) {
		t.Fatalf("run 3 recovered wik000000000012xxxxxxxxxxxx = %+v", d)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"boxMetaScope1000"); !ok || d.Body != "" || d.Note != fileDisabled {
		t.Fatalf("run 3 recovered boxMetaScope1000 = %+v", d)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"dox000000000003xxxxxxxxxxxx"); ok {
		t.Fatalf("still-403 doc should not emit duplicate rev-0 stub: %+v", d)
	}
	cursors = mergeTestCursors(cursors, res3.Cursors)
	q3 := parsePendingLinksState(cursors[wire.PendingLinksCursor])
	if len(q3.Items) != 1 || q3.Items[0].Token != "dox000000000003xxxxxxxxxxxx" || q3.Items[0].Status != linkStatusForbidden {
		t.Fatalf("run 3 remaining links_queue = %+v, want only [dox000000000003xxxxxxxxxxxx]", q3.Items)
	}

	// Run 4 (after dox403's RetryAfter elapses, without any OAuth change, doc owner grants access to dox403):
	// dox403 automatically retries, supersedes its rev-0 stub, and clears links_queue.
	wait := time.Until(time.Unix(q3.Items[0].RetryAfter, 0))
	_ = wait
	clk.Advance(time.Duration(q3.Items[0].RetryAfter-clk.Now().Unix())*time.Second + time.Minute)
	allowDoc403.Store(true)

	res4, err := s.Run(t.Context(), bIM, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	d403, ok := docByKey(res4.Docs, wire.KeyDoc+"dox000000000003xxxxxxxxxxxx")
	if !ok || d403.Revision != 5 || d403.Body != "now unlocked" || d403.Note != "" {
		t.Fatalf("run 4 unlocked dox000000000003xxxxxxxxxxxx = %+v", d403)
	}
	if res4.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("run 4 links_queue = %q, want \"{}\"", res4.Cursors[wire.PendingLinksCursor])
	}
}

// ExtractDocLinks recognizes cloud document and wiki links (excluding minutes and non-Feishu links), and
// MergePendingLinks preserves existing live entries and resolved wiki aliases idempotently.
func TestExtractDocLinksAndMergePendingLinksIdempotent(t *testing.T) {
	s := NewSyncer(nil, nil)
	got := s.ExtractDocLinks("see https://my.feishu.cn/docx/dox000000000001xxxxxxxxxxxx, https://my.larksuite.com/sheets/sht000000000001xxxxxxx, " +
		"https://my.feishu.cn/wiki/wik000000000001xxxxxxxxxxxx, https://my.feishu.cn/minutes/obcn100000000000, and https://example.com/docx/nope")
	var tokens []string
	for _, c := range got {
		tokens = append(tokens, string(c.ObjType)+":"+c.Token)
	}
	if want := []string{"docx:dox000000000001xxxxxxxxxxxx", "sheet:sht000000000001xxxxxxx", "wiki:wik000000000001xxxxxxxxxxxx"}; !slices.Equal(tokens, want) {
		t.Fatalf("ExtractDocLinks = %v, want %v", tokens, want)
	}

	existing, err := marshalPendingLinksState("ep1", []pendingLink{
		{Token: "dox000000000029xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000029xxxxxxxxxxxx", Alias: "wik000000000011xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Unix(), Backfill: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	cands := []wire.PendingLinkCandidate{
		{Token: "dox000000000029xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000029xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-24 * time.Hour)},
		{Token: "wik000000000011xxxxxxxxxxxx", ObjType: "wiki", URL: "https://my.feishu.cn/wiki/wik000000000011xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-24 * time.Hour)},
		{Token: "dox000000000014xxxxxxxxxxxx", ObjType: "docx", URL: "https://my.feishu.cn/docx/dox000000000014xxxxxxxxxxxx", MessageAt: syncreadtest.Now.Add(-48 * time.Hour)},
	}
	merged, added := s.MergePendingLinks(existing, cands)
	if added != 1 {
		t.Fatalf("first MergePendingLinks added = %d, want 1", added)
	}
	st := parsePendingLinksState(merged)
	if len(st.Items) != 2 || st.Items[0].Token != "dox000000000029xxxxxxxxxxxx" || st.Items[0].Backfill || st.Items[1].Token != "dox000000000014xxxxxxxxxxxx" || !st.Items[1].Backfill {
		t.Fatalf("merged queue = %+v", st.Items)
	}
	merged2, added2 := s.MergePendingLinks(merged, cands)
	if added2 != 0 || merged2 != merged {
		t.Fatalf("second MergePendingLinks not idempotent: added=%d", added2)
	}
}

func mergeTestCursors(base, moved map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range moved {
		out[k] = v
	}
	return out
}
