package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestInboxReconcileOverride(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	item := record.InboxItem{ID: "example:1", Last: "1", TriagedAt: "1", Source: "example", Kind: assistant.KindBot, Tier: record.TierFYI, UpdatedAt: now, StartedAt: now,
		Agent:         &record.InboxAgent{State: record.AgentDrafted, Draft: "legacy reply"},
		Suggestion:    &record.InboxSuggestion{Kind: record.SuggestTodo, Version: 1, Text: "stale"},
		OwnerResponse: &connectorwire.OwnerResponse{Position: "2"},
		Follow:        &assistant.InboxFollow{Next: "Await confirmation", Due: true, CheckAt: &now}}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	st := &failingReconcileStore{items: map[string][]byte{item.ID: raw}}
	service := func() *assistant.Service {
		return assistant.New(assistant.Options{Hub: &testHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	}
	svc := service()
	call := func(req w.InboxReconcileRequest, wantErr string) w.InboxReconcileResult {
		t.Helper()
		args, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		res := svc.Tool(t.Context(), assistant.ToolCall{SessionID: "main", Name: inboxreconcile.ToolName, Arguments: args})
		text := res.Content[0].Text
		if res.IsError != (wantErr != "") || !strings.Contains(text, wantErr) {
			t.Fatalf("want error %q, got %s", wantErr, text)
		}
		var result w.InboxReconcileResult
		if !res.IsError {
			if err := json.Unmarshal([]byte(text), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	read := func() record.InboxItem {
		t.Helper()
		st.mu.Lock()
		defer st.mu.Unlock()
		var it record.InboxItem
		if err := json.Unmarshal(st.items[item.ID], &it); err != nil {
			t.Fatal(err)
		}
		return it
	}
	req := w.InboxReconcileRequest{Action: w.InboxReconcileDone, ItemID: w.ExternalInboxItemID(item.ID), Version: record.VersionOf(&item), Reason: "Resolved elsewhere", EvidenceRef: "ticket-1", ResolvedAt: now.Format(time.RFC3339)}
	call(req, "pending suggestion")
	if err := st.PutSetting(t.Context(), "assistant", map[string]bool{"inbox_reconcile_override": true}); err != nil {
		t.Fatal(err)
	}
	svc = service()
	missing := req
	missing.EvidenceRef = ""
	call(missing, "evidence")
	missing = req
	missing.Reason = ""
	call(missing, "reason")
	result := call(req, "")
	closed := read()
	if result.ReconcileID == "" || closed.DoneAt == nil || record.CurrentSuggestion(&closed) != nil || closed.OwnerResponse != nil || closed.Follow == nil || closed.Follow.Due || closed.Follow.CheckAt != nil {
		t.Fatalf("unexpected closure: %+v", closed)
	}
	detail := closed.Chain[len(closed.Chain)-1].Detail
	if !strings.HasPrefix(detail, "override=true · ") || !strings.Contains(detail, req.EvidenceRef) {
		t.Fatalf("audit: %q", detail)
	}
	undo := w.InboxReconcileRequest{Action: w.InboxReconcileUndo, ItemID: req.ItemID, ReconcileID: "wrong"}
	call(undo, "does not match")
	undo.ReconcileID = result.ReconcileID
	reopened := call(undo, "")
	after := read()
	if !reopened.Changed || !after.Open() {
		t.Fatal("did not reopen current closure")
	}
}
