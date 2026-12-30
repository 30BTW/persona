package larksync

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

type countingTransport struct{ calls atomic.Int32 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// The regression reproduces this former behavior and requires complete rejection.
// On a docs_standard binding (which does not read IM), link-only Feishu/Lark document, wiki, and minutes stubs
// recorded in the knowledge base by other connectors enter links_queue, resolve wiki nodes to obj_token with aliases,
// backfill their bodies (keeping forbidden links in retry backoff), and merge canonically into the existing KB items
// while preserving original ID/Source and adding larksync to sources[].
func TestDocsStandardRejectsExternalKBDocWikiAndMinuteLinks(t *testing.T) {
	t.Setenv("PERSONA_TEST_LARKSYNC_UNTHROTTLED", "1")
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	f.Data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{
		"node_token": "wik000000000005xxxxxxxxxxxx", "obj_token": "doxFromWiki", "obj_type": "docx",
		"title": "External Wiki Page", "obj_edit_time": syncreadtest.Secs(syncreadtest.Now.Add(-2 * time.Hour)),
	}})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			map[string]any{"doc_token": "dox000000000016xxxxxxxxxxxx", "doc_type": "docx", "title": "External Doc", "latest_modify_time": syncreadtest.Secs(syncreadtest.Now.Add(-time.Hour)), "url": "https://tenant.feishu.cn/docx/dox000000000016xxxxxxxxxxxx"},
			map[string]any{"doc_token": "dox000000000010xxxxxxxxxxxx", "doc_type": "docx", "title": "Private Doc", "latest_modify_time": syncreadtest.Secs(syncreadtest.Now.Add(-time.Hour)), "url": "https://tenant.feishu.cn/docx/dox000000000010xxxxxxxxxxxx"},
		}})
	})
	syncreadtest.DocxDoc(f, "dox000000000016xxxxxxxxxxxx", 2, "external doc body")
	syncreadtest.DocxDoc(f, "doxFromWiki", 4, "external wiki body")
	f.Handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.Handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.Handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx/raw_content", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.Data("/open-apis/minutes/v1/minutes/obcnExt100000000", map[string]any{"minute": map[string]any{
		"title": "External Minute", "create_time": syncreadtest.MsgTime(syncreadtest.Now.Add(-3 * time.Hour)), "url": "https://tenant.feishu.cn/minutes/obcnExt100000000",
	}})
	f.Handle("/open-apis/minutes/v1/minutes/obcnExt100000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker: external minute transcript\n"))
	})

	w := newServiceWorld(t)
	w.clock = syncreadtest.Now
	w.host.primaryApp.Domain = f.URL
	requests := &countingTransport{}
	w.svc.newSyncer = func() reader { return syncread.NewSyncer(&http.Client{Transport: requests}, clk.Now) }
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "tok", "ref", 2*time.Hour)
	w.host.bodylessKB = []kbwire.Item{
		{Kind: "docs", ID: "dox000000000016xxxxxxxxxxxx", Source: "lark", URL: "https://tenant.feishu.cn/docx/dox000000000016xxxxxxxxxxxx", At: syncreadtest.Now.Add(-time.Hour)},
		{Kind: "docs", ID: "wik000000000005xxxxxxxxxxxx", Source: "extchat", URL: "https://tenant.feishu.cn/wiki/wik000000000005xxxxxxxxxxxx", At: syncreadtest.Now.Add(-2 * time.Hour)},
		{Kind: "meetings", ID: "obcnExt100000000", Source: "extchat", URL: "https://tenant.feishu.cn/minutes/obcnExt100000000", At: syncreadtest.Now.Add(-3 * time.Hour)},
		{Kind: "docs", ID: "dox000000000010xxxxxxxxxxxx", Source: "extchat", URL: "https://tenant.feishu.cn/docx/dox000000000010xxxxxxxxxxxx", At: syncreadtest.Now.Add(-time.Hour)},
		{Kind: "docs", ID: "nonLark", Source: "extchat", URL: "https://example.com/docs/ignore", At: syncreadtest.Now.Add(-time.Hour)},
	}

	t.Setenv("PERSONA_LARKSYNC_SITES", fmt.Sprintf(`{%q:["corp.example.test"]}`, key))
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "corp.example.test")
	var pending []syncalgo.PendingLink
	for _, host := range []string{"corp.example.test", "sub.corp.example.test", "deep.sub.corp.example.test", "other.example.test"} {
		for _, path := range []string{"wiki", "docx", "base", "sheets", "minutes"} {
			for range 10 {
				id := fmt.Sprintf("token%022d", len(pending))
				u := "https://" + host + "/" + path + "/" + id
				typ, _, ok := syncalgo.SiteLink(u)
				if !ok {
					t.Fatal("invalid test link")
				}
				w.host.bodylessKB = append(w.host.bodylessKB, kbwire.Item{ID: id, Source: "external", URL: u})
				pending = append(pending, syncalgo.PendingLink{Binding: key, Token: id, ObjType: typ, URL: u})
			}
		}
	}
	w.host.bodylessKB = append(w.host.bodylessKB, kbwire.Item{Source: "external", URL: "https://personal.example.test/docx/abcdefghijklmnopqrstuvwxyz1"})
	raw, err := syncalgo.MarshalPendingLinksState("", pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.store.CommitLarkSyncRun(t.Context(), capabilitywire.FirstTenure(), key, map[string]string{larksyncwire.PendingLinksCursor: raw}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.runSync(t.Context(), key); err != nil {
		t.Fatalf("first runSync: %v", err)
	}
	items, err := w.svc.Connector().(interface{ ItemSource() kbwire.ItemSource }).ItemSource().Items(t.Context())
	if err != nil {
		t.Fatalf("connector Items: %v", err)
	}
	if requests.calls.Load() != 0 || len(items) != 0 || len(w.store.outbox) != 0 || len(w.store.index) != 0 || w.store.cursors[key][larksyncwire.PendingLinksCursor] != "{}" {
		t.Fatalf("external stubs produced requests=%d items=%d", requests.calls.Load(), len(items))
	}
	for _, path := range []string{"/open-apis/drive/v1/metas/batch_query", "/open-apis/wiki/v2/spaces/get_node", "/open-apis/minutes/v1/minutes/obcnExt100000000"} {
		if f.Count(path) != 0 {
			t.Fatalf("external stub triggered %s", path)
		}
	}

	// Second run 5 minutes later: doxDenied stays in links_queue backoff and is not re-fetched; already-indexed items are skipped.
	t.Setenv("PERSONA_LARKSYNC_SITES", fmt.Sprintf(`{%q:["personal.example.test"]}`, key))
	firstRequests, firstStubs := requests.calls.Load(), w.host.stubCount
	deniedCalls := f.Count("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx")
	clk.Advance(5 * time.Minute)
	w.clock = clk.Now()
	if err := w.svc.runSync(t.Context(), key); err != nil {
		t.Fatalf("second runSync: %v", err)
	}
	if len(w.store.outbox)+len(w.store.index) != 0 || w.store.cursors[key][larksyncwire.PendingLinksCursor] != "{}" {
		t.Fatal("blocked links were retried or persisted")
	}
	secondStubs := w.host.stubCount - firstStubs
	batches := f.Count("/open-apis/drive/v1/metas/batch_query")
	nodes := f.Count("/open-apis/wiki/v2/spaces/get_node")
	if firstStubs != len(w.host.bodylessKB) || secondStubs != firstStubs || batches != 0 || nodes != 0 {
		t.Fatalf("external stubs=%d/%d batch_query=%d get_node=%d", firstStubs, secondStubs, batches, nodes)
	}
	t.Logf("queued=%d stubs=%d/%d requests=%d/%d batch_query=%d get_node=%d outbox=%d index=%d", len(pending), firstStubs, secondStubs, firstRequests, requests.calls.Load()-firstRequests, batches, nodes, len(w.store.outbox), len(w.store.index))
	if got := f.Count("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx"); got != deniedCalls || got != 0 {
		t.Errorf("forbidden external link was retried during backoff: calls %d -> %d", deniedCalls, got)
	}
}

// The same through whole runs: a partial chat run ends the recorded failure only once it read the failed step to its
// end, and a full run that stops on its budget does not hold the chat runs up while it works through a backlog.
func TestLarkSyncPartialRunsEndFailuresAndKeepChatRunsOnTime(t *testing.T) {
	w := newServiceWorld(t)
	ctx := t.Context()
	w.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierFull)
	key, acc := w.adopt(t, "bsync", "ou_full", "acc-full", "ref-full", 24*time.Hour)
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.binding(key).Tier = larksyncwire.TierFull
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var next syncread.Result
	var mode string
	w.script("bsync", acc, func(_ context.Context, b syncread.Binding, _ func(context.Context) (string, error), _ map[string]string, _ syncread.Index) (syncread.Result, error) {
		mode = b.Mode
		return next, nil
	})
	run := func(wantMode string, res syncread.Result) syncBinding {
		t.Helper()
		mode, next = "none", res
		w.svc.tickOnce(ctx)
		if mode != wantMode {
			t.Fatalf("ran mode %q, want %q", mode, wantMode)
		}
		return w.binding(t, key)
	}

	b := run(larksyncwire.ModeFull, syncread.Result{Partial: true, Cursors: map[string]string{larksyncwire.ResSearch: `{"to":9,"gaps":[[1,5]]}`}})
	if !b.NextRunAt.Equal(w.now().Add(syncrun.PartialNext)) || !b.NextIMRunAt.Equal(w.now().Add(syncrun.IMEvery)) {
		t.Fatalf("after a partial full run: next full %v, next chat run %v", b.NextRunAt.Sub(w.now()), b.NextIMRunAt.Sub(w.now()))
	}

	w.advance(syncrun.IMEvery)
	b = run(larksyncwire.ModeIM, syncread.Result{Partial: true, Cursors: map[string]string{"im:oc_1": "1"},
		Errors: []syncread.ResourceError{{Resource: larksyncwire.ResSearch, Kind: larksyncwire.ErrKindOther, Detail: "invalid param"}}})
	if !b.IncrementalSync.ActiveFailure() || !slices.Equal(b.IncrementalFailed, []string{larksyncwire.ResSearch}) {
		t.Fatalf("after the failure: %+v %v", b.IncrementalSync, b.IncrementalFailed)
	}

	w.advance(syncrun.IMEvery)
	b = run(larksyncwire.ModeIM, syncread.Result{Partial: true, Cursors: map[string]string{"im:oc_1": "2"}, Completed: []string{larksyncwire.ResIM, "im:oc_1"}})
	if !b.IncrementalSync.ActiveFailure() {
		t.Fatalf("a run that did not finish the search ended its failure: %+v", b.IncrementalSync)
	}

	w.advance(syncrun.IMEvery)
	b = run(larksyncwire.ModeIM, syncread.Result{Partial: true, Cursors: map[string]string{"im:oc_1": "3"}, Completed: []string{larksyncwire.ResSearch}})
	if b.IncrementalSync.State != connectorwire.SyncHealthy || len(b.IncrementalFailed) != 0 {
		t.Fatalf("the finished search left its failure: %+v %v", b.IncrementalSync, b.IncrementalFailed)
	}
}

// A recorded failure ends when the step that failed was read to its end, also in a run that ran out of budget
// elsewhere, and never before.
func TestLarkSyncFailureEndsWithItsStep(t *testing.T) {
	now := syncreadtest.Now
	type step struct {
		im, partial bool
		failed      []string
		completed   []string
	}
	partialIM := func(completed ...string) step { return step{im: true, partial: true, completed: completed} }
	for _, tc := range []struct {
		name                  string
		steps                 []step
		incremental, full     connectorwire.SyncState
		incrementalF, fullF   []string
		legacyIncrementalFail bool
	}{
		{name: "the failed step completes in a partial run",
			steps:       []step{{im: true, failed: []string{"search"}}, partialIM("im", "search")},
			incremental: connectorwire.SyncHealthy},
		{name: "a partial run that did not reach it keeps the failure",
			steps:       []step{{im: true, failed: []string{"search"}}, partialIM("im", "im:oc_1")},
			incremental: connectorwire.SyncPartial, incrementalF: []string{"search"}},
		{name: "one of two failed steps is not enough",
			steps:       []step{{im: true, failed: []string{"search", "im:oc_1"}}, partialIM("search")},
			incremental: connectorwire.SyncPartial, incrementalF: []string{"im:oc_1"}},
		{name: "steps completed in different runs add up",
			steps:       []step{{im: true, failed: []string{"search", "im:oc_1"}}, partialIM("search"), partialIM("im:oc_1")},
			incremental: connectorwire.SyncHealthy},
		{name: "a step that fails while another completes goes on",
			steps:       []step{{im: true, failed: []string{"search"}}, {im: true, partial: true, failed: []string{"im:oc_1"}, completed: []string{"search"}}},
			incremental: connectorwire.SyncPartial, incrementalF: []string{"im:oc_1"}},
		{name: "a failed run is over once a run is committed",
			steps:       []step{{im: true, failed: []string{stepRun}}, partialIM(stepRun)},
			incremental: connectorwire.SyncHealthy},
		{name: "a run that read everything ends any failure",
			steps:       []step{{im: true, failed: []string{"search"}}, {im: true}},
			incremental: connectorwire.SyncHealthy},
		{name: "an earlier build's failure ends only with everything read", legacyIncrementalFail: true,
			steps:       []step{partialIM("im", "search")},
			incremental: connectorwire.SyncPartial, incrementalF: []string{stepUnknown}},
		{name: "and then it does", legacyIncrementalFail: true,
			steps:       []step{partialIM("im", "search"), {im: true}},
			incremental: connectorwire.SyncHealthy},
		{name: "a chat run says nothing about the full run's failure",
			steps: []step{{failed: []string{"search"}}, partialIM("search")},
			full:  connectorwire.SyncPartial, fullF: []string{"search"}},
		{name: "a partial full run ends both when both steps completed",
			steps:       []step{{im: true, failed: []string{"search"}}, {failed: []string{"search", "search:general"}}, {partial: true, completed: []string{"search", "search:general"}}},
			incremental: connectorwire.SyncHealthy, full: connectorwire.SyncHealthy},
		{name: "a partial full run ends only the failure it disproves",
			steps:       []step{{im: true, failed: []string{"search"}}, {failed: []string{"search", "search:general"}}, {partial: true, completed: []string{"search"}}},
			incremental: connectorwire.SyncHealthy, full: connectorwire.SyncPartial, fullF: []string{"search:general"}},
		{name: "a partial run without a failure before it stays unobserved",
			steps: []step{partialIM("im", "search")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b syncBinding
			if tc.legacyIncrementalFail {
				b.IncrementalSync = connectorwire.SyncHealth{}.Observe(now.Add(-time.Hour), syncrun.IMEvery, connectorwire.SyncReadFailed)
			}
			for i, s := range tc.steps {
				o := runOutcome{at: now.Add(time.Duration(i) * 15 * time.Minute), partial: s.partial, failed: s.failed, completed: s.completed}
				if len(s.failed) > 0 {
					o.code = connectorwire.SyncReadFailed
				}
				b.observe(s.im, true, o)
			}
			if b.IncrementalSync.State != tc.incremental || !slices.Equal(b.IncrementalFailed, tc.incrementalF) {
				t.Errorf("chat runs: %q %v, want %q %v", b.IncrementalSync.State, b.IncrementalFailed, tc.incremental, tc.incrementalF)
			}
			if b.FullSync.State != tc.full || !slices.Equal(b.FullFailed, tc.fullF) {
				t.Errorf("full runs: %q %v, want %q %v", b.FullSync.State, b.FullFailed, tc.full, tc.fullF)
			}
		})
	}
}

func hasSourceChannel(refs []larksyncwire.SourceRef, channel string) bool {
	return slices.ContainsFunc(refs, func(r larksyncwire.SourceRef) bool { return r.Channel == channel })
}
