package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestSubmittedWritesOverlapAndRecover(t *testing.T) {
	f, e := newFake(t)
	f.pauseRetain = true
	a := fixtureGlobalRetain("first", "Ordinary shared note", "shared_with_workers")
	b := fixtureGlobalRetain("second", "Ordinary private note", "assistant_only")
	a.Async, b.Async = true, true
	for _, p := range []retainRequest{a, b} {
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "submitted" || r.ProviderOperation == "" {
			t.Fatalf("submit: %+v %v", r, err)
		}
	}
	f.mu.Lock()
	n := f.submissions
	f.pauseRetain = false
	f.mu.Unlock()
	if n != 2 {
		t.Fatalf("submissions=%d", n)
	}
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	for _, p := range []retainRequest{b, a} {
		r, err := restarted.operationReceipt(t.Context(), receiptRequest{access: access{partition: p.partition, Scopes: []scope{p.Scope}, Visibility: []string{p.Visibility}}, OperationID: p.OperationID})
		mustComplete(t, r, err)
	}
	page, err := restarted.answerEntries(t.Context(), entriesV2Params("", nil, "ordinary"))
	if err != nil || len(page.Entries) != 1 || page.Entries[0].SourceRef != a.Source.ID {
		t.Fatalf("shared visibility: %+v %v", page, err)
	}
	req := ext.MemoryForgetParams{OwnerID: a.OwnerID, SpaceID: a.SpaceID, DatasetID: a.DatasetID, Source: ext.MemoryRetainSourceRef(a.Source), Scope: ext.MemoryRetainScope(a.Scope), Visibility: a.Visibility, PurgeID: "remove-first"}
	for i, check := range []bool{true, false, true} {
		req.Readback = check
		r, err := restarted.forget(t.Context(), req)
		if err != nil || r.Remaining == nil || (*r.Remaining == 0) != (i > 0) {
			t.Fatalf("forget: %+v %v", r, err)
		}
	}
}
