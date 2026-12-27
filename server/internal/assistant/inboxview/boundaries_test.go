package inboxview_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestLarkRefStripsHandoffSuffix(t *testing.T) {
	t.Run("chat handoff without topic", func(t *testing.T) {
		ref := inboxview.LarkRef("", 1, connector.InboxThing{
			Thread: "larkcli:chat:oc_example_chat:handoff:om_example_request",
		})
		if ref.Container != inboxview.ExternalNode("chat", "oc_example_chat") || ref.Item != (assistantwire.ExternalRefNode{}) {
			t.Fatalf("LarkRef = %+v, want container=chat/oc_example_chat and empty item", ref)
		}
	})

	t.Run("topic handoff preserves topic and drops handoff suffix", func(t *testing.T) {
		ref := inboxview.LarkRef("", 1, connector.InboxThing{
			Thread: "larkcli:chat:oc_example_chat:thread:omt_example_topic:handoff:om_example_request",
		})
		if ref.Container != inboxview.ExternalNode("chat", "oc_example_chat") ||
			ref.Item != inboxview.ExternalNode("thread", "omt_example_topic") {
			t.Fatalf("LarkRef = %+v, want container=chat/oc_example_chat item=thread/omt_example_topic", ref)
		}
	})

	t.Run("topic release preserves topic and drops release suffix", func(t *testing.T) {
		ref := inboxview.LarkRef("", 1, connector.InboxThing{
			Thread: "larkcli:chat:oc_example_chat:thread:omt_example_topic:release:rel_1",
		})
		if ref.Container != inboxview.ExternalNode("chat", "oc_example_chat") ||
			ref.Item != inboxview.ExternalNode("thread", "omt_example_topic") {
			t.Fatalf("LarkRef = %+v, want container=chat/oc_example_chat item=thread/omt_example_topic", ref)
		}
	})
}

func TestConnectorChatIDStripsSubThreadSuffix(t *testing.T) {
	cases := []struct {
		name   string
		source string
		thread string
		want   string
	}{
		{"topic suffix", "larkcli", "larkcli:chat:oc_chat_1:thread:omt_topic_1", "oc_chat_1"},
		{"handoff suffix", "larkcli", "larkcli:chat:oc_chat_1:handoff:om_req_1", "oc_chat_1"},
		{"release suffix", "larkcli", "larkcli:chat:oc_chat_1:release:rel_1", "oc_chat_1"},
		{"empty chat id before suffix", "larkcli", "larkcli:chat::thread:omt_topic_1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxview.ConnectorChatID(tc.source, tc.thread, nil); got != tc.want {
				t.Fatalf("ConnectorChatID(%q, %q) = %q, want %q", tc.source, tc.thread, got, tc.want)
			}
			wantKB := ""
			if tc.want != "" {
				wantKB = kb.ChatID(tc.source, tc.want)
			}
			if got := inboxview.ConnectorKBChat(tc.source, tc.thread, nil, "", false); got != wantKB {
				t.Fatalf("ConnectorKBChat(%q, %q) = %q, want %q", tc.source, tc.thread, got, wantKB)
			}
		})
	}
}

func TestProjectPersonalTodoTombstoneDedupAndIDScope(t *testing.T) {
	now := time.Now().UTC()
	refInScope := assistantwire.ExternalRef{
		Provider:  "github",
		Container: inboxview.ExternalNode("repository", "org/in-scope"),
		Item:      inboxview.ExternalNode("pull_request", "1"),
	}
	refOutOfScope := assistantwire.ExternalRef{
		Provider:  "github",
		Container: inboxview.ExternalNode("repository", "org/out-of-scope"),
		Item:      inboxview.ExternalNode("pull_request", "2"),
	}

	hints := inboxview.Hints{
		"item-in":  inboxview.NewItem([]assistantwire.ExternalRef{refInScope}, "", ""),
		"item-out": inboxview.NewItem([]assistantwire.ExternalRef{refOutOfScope}, "todo-out-fwd", "todo-out-ag"),
	}
	rows := []db.InboxTodoLink{
		// Active personal backlink duplicated across two rows: must be emitted once.
		{InboxItem: "item-in", Todo: "todo-keep", Backlink: true, Captured: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		{InboxItem: "item-in", Todo: "todo-keep", Backlink: true, Captured: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		// Rejected tombstone on a personal backlink: must suppress LinkedPersonalTodos as well as LinkedTasks.
		{InboxItem: "item-in", Todo: "todo-rejected", Backlink: true, Captured: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		{InboxItem: "item-in", Todo: "todo-rejected", LinkID: "lnk-rej", State: db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &now},
		// Out-of-scope row returned by reader: must not be queried or projected.
		{InboxItem: "item-out", Todo: "todo-out-link", LinkID: "lnk-out", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
	}

	var queriedRefs []assistantwire.ExternalRef
	var queriedTodos map[string]bool
	got, err := inboxview.Project(
		t.Context(),
		i18n.En,
		[]string{"item-in"},
		hints,
		func(context.Context, []string) ([]db.InboxTodoLink, error) { return rows, nil },
		func(_ context.Context, refs []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error) {
			queriedRefs = append(queriedRefs, refs...)
			return nil, nil
		},
		func(_ context.Context, todoIDs, _ map[string]bool) (inboxview.TaskBatch, error) {
			queriedTodos = todoIDs
			return inboxview.NewTaskBatch(
				map[string]assistantwire.TaskSummary{
					"todo-out-fwd":  {ID: "todo-out-fwd", Title: "Out fwd", Phase: assistantwire.CoreTaskPhaseWorking},
					"todo-out-ag":   {ID: "todo-out-ag", Title: "Out ag", Phase: assistantwire.CoreTaskPhaseWorking},
					"todo-out-link": {ID: "todo-out-link", Title: "Out link", Phase: assistantwire.CoreTaskPhaseWorking},
				},
				map[string]assistantwire.InboxLinkedPersonalTodo{
					"todo-keep":     {ID: "todo-keep", Title: "Keep personal"},
					"todo-rejected": {ID: "todo-rejected", Title: "Rejected personal"},
				},
			), nil
		},
	)
	if err != nil {
		t.Fatalf("Project failed: %v", err)
	}
	if _, leaked := got["item-out"]; leaked {
		t.Fatalf("out-of-scope item leaked into Project output: %+v", got["item-out"])
	}
	if slices.Contains(queriedRefs, refOutOfScope) {
		t.Fatalf("out-of-scope ExternalRef queried in bindings: %+v", queriedRefs)
	}
	for _, forbidden := range []string{"todo-out-fwd", "todo-out-ag", "todo-out-link"} {
		if queriedTodos[forbidden] {
			t.Fatalf("out-of-scope todo %s queried in summaries: %+v", forbidden, queriedTodos)
		}
	}
	wantPersonal := []assistantwire.InboxLinkedPersonalTodo{{ID: "todo-keep", Title: "Keep personal"}}
	if !reflect.DeepEqual(got["item-in"].LinkedPersonalTodos, wantPersonal) {
		t.Fatalf("LinkedPersonalTodos = %+v, want %+v", got["item-in"].LinkedPersonalTodos, wantPersonal)
	}
}

func TestAppendProjectionsEmptyObjectAndWhitespaceSafety(t *testing.T) {
	proj := map[string]assistantwire.InboxItemProjection{
		"empty":   {LinkedTasks: []assistantwire.InboxLinkedTask{{ID: "t1", Title: "Task"}}},
		"newline": {LinkedTasks: []assistantwire.InboxLinkedTask{{ID: "t2", Title: "Task 2"}}},
		"short":   {LinkedTasks: []assistantwire.InboxLinkedTask{{ID: "t3", Title: "Task 3"}}},
	}
	raws := [][]byte{
		[]byte(`{}`),
		[]byte("{\"id\":\"newline\"}\n"),
		[]byte(""),
	}
	ids := []string{"empty", "newline", "short"}
	inboxview.AppendProjections(raws, ids, proj)

	var emptyDoc map[string]any
	if err := json.Unmarshal(raws[0], &emptyDoc); err != nil {
		t.Fatalf("empty object projection produced invalid JSON %q: %v", raws[0], err)
	}
	var newlineDoc map[string]any
	if err := json.Unmarshal(raws[1], &newlineDoc); err != nil {
		t.Fatalf("trailing-newline object projection produced invalid JSON %q: %v", raws[1], err)
	}
	if newlineDoc["id"] != "newline" {
		t.Fatalf("decoded id = %v, want newline", newlineDoc["id"])
	}
	if len(raws[2]) != 0 {
		t.Fatalf("empty raw bytes unexpectedly modified: %q", raws[2])
	}
}

func TestConnectorRecordIsolatesMutableFields(t *testing.T) {
	prev := &assistantwire.InboxConnector{
		ReleaseEntity: &connectorwire.ReleaseEntity{
			Platform: "example", Site: "site-a", Scope: "scope-a", ID: "rel-1",
		},
	}
	thing := connector.InboxThing{
		Thread:          "chat:oc_1",
		PreviewMedia:    []connectorwire.ThreadMedia{{Kind: "image", Ref: "img-1"}},
		Tags:            []connector.Tag{{Key: connector.TagChat, Value: "oc_1"}},
		Oncall:          &connectorwire.OncallSignal{Severity: connectorwire.OncallSeverityP0, Chat: "oc_1"},
		OncallCandidate: &connectorwire.OncallSourceCandidate{SenderApp: "app-1", Chat: "oc_1"},
		OwnerPromise:    &connectorwire.OwnerPromise{ChatID: "oc_1", TopicID: "omt_1"},
	}

	got := inboxview.ConnectorRecord(thing, prev)

	// Mutate inputs and previous after ConnectorRecord returns.
	prev.ReleaseEntity.ID = "mutated-prev"
	thing.PreviewMedia[0].Ref = "mutated-img"
	thing.Tags[0].Value = "mutated-tag"
	thing.Oncall.Chat = "mutated-oncall"
	thing.OncallCandidate.Chat = "mutated-cand"
	thing.OwnerPromise.ChatID = "mutated-promise"

	if got.ReleaseEntity == nil || got.ReleaseEntity.ID != "rel-1" {
		t.Fatalf("ReleaseEntity aliased previous: got %+v", got.ReleaseEntity)
	}
	if got.PreviewMedia[0].Ref != "img-1" {
		t.Fatalf("PreviewMedia aliased input: got %+v", got.PreviewMedia)
	}
	if got.Tags[0].Value != "oc_1" {
		t.Fatalf("Tags aliased input: got %+v", got.Tags)
	}
	if got.Oncall == nil || got.Oncall.Chat != "oc_1" {
		t.Fatalf("Oncall aliased input: got %+v", got.Oncall)
	}
	if got.OncallCandidate == nil || got.OncallCandidate.Chat != "oc_1" {
		t.Fatalf("OncallCandidate aliased input: got %+v", got.OncallCandidate)
	}
	if got.OwnerPromise == nil || got.OwnerPromise.ChatID != "oc_1" {
		t.Fatalf("OwnerPromise aliased input: got %+v", got.OwnerPromise)
	}
}

func TestOwnerDirectorySameMachineDeletionAndWhitespaceTrimming(t *testing.T) {
	sameMachine := func(a, b string) bool {
		canon := func(s string) string {
			if s == "mac-legacy" {
				return "mac-canon"
			}
			return s
		}
		return canon(a) == canon(b)
	}

	// Direction with empty machineID inherits defaultMachine ("mac-alive"), and was only deleted on "mac-other".
	// Workspace lane and agent use "mac-canon" while deletion was recorded under alias "mac-legacy".
	dir := inboxview.PopulateOwnerDirectory(
		"Persona",
		"mac-main",
		"mac-alive",
		"main-sess",
		nil,
		[][2]string{
			{"dir-inherit", "mac-other"},
			{"lane-deleted", "mac-legacy"},
			{"agent-deleted", "mac-legacy"},
		},
		sameMachine,
		[]inboxview.DirectionRef{
			inboxview.NewDirectionRef("dir-inherit", "Alive Team", "", "dir-inherit", false, false),
		},
		nil,
	)

	// 1. Direction deleted only on mac-other must stay active on mac-alive.
	name, mid, sid := dir.Resolve(inboxview.NewTaskOwnerHints("dir-inherit", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if name != "Alive Team" || mid != "mac-alive" || sid != "dir-inherit" {
		t.Fatalf("direction deleted on unrelated host was disabled: got (%q, %q, %q)", name, mid, sid)
	}

	// 2. Deleted workspace lane recorded under alias mac-legacy must be skipped when queried as mac-canon.
	name, mid, sid = dir.Resolve(
		inboxview.NewTaskOwnerHints("", "", "", "", ""),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-canon", LaneSessionID: "lane-deleted"},
	)
	if sid == "lane-deleted" || mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("deleted workspace lane via machine alias was not blocked: got (%q, %q, %q)", name, mid, sid)
	}

	// 3. Deleted active agent recorded under alias mac-legacy must be skipped when queried as mac-canon.
	name, mid, sid = dir.Resolve(
		inboxview.NewTaskOwnerHints("", "", "", "mac-canon", "agent-deleted"),
		db.TaskWorkspaceProgressRow{},
	)
	if sid == "agent-deleted" || mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("deleted agent via machine alias was not blocked: got (%q, %q, %q)", name, mid, sid)
	}

	// 4. Whitespace-only machine/session IDs must never produce a broken half-pair.
	name, mid, sid = dir.Resolve(
		inboxview.NewTaskOwnerHints("", "", "", "   ", "sess-only"),
		db.TaskWorkspaceProgressRow{},
	)
	if mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("whitespace agent machineID leaked through: got (%q, %q, %q)", name, mid, sid)
	}
	blankMain := inboxview.NewOwnerDirectory(nil, "Persona", "   ", "main-sess")
	_, mid, sid = blankMain.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if mid != "" || sid != "" {
		t.Fatalf("whitespace mainMachineID emitted half-pair: got (%q, %q)", mid, sid)
	}
}

func TestReadFitPrioritizesActionsAndDoesNotMutateInputSlices(t *testing.T) {
	r := inboxview.StartRead(true)
	at := time.Unix(1_700_000_000, 0).UTC()
	rows := map[string]*struct {
		at     time.Time
		action bool
	}{
		"a1": {at: at.Add(3 * time.Second), action: true},
		"a2": {at: at.Add(2 * time.Second), action: true},
		"a3": {at: at.Add(time.Second), action: true},
		"n1": {at: at.Add(4 * time.Second), action: false},
	}
	inboxview.SelectInitial(r, rows, func(*struct {
		at     time.Time
		action bool
	}) bool {
		return true
	}, func(v *struct {
		at     time.Time
		action bool
	}) (time.Time, bool) {
		return v.at, v.action
	})

	origIDs := []string{"n1", "a1", "a2", "a3"}
	ids := slices.Clone(origIDs)
	raws := [][]byte{
		bytes.Repeat([]byte("n"), 10_000),
		bytes.Repeat([]byte("a"), 120_000),
		bytes.Repeat([]byte("b"), 120_000),
		bytes.Repeat([]byte("c"), 10_000),
	}
	keptIDs, keptRaws := r.Fit(ids, raws)

	// Once action a2 overflows the 230_000-byte budget, non-action n1 must NOT be admitted ahead of dropped actions.
	if !slices.Equal(keptIDs, []string{"a1"}) || len(keptRaws) != 1 {
		t.Fatalf("Fit admitted non-action after action budget overflow: keptIDs=%v", keptIDs)
	}
	// Caller's input slice must remain intact.
	if !slices.Equal(ids, origIDs) {
		t.Fatalf("Fit mutated caller ids slice: got %v, want %v", ids, origIDs)
	}
	// Nil receiver must not panic.
	var nilRead *inboxview.Read
	gotIDs, gotRaws := nilRead.Fit(origIDs, raws)
	if !slices.Equal(gotIDs, origIDs) || len(gotRaws) != len(raws) {
		t.Fatalf("nil Read.Fit altered slices: %v", gotIDs)
	}
}

func TestReadAnswerFirstNeverEmitsDeltaAndWriteListPreservesTriage(t *testing.T) {
	var snaps inboxview.Snapshots
	now := time.Unix(1_700_000_000, 0).UTC()
	shape := inboxview.NewShape(true, false, false, false, i18n.En)

	// Seed an existing snapshot cursor for the same shape.
	prev := snaps.Note(shape, []string{"old-1"}, [][]byte{[]byte(`{"id":"old-1"}`)}, now)
	cursor := snaps.Cursor(prev)

	// Cold first-subset read with a matching cursor must never claim delta=true.
	r := inboxview.StartRead(true)
	r.Listed()
	rec := httptest.NewRecorder()
	r.Answer(rec, &snaps, shape, cursor, []string{"row-1"}, [][]byte{[]byte(`{"id":"row-1"}`)}, now, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body struct {
		Delta   bool              `json:"delta"`
		Items   []json.RawMessage `json:"items"`
		Removed []json.RawMessage `json:"removed"`
		Triage  any               `json:"triage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON response %q: %v", rec.Body.String(), err)
	}
	if body.Delta {
		t.Fatalf("first-subset Answer emitted delta=true: %s", rec.Body.String())
	}

	// WriteList must not overwrite spare capacity in caller's triage backing array and must emit valid JSON for empty triage.
	backing := []byte(`{"pending":0}EXTRA`)
	triage := backing[:13] // cap > len
	w1 := httptest.NewRecorder()
	if !inboxview.WriteList(w1, [][]byte{[]byte(`{"id":"row-1"}`)}, now, triage, nil) {
		t.Fatal("WriteList returned false")
	}
	if string(backing[13:]) != "EXTRA" {
		t.Fatalf("WriteList mutated caller triage backing array: %q", string(backing))
	}
	w2 := httptest.NewRecorder()
	if !inboxview.WriteList(w2, nil, now, nil, nil) {
		t.Fatal("WriteList(empty triage) returned false")
	}
	var doc map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &doc); err != nil {
		t.Fatalf("WriteList(empty triage) produced invalid JSON %q: %v", w2.Body.String(), err)
	}
}

func TestCurrentAndSingleEditNilHintsAliasingAndZeroTimeCut(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	shape := inboxview.NewShape(true, false, true, false, i18n.En)

	// 1. Nil hints must not panic on LookupList, Commit, or Splice.
	var memo inboxview.ListMemo[memoTestItem]
	itemA := &memoTestItem{ID: "a", Title: "v1", UpdatedAt: now}
	items := map[string]*memoTestItem{"a": itemA}
	r1 := inboxview.StartRead(false)
	if _, _, hit := memo.LookupList(r1, shape, len(items), now.Add(-time.Hour), nil); hit {
		t.Fatal("unexpected hit")
	}
	b1 := memo.BeginBatch(1, 1, false)
	r1.Observe(itemA.ID, "mail", nil)
	memo.Reserve(b1, itemA.ID, itemA, itemA.UpdatedAt, cloneMemoTestItem, nil)
	ids1, out1, enc1, ok := b1.Encode(true, r1, nil, leanMemoTestItem)
	if !ok {
		t.Fatal("encode failed")
	}
	memo.Commit(enc1, b1.Misses(), r1, ids1, out1, nil)
	if _, _, hit := memo.LookupList(inboxview.StartRead(false), shape, len(items), now.Add(-time.Hour), nil); !hit {
		t.Fatal("expected hit with nil hints")
	}

	// Single edit with nil hints must also succeed without panicking.
	itemA.Title = "v2"
	memo.Forget(itemA.ID)
	r2 := inboxview.StartRead(false)
	memo.LookupList(r2, shape, len(items), now.Add(-time.Hour), nil)
	subset := inboxview.SingleEdit(r2, items, func(*memoTestItem) (string, bool) { return "mail", true }, func(it *memoTestItem) time.Time { return it.UpdatedAt })
	if len(subset) != 1 {
		t.Fatalf("expected SingleEdit subset of 1, got %d", len(subset))
	}
	b2 := memo.BeginBatch(1, 1, false)
	memo.Reserve(b2, itemA.ID, itemA, itemA.UpdatedAt, cloneMemoTestItem, nil)
	ids2, out2, enc2, ok := b2.Encode(true, r2, nil, leanMemoTestItem)
	if !ok || !bytes.Contains(out2[0], []byte(`"title":"v2"`)) {
		t.Fatalf("single edit with nil hints failed: ok=%v out=%q", ok, out2)
	}
	memo.Commit(enc2, b2.Misses(), r2, ids2, out2, nil)

	// 2. Hints returned by LookupList must be isolated from Current's cached Hints map.
	var memo2 inboxview.ListMemo[memoTestItem]
	r3 := inboxview.StartRead(false)
	hPublish := inboxview.Hints{"a": inboxview.NewItem(nil, "orig-fwd", "")}
	memo2.LookupList(r3, shape, 1, now.Add(-time.Hour), &hPublish)
	r3.Observe("a", "mail", nil)
	memo2.Commit(nil, 0, r3, []string{"a"}, [][]byte{[]byte(`{"id":"a"}`)}, &hPublish)
	// Mutate caller's map after Publish.
	hPublish.Capture("poison-publish", inboxview.NewItem(nil, "bad", ""))

	var hHit1 inboxview.Hints
	if _, _, hit := memo2.LookupList(inboxview.StartRead(false), shape, 1, now.Add(-time.Hour), &hHit1); !hit {
		t.Fatal("expected hit on memo2")
	}
	if _, poisoned := hHit1["poison-publish"]; poisoned {
		t.Fatalf("mutating caller hints after Publish corrupted Current cache: %+v", hHit1)
	}
	// Mutate caller's map after Lookup hit.
	hHit1.Capture("poison-lookup", inboxview.NewItem(nil, "bad", ""))
	var hHit2 inboxview.Hints
	if _, _, hit := memo2.LookupList(inboxview.StartRead(false), shape, 1, now.Add(-time.Hour), &hHit2); !hit {
		t.Fatal("expected second hit on memo2")
	}
	if _, poisoned := hHit2["poison-lookup"]; poisoned {
		t.Fatalf("mutating caller hints after Lookup hit corrupted Current cache: %+v", hHit2)
	}

	// 3. SingleEdit must not panic when a prior ID is absent from items or when Splice gets empty raws.
	var memo3 inboxview.ListMemo[memoTestItem]
	itemB := &memoTestItem{ID: "b", Title: "b1", UpdatedAt: now.Add(-time.Second)}
	two := map[string]*memoTestItem{"a": itemA, "b": itemB}
	r4 := inboxview.StartRead(false)
	var h4 inboxview.Hints
	memo3.LookupList(r4, shape, len(two), now.Add(-time.Hour), &h4)
	r4.Observe("a", "mail", nil)
	r4.Observe("b", "mail", nil)
	memo3.Commit(nil, 0, r4, []string{"a", "b"}, [][]byte{[]byte(`{"id":"a"}`), []byte(`{"id":"b"}`)}, &h4)
	memo3.Forget("a")
	// Replace "b" with "c" without calling Forget("b") so len stays 2 while "b" is missing.
	skewed := map[string]*memoTestItem{"a": itemA, "c": {ID: "c", UpdatedAt: now}}
	r5 := inboxview.StartRead(false)
	var h5 inboxview.Hints
	memo3.LookupList(r5, shape, len(skewed), now.Add(-time.Hour), &h5)
	if sub := inboxview.SingleEdit(r5, skewed, func(*memoTestItem) (string, bool) { return "mail", true }, func(it *memoTestItem) time.Time { return it.UpdatedAt }); sub != nil {
		t.Fatalf("expected SingleEdit fallback nil when prior ID is missing, got %v", sub)
	}

	// Empty raws passed to Splice after SingleEdit must not panic.
	r6 := inboxview.StartRead(false)
	var h6 inboxview.Hints
	memo3.LookupList(r6, shape, len(two), now.Add(-time.Hour), &h6)
	if sub := inboxview.SingleEdit(r6, two, func(*memoTestItem) (string, bool) { return "mail", true }, func(it *memoTestItem) time.Time { return it.UpdatedAt }); len(sub) != 1 {
		t.Fatalf("expected SingleEdit subset of 1, got %v", sub)
	}
	gotIDs, gotRaws := r6.Splice(nil, nil, &h6)
	if len(gotIDs) != 0 || len(gotRaws) != 0 {
		t.Fatalf("expected empty splice fallback, got ids=%v raws=%v", gotIDs, gotRaws)
	}

	// 4. Zero-time DoneCut and Current nextDone must still enforce limit and expiry.
	zeroTime := time.Time{}
	doneItems := map[string]*memoTestItem{
		"d1": {ID: "d1", DoneAt: &zeroTime},
		"d2": {ID: "d2", DoneAt: &zeroTime},
	}
	cut := inboxview.ComputeDoneCut(doneItems, zeroTime, true, 1, func(it *memoTestItem) (string, *time.Time, bool) {
		return it.ID, it.DoneAt, false
	})
	if cut.IsZero() {
		t.Fatal("ComputeDoneCut returned IsZero()=true for active zero-time cut")
	}
	if cut.Shows("d1", "", &zeroTime, false, zeroTime, true) {
		t.Fatal("DoneCut with limit=1 must hide older tie d1 even at zero DoneAt")
	}
	if !cut.Shows("d2", "", &zeroTime, false, zeroTime, true) {
		t.Fatal("DoneCut with limit=1 must keep newer tie d2 at zero DoneAt")
	}

	var cur inboxview.Current
	rZero := inboxview.StartRead(false)
	var hZero inboxview.Hints
	cur.Lookup(rZero, shape, 1, zeroTime, &hZero)
	rZero.Observe("d1", "mail", &zeroTime)
	cur.Publish(rZero, []string{"d1"}, [][]byte{[]byte(`{"id":"d1"}`)}, &hZero)
	if _, _, hit := cur.Lookup(inboxview.StartRead(false), shape, 1, zeroTime.Add(time.Second), &hZero); hit {
		t.Fatal("Current did not expire done item whose DoneAt was zero time")
	}
}

func TestEntitiesGitLabMergeRequestAndEntityRefBoundaries(t *testing.T) {
	// 1. GitLab ref with Item.Kind == "merge_request" must be projected in ExternalEntities (matching Describe).
	glMR := assistantwire.ExternalRef{
		Provider:  "gitlab",
		Channel:   "https://gitlab.example.org",
		Container: inboxview.ExternalNode("repository", "group/project"),
		Item:      inboxview.ExternalNode("merge_request", "17"),
	}
	item := inboxview.NewItem([]assistantwire.ExternalRef{glMR}, "", "").
		WithEntityContext(inboxview.NewEntityContext("Fix parser", "", "", "", ""))
	projected, err := inboxview.Project(t.Context(), i18n.En, []string{"mr-1"}, inboxview.Hints{"mr-1": item}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Project failed: %v", err)
	}
	ents := projected["mr-1"].ExternalEntities
	if len(ents) != 1 || ents[0].Kind != "merge_request" || ents[0].Label != "Merge request !17" || ents[0].Name != "Fix parser" {
		t.Fatalf("GitLab merge_request ExternalEntities = %+v", ents)
	}

	// 2. Uppercase HTTP/HTTPS URL schemes must match in both MatchesExternalEntityRef and EntityIndex.
	ghPR := inboxview.GitHubRef(connector.InboxThing{URL: "https://github.com/org/repo/pull/19"})
	if !inboxview.MatchesExternalEntityRef("HTTPS://github.com/org/repo/pull/19", ghPR) {
		t.Fatal("MatchesExternalEntityRef rejected uppercase HTTPS scheme for GitHub PR")
	}
	glTarget := inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.example.org/group/app/-/merge_requests/9"})
	if !inboxview.MatchesExternalEntityRef("HTTPS://gitlab.example.org/group/app/-/merge_requests/9/diffs", glTarget) {
		t.Fatal("MatchesExternalEntityRef rejected uppercase HTTPS scheme for GitLab MR")
	}

	type row struct {
		follow *assistantwire.InboxFollow
	}
	rows := map[string]row{
		"w-gh": {follow: &assistantwire.InboxFollow{TargetKind: assistantwire.FollowTargetExternalEntity, ExternalRef: "HTTPS://github.com/org/repo/pull/19"}},
		"w-gl": {follow: &assistantwire.InboxFollow{TargetKind: assistantwire.FollowTargetExternalEntity, ExternalRef: "HTTPS://gitlab.example.org/group/app/-/merge_requests/9/diffs"}},
	}
	idx := inboxview.NewEntityIndex(rows, func(r row) ([]assistantwire.ExternalRef, *assistantwire.InboxFollow) {
		return nil, r.follow
	})
	if cands := idx.Candidates(ghPR); len(cands) != 1 || cands["w-gh"].follow == nil {
		t.Fatalf("EntityIndex missed uppercase HTTPS GitHub URL: %+v", cands)
	}
	if cands := idx.Candidates(glTarget); len(cands) != 1 || cands["w-gl"].follow == nil {
		t.Fatalf("EntityIndex missed uppercase HTTPS GitLab URL: %+v", cands)
	}

	// 3. Nil EntityIndex.Candidates must not panic.
	var nilIdx *inboxview.EntityIndex[row]
	if got := nilIdx.Candidates(ghPR); got != nil {
		t.Fatalf("nil EntityIndex.Candidates = %+v, want nil", got)
	}

	// 4. Empty-provider target must never match ":<id>" or emit terminal state.
	emptyProv := assistantwire.ExternalRef{Item: inboxview.ExternalNode("item", "123")}
	if inboxview.MatchesExternalEntityRef(":123", emptyProv) {
		t.Fatal("empty-provider target matched ':123'")
	}
	if _, _, ok := inboxview.ExtractTerminalEntityState([]assistantwire.ExternalRef{emptyProv}, "closed", nil); ok {
		t.Fatal("ExtractTerminalEntityState accepted empty-provider ref")
	}
	plan := inboxview.PlanEntityStateReconciliation(nil, emptyProv, assistantwire.ExternalEntityClosed, []inboxview.EntityCandidate{
		inboxview.NewEntityCandidate("c1", "review", "fyi", true, false, false, false, false, nil, assistantwire.FollowTargetExternalEntity, ":123", true, false),
	})
	if !plan.Empty() {
		t.Fatalf("PlanEntityStateReconciliation matched empty-provider target: %+v", plan)
	}

	// 5. GitHubRef trims whitespace, falls back from invalid TagExternalObject, and rejects empty repo segments.
	trimmed := inboxview.GitHubRef(connector.InboxThing{URL: "  https://github.com/org/repo/pull/42  "})
	if trimmed.Container != inboxview.ExternalNode("repository", "org/repo") || trimmed.Item != inboxview.ExternalNode("pull_request", "42") {
		t.Fatalf("GitHubRef whitespace trim = %+v", trimmed)
	}
	fallback := inboxview.GitHubRef(connector.InboxThing{
		Tags: []connector.Tag{{Key: connector.TagExternalObject, Value: "not-a-url"}},
		URL:  "https://github.com/org/repo/issues/7",
	})
	if fallback.Container != inboxview.ExternalNode("repository", "org/repo") || fallback.Item != inboxview.ExternalNode("issue", "7") {
		t.Fatalf("GitHubRef fallback from invalid TagExternalObject = %+v", fallback)
	}
	badSeg := inboxview.GitHubRef(connector.InboxThing{URL: "https://github.com/org//pull/42"})
	if badSeg.Container.ID == "org/" {
		t.Fatalf("GitHubRef accepted empty repo segment: %+v", badSeg)
	}
}

func TestLineOwnerWordBoundaryAndOrderDeterminism(t *testing.T) {
	// reply_id=m1 must not match as id=m1 when the line's own explicit id is id=m2.
	line := "[2] Bob: quoting reply_id=m1 (id=m2)"
	for _, ids := range [][]string{{"m1", "m2"}, {"m2", "m1"}} {
		if got := inboxview.LineOwner(line, ids); got != "m2" {
			t.Fatalf("LineOwner(%q, %v) = %q, want m2", line, ids, got)
		}
	}

	// Multiple explicit id= occurrences must pick the rightmost one deterministically regardless of ids order.
	quoted := "[2] Bob: saw (id=m1) earlier (id=m2)"
	for _, ids := range [][]string{{"m1", "m2"}, {"m2", "m1"}} {
		if got := inboxview.LineOwner(quoted, ids); got != "m2" {
			t.Fatalf("LineOwner(%q, %v) = %q, want m2", quoted, ids, got)
		}
	}
}

func TestLarkBatchStartDecodeBlocksAndWatchFormatBoundaries(t *testing.T) {
	// 1. LarkBatchStart with n <= 0 must not exceed last, and large n must not overflow int64.
	if got := inboxview.LarkBatchStart("", "100", "95", 0, false); got != "100" {
		t.Fatalf("LarkBatchStart(n=0) = %q, want 100", got)
	}
	if got := inboxview.LarkBatchStart("", "100", "95", -5, false); got != "100" {
		t.Fatalf("LarkBatchStart(n=-5) = %q, want 100", got)
	}
	if got := inboxview.LarkBatchStart("", "10", "-10", math.MaxInt, false); got != "-9" {
		t.Fatalf("LarkBatchStart(large n) = %q, want -9", got)
	}

	// 2. DecodeSourceBlocks with nil ThingExtra must not panic.
	l, d, m := inboxview.DecodeSourceBlocks(&assistantwire.InboxLark{StartPosition: "5"}, nil)
	if l != nil || d != nil || m != nil {
		t.Fatalf("DecodeSourceBlocks(nil) = (%v, %v, %v), want all nil", l, d, m)
	}
	if (inboxview.SourceBlocks{}).Differs(nil) {
		t.Fatal("empty SourceBlocks.Differs(nil) = true, want false")
	}

	// 3. WatchNotifyTitle and WatchNotifyBody with negative maxRunes must not panic.
	if got := inboxview.WatchNotifyTitle("Watch", "Event", "Fallback", -1); got != "" {
		t.Fatalf("WatchNotifyTitle(maxRunes=-1) = %q, want empty", got)
	}
	if got := inboxview.WatchNotifyBody(i18n.En, "Alice", "Title", "Summary", "https://example.com", -5); got != "" {
		t.Fatalf("WatchNotifyBody(maxRunes=-5) = %q, want empty", got)
	}

	// 4. WatchSourceLabel omits whitespace-only channel/container and blank provider separators.
	lbl := inboxview.WatchSourceLabel(i18n.En, assistantwire.ExternalRef{
		Provider:  "mail",
		Channel:   "   \n\t  ",
		Container: inboxview.ExternalNode("mailbox", "INBOX"),
	})
	if strings.Contains(lbl, "·  ·") || !strings.HasSuffix(lbl, " · INBOX") {
		t.Fatalf("WatchSourceLabel emitted blank segment: %q", lbl)
	}
	blankProv := inboxview.WatchSourceLabel(i18n.En, assistantwire.ExternalRef{
		Container: inboxview.ExternalNode("chat", "oc_1"),
	})
	if strings.HasPrefix(blankProv, " · ") || blankProv != "oc_1" {
		t.Fatalf("WatchSourceLabel with empty provider = %q, want oc_1", blankProv)
	}
}

func TestCurrentSingleEditAndSnapshotsConcurrentRace(t *testing.T) {
	var mu sync.Mutex
	var memo inboxview.ListMemo[memoTestItem]
	var snaps inboxview.Snapshots
	base := time.Unix(1_700_000_000, 0).UTC()
	shape := inboxview.NewShape(true, false, true, false, i18n.En)

	items := map[string]*memoTestItem{
		"a": {ID: "a", Title: "a0", UpdatedAt: base},
		"b": {ID: "b", Title: "b0", UpdatedAt: base.Add(-time.Second)},
		"c": {ID: "c", Title: "c0", UpdatedAt: base.Add(-2 * time.Second)},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			cursor := "0"
			for iter := range 30 {
				read := inboxview.StartRead(false)
				var hints inboxview.Hints
				var hintsPtr *inboxview.Hints
				if (worker+iter)%3 != 0 {
					hintsPtr = &hints
				}
				mu.Lock()
				raws, ids, hit := memo.LookupList(read, shape, len(items), base.Add(-time.Hour), hintsPtr)
				if !hit {
					subset := inboxview.SingleEdit(read, items, func(*memoTestItem) (string, bool) {
						return "mail", true
					}, func(it *memoTestItem) time.Time { return it.UpdatedAt })
					if subset == nil {
						subset = items
					}
					batch := memo.BeginBatch(len(items), len(subset), false)
					for _, it := range subset {
						read.Observe(it.ID, "mail", nil)
						if hintsPtr != nil {
							hintsPtr.Capture(it.ID, inboxview.NewItem(nil, "fwd-"+it.ID, ""))
						}
						memo.Reserve(batch, it.ID, it, it.UpdatedAt, cloneMemoTestItem, nil)
					}
					mu.Unlock()
					var encoded []inboxview.EncodedRow[memoTestItem]
					var ok bool
					ids, raws, encoded, ok = batch.Encode(true, read, hintsPtr, leanMemoTestItem)
					if !ok {
						t.Errorf("worker %d encode failed", worker)
						return
					}
					if batch.NeedsCommit(read) {
						mu.Lock()
						memo.Commit(encoded, batch.Misses(), read, ids, raws, hintsPtr)
						mu.Unlock()
					}
				} else {
					mu.Unlock()
				}
				// Mutating returned hints outside the lock must never race with other readers or Current.
				if hintsPtr != nil {
					hintsPtr.Capture(fmt.Sprintf("local-%d-%d", worker, iter), inboxview.NewItem(nil, "scratch", ""))
				}
				read.Listed()
				rec := httptest.NewRecorder()
				read.Answer(rec, &snaps, shape, cursor, ids, raws, base.Add(time.Duration(iter)*time.Second), json.RawMessage(`{"pending":0}`), nil)
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d Answer status=%d", worker, rec.Code)
					return
				}
				var page struct {
					Cursor string `json:"cursor"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Cursor == "" {
					t.Errorf("worker %d invalid page: %v %s", worker, err, rec.Body.String())
					return
				}
				cursor = page.Cursor
				runtime.Gosched()
			}
		}(g)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 1; i <= 40; i++ {
			id := []string{"a", "b", "c"}[i%3]
			mu.Lock()
			items[id].Title = fmt.Sprintf("%s-%d", id, i)
			items[id].UpdatedAt = base.Add(time.Duration(i) * time.Second)
			memo.Forget(id)
			mu.Unlock()
			runtime.Gosched()
		}
	}()
	close(start)
	wg.Wait()
}
