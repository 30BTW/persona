package syncread

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

func searchUnitWithMeta(entity, token, docTypes, url, ownerID string, edited time.Time) map[string]any {
	meta := map[string]any{
		"token":       token,
		"doc_types":   docTypes,
		"url":         url,
		"update_time": syncreadtest.Secs(edited),
	}
	if ownerID != "" {
		meta["owner_id"] = ownerID
	}
	return map[string]any{
		"entity_type":       entity,
		"title_highlighted": "<h>" + token + "</h>",
		"result_meta":       meta,
	}
}

// Each discovery path maps to the expected native wire.Item.Signals, and meetings (minutes) carry no document
// signals.
func TestDocSignalsByDiscoverySource(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	edited := syncreadtest.Now.Add(-10 * time.Minute)
	otherOwner := "ou_other"

	f.Handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("folder_token") {
		case "":
			syncreadtest.WriteData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000011xxxxxxxxxxxx", "name": "Drive Doc", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000011xxxxxxxxxxxx", "modified_time": syncreadtest.Secs(edited)},
			}})
		case "fldShared":
			syncreadtest.WriteData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000020xxxxxxxxxxxx", "name": "Folder Other", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000020xxxxxxxxxxxx", "owner_id": otherOwner, "modified_time": syncreadtest.Secs(edited)},
				map[string]any{"token": "dox000000000019xxxxxxxxxxxx", "name": "Folder Mine", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000019xxxxxxxxxxxx", "owner_id": testOwner, "modified_time": syncreadtest.Secs(edited)},
			}})
		default:
			syncreadtest.WriteData(w, map[string]any{"files": []any{}})
		}
	})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{
		map[string]any{"space_id": "spPersonal", "space_type": "my_library"},
	}})
	f.Data("/open-apis/wiki/v2/spaces/spPersonal/nodes", map[string]any{"items": []any{
		map[string]any{"node_token": "wikPersonal", "obj_token": "doxWiki", "obj_type": "docx", "title": "Personal Wiki", "obj_edit_time": syncreadtest.Secs(edited)},
	}})
	f.Handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("token") {
		case "wik000000000016xxxxxxxxxxxx":
			syncreadtest.WriteData(w, map[string]any{"node": map[string]any{
				"node_token": "wik000000000016xxxxxxxxxxxx", "obj_token": "doxWikiViewed", "obj_type": "docx",
				"title": "Team Wiki Viewed", "owner": otherOwner, "obj_edit_time": syncreadtest.Secs(edited),
			}})
		case "wik000000000008xxxxxxxxxxxx":
			syncreadtest.WriteData(w, map[string]any{"node": map[string]any{
				"node_token": "wik000000000008xxxxxxxxxxxx", "obj_token": "doxWikiOwned", "obj_type": "docx",
				"title": "Team Wiki Owned", "owner": testOwner, "obj_edit_time": syncreadtest.Secs(edited),
			}})
		default:
			t.Errorf("unexpected get_node token %q", r.URL.Query().Get("token"))
			syncreadtest.WriteData(w, map[string]any{})
		}
	})
	w0Start := syncreadtest.Now.Add(-docSearchWindow).Unix()
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if ws != w0Start {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		if mode == "creator" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", testOwner, edited),
			}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000053xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000053xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000046xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000046xxxxxxxxxxxx", testOwner, edited),
			searchUnitWithMeta("WIKI", "wik000000000016xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000016xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("WIKI", "wik000000000008xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000008xxxxxxxxxxxx", "", edited),
			searchUnitWithMeta("DOC", "fldShared", "FOLDER", "https://personal.example.test/drive/folder/fldShared", otherOwner, edited),
		}})
	})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, r *http.Request) {
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			personalMeta("doxWikiViewed", "docx"), personalMeta("doxWikiOwned", "docx"),
			map[string]any{"doc_token": "dox000000000028xxxxxxxxxxxx", "doc_type": "docx", "title": "Linked Other", "owner_id": otherOwner, "latest_modify_time": syncreadtest.Secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000028xxxxxxxxxxxx"},
			map[string]any{"doc_token": "dox000000000027xxxxxxxxxxxx", "doc_type": "docx", "title": "Linked Mine", "owner_id": testOwner, "latest_modify_time": syncreadtest.Secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000027xxxxxxxxxxxx"},
		}})
	})
	f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Filter map[string]any `json:"filter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		ct, _ := body.Filter["create_time"].(map[string]any)
		if ct["start_time"] == syncreadtest.Now.Add(-minuteSearchWindow).UTC().Format(time.RFC3339) && body.Filter["owner_ids"] == nil && body.Filter["participant_ids"] == nil {
			syncreadtest.WriteData(w, map[string]any{"items": []any{
				map[string]any{"token": "obcnM10000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnM10000000000"}},
			}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{}})
	})
	f.Data("/open-apis/minutes/v1/minutes/obcnM10000000000", map[string]any{"minute": map[string]any{
		"title": "Weekly Sync", "create_time": strconv.FormatInt(edited.UnixMilli(), 10), "url": "https://tenant.feishu.cn/minutes/obcnM10000000000",
	}})
	f.Handle("/open-apis/minutes/v1/minutes/obcnM10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("transcript text"))
	})
	for _, tok := range []string{
		"dox000000000011xxxxxxxxxxxx", "doxWiki", "dox000000000009xxxxxxxxxxxx", "dox000000000053xxxxxxxxxxxx", "dox000000000046xxxxxxxxxxxx",
		"doxWikiViewed", "doxWikiOwned", "dox000000000020xxxxxxxxxxxx", "dox000000000019xxxxxxxxxxxx",
		"dox000000000028xxxxxxxxxxxx", "dox000000000027xxxxxxxxxxxx",
	} {
		syncreadtest.DocxDoc(f, tok, 2, "body "+tok)
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	queueRaw, _ := queueForBinding(b, "", []pendingLink{
		{Token: "dox000000000028xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000028xxxxxxxxxxxx"},
		{Token: "dox000000000027xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000027xxxxxxxxxxxx"},
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{wire.PendingLinksCursor: queueRaw}, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}

	want := map[string][]string{
		wire.KeyDoc + "dox000000000011xxxxxxxxxxxx": {wire.SignalAuthored},
		wire.KeyDoc + "doxWiki":                     {wire.SignalAuthored},
		wire.KeyDoc + "dox000000000009xxxxxxxxxxxx": {wire.SignalAuthored},
		wire.KeyDoc + "dox000000000053xxxxxxxxxxxx": {wire.SignalViewed},
		wire.KeyDoc + "dox000000000046xxxxxxxxxxxx": {wire.SignalAuthored, wire.SignalViewed},
		wire.KeyDoc + "doxWikiViewed":               {wire.SignalViewed},
		wire.KeyDoc + "doxWikiOwned":                {wire.SignalAuthored, wire.SignalViewed},
		wire.KeyDoc + "dox000000000020xxxxxxxxxxxx": {wire.SignalViewed},
		wire.KeyDoc + "dox000000000019xxxxxxxxxxxx": {wire.SignalAuthored, wire.SignalViewed},
		wire.KeyDoc + "dox000000000028xxxxxxxxxxxx": {wire.SignalMentions},
		wire.KeyDoc + "dox000000000027xxxxxxxxxxxx": {wire.SignalMentions, wire.SignalAuthored},
		wire.KeyMinute + "obcnM10000000000":         nil,
	}
	for key, wantSigs := range want {
		d, ok := docByKey(res.Docs, key)
		if !ok {
			t.Errorf("missing %s in res.Docs", key)
			continue
		}
		if !slices.Equal(d.Signals, wantSigs) {
			t.Errorf("%s signals = %v, want %v", key, d.Signals, wantSigs)
		}
	}
}

// Within a single run, a document sighted across multiple stages carries the canonical union of every valid sighting's
// signals; scope-deferred documents preserve their originating signals across runs instead of turning into mentions.
func TestDocSignalsSingleRunMultiPhaseUnionAndScopeDeferral(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	edited := syncreadtest.Now.Add(-10 * time.Minute)
	otherOwner := "ou_other"

	f.Data("/open-apis/drive/v1/files", map[string]any{"files": []any{
		map[string]any{"token": "dox000000000013xxxxxxxxxxxx", "name": "Drive+Open", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000013xxxxxxxxxxxx", "modified_time": syncreadtest.Secs(edited)},
		map[string]any{"token": "dox000000000012xxxxxxxxxxxx", "name": "Drive+Link", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000012xxxxxxxxxxxx", "modified_time": syncreadtest.Secs(edited)},
	}})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	w0Start := syncreadtest.Now.Add(-docSearchWindow).Unix()
	allowSheets := false
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if ws != w0Start {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		if mode == "creator" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "dox000000000043xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000043xxxxxxxxxxxx", testOwner, edited),
			}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000013xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000013xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000044xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000044xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000043xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000043xxxxxxxxxxxx", "", edited),
			searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited),
		}})
	})
	f.Handle("/open-apis/sheets/v3/spreadsheets/sht000000000008xxxxxxx/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
		if !allowSheets {
			syncreadtest.WriteCode(w, http.StatusForbidden, 99991672, "missing scope sheets:spreadsheet:readonly")
			return
		}
		syncreadtest.WriteData(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "S1", "resource_type": "sheet"}}})
	})
	f.Data("/open-apis/sheets/v2/spreadsheets/sht000000000008xxxxxxx/values/s1!A1:T200", map[string]any{
		"valueRange": map[string]any{"values": [][]any{{"A"}, {"1"}}},
	})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			personalMeta("dox000000000012xxxxxxxxxxxx", "docx"), personalMeta("dox000000000044xxxxxxxxxxxx", "docx"),
			personalMeta("sht000000000008xxxxxxx", "sheets"),
		}})
	})
	for _, tok := range []string{"dox000000000013xxxxxxxxxxxx", "dox000000000012xxxxxxxxxxxx", "dox000000000044xxxxxxxxxxxx", "dox000000000043xxxxxxxxxxxx"} {
		syncreadtest.DocxDoc(f, tok, 3, "body "+tok)
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	b.AuthorizedAt = syncreadtest.Now.Add(-time.Hour)
	idx := newMemIndex()
	queueRaw, _ := queueForBinding(b, authEpoch(b), []pendingLink{
		{Token: "dox000000000012xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000012xxxxxxxxxxxx"},
		{Token: "dox000000000044xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000044xxxxxxxxxxxx"},
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{wire.PendingLinksCursor: queueRaw}, idx)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string][]string{
		wire.KeyDoc + "dox000000000013xxxxxxxxxxxx": {wire.SignalAuthored, wire.SignalViewed},
		wire.KeyDoc + "dox000000000012xxxxxxxxxxxx": {wire.SignalMentions, wire.SignalAuthored},
		wire.KeyDoc + "dox000000000044xxxxxxxxxxxx": {wire.SignalMentions, wire.SignalViewed},
		wire.KeyDoc + "dox000000000043xxxxxxxxxxxx": {wire.SignalAuthored, wire.SignalViewed},
	}
	for key, wantSigs := range want {
		d, ok := docByKey(res.Docs, key)
		if !ok {
			t.Fatalf("missing %s", key)
		}
		if !slices.Equal(d.Signals, wantSigs) {
			t.Errorf("%s signals = %v, want %v", key, d.Signals, wantSigs)
		}
	}

	// The viewed sheet deferred for missing sheets scope stays tagged as viewed when the scope is later granted,
	// rather than being promoted to mentions just because it waited in links_queue.
	allowSheets = true
	b.AuthorizedAt = syncreadtest.Now.Add(time.Minute)
	clk.Advance(2 * time.Minute)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	sht, ok := docByKey(res2.Docs, wire.KeyDoc+"sht000000000008xxxxxxx")
	if !ok {
		t.Fatalf("expected sht000000000008xxxxxxx after scope grant, got %+v", res2.Docs)
	}
	if !slices.Equal(sht.Signals, []string{wire.SignalViewed}) {
		t.Errorf("deferred viewed sheet signals = %v, want [viewed]", sht.Signals)
	}
	if entries := sourceEntries(sht.Sources); !slices.Equal(entries, []string{wire.EntryDocSearch}) {
		t.Errorf("deferred viewed sheet source entries = %v, want [doc_search]", entries)
	}
}

func sourceEntries(refs []wire.SourceRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref.Entry)
	}
	return out
}

// Regression test for scope-deferred non-message documents across later revisions:
//  1. A viewed-only sheet discovered via open_time doc_search and deferred for a missing scope keeps EntryDocSearch
//     (not EntryMessage) in the persisted index once recovered, so a later revision still emits [viewed] without a
//     spurious mentions signal, and a subsequent real message link at the same revision promotes it to [mentions].
//  2. An authored sheet discovered via personal Drive and deferred for a missing scope keeps EntryDrive in the index
//     once recovered, so a later open_time revision preserves [authored viewed] without adding mentions.
//  3. A scope-deferred doc_search sheet that is also referenced in a chat message while waiting keeps both entries
//     and preserves [mentions viewed] on later revisions.
func TestDocSignalsScopeDeferredPreservesSignalsAcrossRevisions(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	otherOwner := "ou_other"
	edited1 := syncreadtest.Now.Add(-10 * time.Minute)
	edited2 := syncreadtest.Now.Add(15 * time.Minute)
	allowSheets := false
	driveEnabled := true
	searchRev := 1
	sheetVal := "v1"

	f.Handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if !driveEnabled || r.URL.Query().Get("folder_token") != "" {
			syncreadtest.WriteData(w, map[string]any{"files": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"files": []any{
			map[string]any{
				"token": "sht000000000003xxxxxxx", "name": "My Deferred Sheet", "type": "sheet",
				"url": "https://tenant.feishu.cn/sheets/sht000000000003xxxxxxx", "modified_time": syncreadtest.Secs(edited1),
			},
		}})
	})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	f.Handle(syncreadtest.MinuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteData(w, map[string]any{"items": []any{}})
	})
	w0Start := syncreadtest.Now.Add(-docSearchWindow).Unix()
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if mode == "creator" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		if searchRev == 1 {
			if ws != w0Start {
				syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited1),
				searchUnitWithMeta("DOC", "sht000000000002xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", otherOwner, edited1),
			}})
			return
		}
		if searchRev != 2 {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		// Incremental revision 2 discovered via open_time doc_search for all three sheets.
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited2),
			searchUnitWithMeta("DOC", "sht000000000003xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000003xxxxxxx", otherOwner, edited2),
			searchUnitWithMeta("DOC", "sht000000000002xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", otherOwner, edited2),
		}})
	})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		// Scope recovery reads the first revision. The later edit starts with the next search.
		viewedEdited := edited1
		if searchRev >= 2 {
			viewedEdited = edited2
		}
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			personalMeta("sht000000000003xxxxxxx", "sheets"),
			map[string]any{
				"doc_token": "sht000000000008xxxxxxx", "doc_type": "sheet", "title": "sht000000000008xxxxxxx",
				"owner_id": otherOwner, "latest_modify_time": syncreadtest.Secs(viewedEdited),
				"url": "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx",
			},
			map[string]any{
				"doc_token": "sht000000000002xxxxxxx", "doc_type": "sheet", "title": "sht000000000002xxxxxxx",
				"owner_id": otherOwner, "latest_modify_time": syncreadtest.Secs(edited1),
				"url": "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx",
			},
		}})
	})
	for _, tok := range []string{"sht000000000008xxxxxxx", "sht000000000003xxxxxxx", "sht000000000002xxxxxxx"} {
		tok := tok
		f.Handle("/open-apis/sheets/v3/spreadsheets/"+tok+"/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
			if !allowSheets {
				syncreadtest.WriteCode(w, http.StatusForbidden, 99991672, "missing scope sheets:spreadsheet:readonly")
				return
			}
			syncreadtest.WriteData(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "S1", "resource_type": "sheet"}}})
		})
		f.Handle("/open-apis/sheets/v2/spreadsheets/"+tok+"/values/s1!A1:T200", func(w http.ResponseWriter, _ *http.Request) {
			syncreadtest.WriteData(w, map[string]any{"valueRange": map[string]any{"values": [][]any{{"Col"}, {sheetVal}}}})
		})
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	b.AuthorizedAt = syncreadtest.Now.Add(-time.Hour)
	idx := newMemIndex()

	// Run 1: sheets scope missing -> all three sheets are deferred via deferForScope; shtDeferredAndLinked is also
	// queued from a message link before recovery.
	seedQueue, _ := queueForBinding(b, authEpoch(b), []pendingLink{
		{Token: "sht000000000002xxxxxxx", ObjType: "sheet", URL: "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", Status: linkStatusScopeMissing, RetryAfter: syncreadtest.Now.Add(time.Hour).Unix()},
	})
	res1, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{wire.PendingLinksCursor: seedQueue}, idx)
	if err != nil {
		t.Fatal(err)
	}
	q1 := parsePendingLinksState(res1.Cursors[wire.PendingLinksCursor])
	byTok := map[string]pendingLink{}
	for _, it := range q1.Items {
		byTok[it.Token] = it
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000008xxxxxxx"])); !slices.Equal(got, []string{wire.EntryDocSearch}) {
		t.Fatalf("run 1 sht000000000008xxxxxxx entries = %v, want [doc_search]", got)
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000003xxxxxxx"])); !slices.Equal(got, []string{wire.EntryDrive}) {
		t.Fatalf("run 1 sht000000000003xxxxxxx entries = %v, want [drive]", got)
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000002xxxxxxx"])); !slices.Equal(got, []string{wire.EntryMessage, wire.EntryDocSearch}) {
		t.Fatalf("run 1 sht000000000002xxxxxxx entries = %v, want [message_link doc_search]", got)
	}

	// Run 2: sheets scope granted -> queue drains and recovers all three sheets with their originating entries/signals.
	allowSheets = true
	driveEnabled = false // drive cursor already passed edited1; ensure recovery comes from links_queue
	b.AuthorizedAt = syncreadtest.Now.Add(time.Minute)
	clk.Advance(2 * time.Minute)
	cursors := mergeTestCursors(map[string]string{wire.PendingLinksCursor: seedQueue}, res1.Cursors)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res2.Errors) != 0 {
		t.Fatalf("run 2: err=%v errors=%+v", err, res2.Errors)
	}
	if d, ok := docByKey(res2.Docs, wire.KeyDoc+"sht000000000008xxxxxxx"); !ok || d.Revision != edited1.Unix() || !slices.Equal(d.Signals, []string{wire.SignalViewed}) {
		t.Fatalf("run 2 sht000000000008xxxxxxx = %+v (ok=%v), want signals [viewed]", d, ok)
	}
	if got := sourceEntries(idx.recs[wire.KeyDoc+"sht000000000008xxxxxxx"].Sources); !slices.Equal(got, []string{wire.EntryDocSearch}) {
		t.Fatalf("run 2 index sht000000000008xxxxxxx sources = %v, want [doc_search]", got)
	}
	if d, ok := docByKey(res2.Docs, wire.KeyDoc+"sht000000000003xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalAuthored}) {
		t.Fatalf("run 2 sht000000000003xxxxxxx = %+v (ok=%v), want signals [authored]", d, ok)
	}
	if got := sourceEntries(idx.recs[wire.KeyDoc+"sht000000000003xxxxxxx"].Sources); !slices.Equal(got, []string{wire.EntryDrive}) {
		t.Fatalf("run 2 index sht000000000003xxxxxxx sources = %v, want [drive]", got)
	}
	if d, ok := docByKey(res2.Docs, wire.KeyDoc+"sht000000000002xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalMentions, wire.SignalViewed}) {
		t.Fatalf("run 2 sht000000000002xxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}

	// Run 3: a later revision arrives via incremental open_time doc_search.
	// shtViewedDeferred must stay [viewed] (no spurious mentions);
	// shtDriveDeferred must preserve [authored viewed] (no spurious mentions);
	// shtDeferredAndLinked must preserve [mentions viewed].
	searchRev = 2
	sheetVal = "v2"
	clk.Advance(20 * time.Minute)
	cursors = mergeTestCursors(cursors, res2.Cursors)
	res3, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res3.Errors) != 0 {
		t.Fatalf("run 3: err=%v errors=%+v", err, res3.Errors)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"sht000000000008xxxxxxx"); !ok || d.Revision != edited2.Unix() || !slices.Equal(d.Signals, []string{wire.SignalViewed}) {
		t.Errorf("run 3 sht000000000008xxxxxxx = %+v (ok=%v), want signals [viewed] (no spurious mentions)", d, ok)
	}
	if got := sourceEntries(idx.recs[wire.KeyDoc+"sht000000000008xxxxxxx"].Sources); slices.Contains(got, wire.EntryMessage) {
		t.Errorf("run 3 index sht000000000008xxxxxxx unexpectedly carries message_link: %v", got)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"sht000000000003xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalAuthored, wire.SignalViewed}) {
		t.Errorf("run 3 sht000000000003xxxxxxx = %+v (ok=%v), want signals [authored viewed]", d, ok)
	}
	if d, ok := docByKey(res3.Docs, wire.KeyDoc+"sht000000000002xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalMentions, wire.SignalViewed}) {
		t.Errorf("run 3 sht000000000002xxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}

	// Run 4: shtViewedDeferred is now genuinely linked in a chat message at the same revision (edited2) and promotes
	// once to [mentions].
	searchRev = 3
	clk.Advance(5 * time.Minute)
	cursors = mergeTestCursors(cursors, res3.Cursors)
	msgQueue, _ := queueForBinding(b, authEpoch(b), []pendingLink{
		{Token: "sht000000000008xxxxxxx", ObjType: "sheet", URL: "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx"},
	})
	cursors[wire.PendingLinksCursor] = msgQueue
	res4, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res4.Errors) != 0 {
		t.Fatalf("run 4: err=%v errors=%+v", err, res4.Errors)
	}
	if d, ok := docByKey(res4.Docs, wire.KeyDoc+"sht000000000008xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalMentions}) {
		t.Errorf("run 4 sht000000000008xxxxxxx = %+v (ok=%v), want promoted signals [mentions]", d, ok)
	}

	// Verify savePendingLinks prunes a scope-deferred doc already fetched in the same run without injecting
	// EntryMessage, and legacy cursors carrying non-mentions Signals without Entries default to EntryDocSearch.
	sameRunQueue, _ := queueForBinding(b, authEpoch(b), []pendingLink{
		{Token: "shtSameRun", ObjType: "sheet", URL: "https://personal.example.test/sheets/shtSameRun", Entries: []string{wire.EntryDocSearch}, Signals: []string{wire.SignalViewed}},
	})
	rSame := newRun(s.Syncer, b, staticToken("tok"), map[string]string{wire.PendingLinksCursor: sameRunQueue}, idx, syncreadtest.Now.Add(time.Minute))
	rSame.docs[wire.KeyDoc+"shtSameRun"] = &docState{
		kind:    recDoc,
		fetched: true,
		doc:     wire.Doc{Key: wire.KeyDoc + "shtSameRun", Revision: 2, Body: "body"},
		sightings: []sighting{{
			resource: wire.ResDocSearch,
			ref:      rSame.ref(wire.EntryDocSearch),
			revision: 2,
			signals:  []string{wire.SignalViewed},
		}},
	}
	rSame.savePendingLinks()
	if got := sourceEntries(refsOf(rSame.docs[wire.KeyDoc+"shtSameRun"].sightings)); !slices.Equal(got, []string{wire.EntryDocSearch}) {
		t.Errorf("savePendingLinks same-run pruned source entries = %v, want [doc_search]", got)
	}

	legacyViewed := &pendingLink{Token: "shtLegacy", ObjType: "sheet", Signals: []string{wire.SignalViewed}}
	if got := pendingLinkEntries(legacyViewed); !slices.Equal(got, []string{wire.EntryDocSearch}) {
		t.Errorf("legacy viewed pendingLink entries = %v, want [doc_search]", got)
	}
	legacyMsg := &pendingLink{Token: "doxMsg", ObjType: "docx"}
	if got := pendingLinkEntries(legacyMsg); !slices.Equal(got, []string{wire.EntryMessage}) {
		t.Errorf("legacy message pendingLink entries = %v, want [message_link]", got)
	}
}

func ptr[T any](v T) *T { return &v }

// Across runs:
//  1. Updating a document previously seen in Drive or message_link via an incremental open_time search keeps the
//     stronger authored/mentions signal alongside viewed.
//  2. A document previously indexed only via doc_search (viewed) is promoted once at the same revision when later
//     sighted via links_queue (mentions), and is not re-fetched on subsequent runs.
func TestDocSignalsMultiRunPreservationAndPromotion(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	edited := syncreadtest.Now.Add(-5 * time.Minute)
	otherOwner := "ou_other"

	syncreadtest.DocxDoc(f, "dox000000000007xxxxxxxxxxxx", 5, "authored rev 5")
	syncreadtest.DocxDoc(f, "dox000000000026xxxxxxxxxxxx", 5, "linked rev 5")
	syncreadtest.DocxDoc(f, "dox000000000054xxxxxxxxxxxx", 4, "viewed rev 4")
	f.Handle(syncreadtest.DocSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode == "creator" {
			syncreadtest.WriteData(w, map[string]any{"res_units": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000007xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000007xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000026xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000026xxxxxxxxxxxx", otherOwner, edited),
		}})
	})
	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			map[string]any{"doc_token": "dox000000000054xxxxxxxxxxxx", "doc_type": "docx", "title": "Viewed Then Linked", "owner_id": otherOwner, "latest_modify_time": syncreadtest.Secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000054xxxxxxxxxxxx"},
		}})
	})

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierDocs)
	idx := newMemIndex()
	idx.recs[wire.KeyDoc+"dox000000000007xxxxxxxxxxxx"] = wire.IndexRecord{
		Key: wire.KeyDoc + "dox000000000007xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("rev 4"),
		Sources: []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryDrive}},
	}
	idx.recs[wire.KeyDoc+"dox000000000026xxxxxxxxxxxx"] = wire.IndexRecord{
		Key: wire.KeyDoc + "dox000000000026xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("rev 4"),
		Sources: []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryMessage}},
	}
	idx.recs[wire.KeyDoc+"dox000000000054xxxxxxxxxxxx"] = wire.IndexRecord{
		Key: wire.KeyDoc + "dox000000000054xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("viewed rev 4"),
		Sources: []wire.SourceRef{{Channel: wire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: wire.EntryDocSearch}},
	}

	searchDone, _ := json.Marshal(docSearchProgress{Version: searchProgressV2, Done: true, Since: syncreadtest.Now.Add(-time.Hour).Unix()})
	queueRaw, _ := queueForBinding(b, "", []pendingLink{
		{Token: "dox000000000054xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000054xxxxxxxxxxxx"},
	})
	cursors := map[string]string{
		wire.ResDocSearch:       string(searchDone),
		wire.PendingLinksCursor: queueRaw,
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000007xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalAuthored, wire.SignalViewed}) {
		t.Errorf("dox000000000007xxxxxxxxxxxx = %+v (ok=%v), want signals [authored viewed]", d, ok)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000026xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalMentions, wire.SignalViewed}) {
		t.Errorf("dox000000000026xxxxxxxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}
	if d, ok := docByKey(res.Docs, wire.KeyDoc+"dox000000000054xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{wire.SignalMentions}) {
		t.Errorf("dox000000000054xxxxxxxxxxxx = %+v (ok=%v), want promoted with [mentions]", d, ok)
	}
	blocksAfterPromotion := f.Count("/open-apis/docx/v1/documents/dox000000000054xxxxxxxxxxxx/blocks")
	if blocksAfterPromotion != 1 {
		t.Fatalf("dox000000000054xxxxxxxxxxxx blocks fetched %d times, want 1", blocksAfterPromotion)
	}

	// Re-queuing the already-promoted document at the same revision must not re-fetch or re-emit it.
	clk.Advance(time.Hour)
	cursors2 := map[string]string{
		wire.ResDocSearch:       res.Cursors[wire.ResDocSearch],
		wire.PendingLinksCursor: queueRaw,
	}
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors2, idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, again := docByKey(res2.Docs, wire.KeyDoc+"dox000000000054xxxxxxxxxxxx"); again {
		t.Error("already-promoted doc was emitted again at the same revision")
	}
	if got := f.Count("/open-apis/docx/v1/documents/dox000000000054xxxxxxxxxxxx/blocks"); got != blocksAfterPromotion {
		t.Errorf("already-promoted doc body re-fetched: %d -> %d", blocksAfterPromotion, got)
	}
}
