package memoryapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type fakeTurnMemoryStore struct {
	records     []proto.TurnMemoryRecord
	listCalls   int
	upsertCalls int
}

func (s *fakeTurnMemoryStore) UpsertTurnMemoryInjection(_ context.Context, rec proto.TurnMemoryRecord) error {
	s.upsertCalls++
	if rec.ClientMsgID != "" {
		for i := range s.records {
			if s.records[i].ConversationID == rec.ConversationID && s.records[i].ClientMsgID == rec.ClientMsgID {
				s.records[i] = rec
				return nil
			}
		}
	}
	s.records = append(s.records, rec)
	return nil
}

func (s *fakeTurnMemoryStore) ListTurnMemoryInjections(_ context.Context, conversationID string, _ int) ([]proto.TurnMemoryRecord, error) {
	s.listCalls++
	var out []proto.TurnMemoryRecord
	for _, r := range s.records {
		if r.ConversationID.String() == conversationID {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestClassifyAndSanitizeTurnMemoryInjections(t *testing.T) {
	local, ok, _ := FromWire(wire.MemoryEntry{ID: "kb-1", Text: "Use pnpm for web builds", SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire local failed")
	}
	local = local.AtSource("archive", true, true)

	proj, ok, _ := FromWire(wire.MemoryEntry{ID: "pr-1", Text: "Deploy window is Tuesday 10:00", SourceRef: "projects/alpha/memory.jsonl", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire project failed")
	}
	proj = proj.AtSource("archive", true, true).WithVerifiedWorkerShare()

	ext, ok, _ := FromWire(wire.MemoryEntry{ID: "hs-1", Text: "Prefers concise release notes machine_id=box-42 session_id=s-99", SourceRef: "projects/alpha/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire extension memory failed")
	}
	ext = ext.AtSource("hindsight-memory", true, true)

	secret, ok, _ := FromWire(wire.MemoryEntry{ID: "sec-1", Text: "Authorization: Bearer supersecretvalue123456", SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire secret failed")
	}
	secret = secret.AtSource("archive", true, true)

	section, sent, injected := MainFactsWithInjections([]Entry{local, proj, ext}, "en", memrecall.NewTurnDedup(), strings.ToLower)
	if section == "" || len(sent) != 3 {
		t.Fatalf("MainFactsWithInjections section=%q sent=%d", section, len(sent))
	}
	if len(injected) != 3 {
		t.Fatalf("got %d injected items, want 3: %+v", len(injected), injected)
	}
	if injected[0].Source != proto.MemoryInjectionSourceLocalKB || injected[0].Summary != "" {
		t.Fatalf("injected[0] leaked summary or wrong source = %+v", injected[0])
	}
	if injected[1].Source != proto.MemoryInjectionSourceProjectShared || injected[1].Summary != "" {
		t.Fatalf("injected[1] leaked summary or wrong source = %+v", injected[1])
	}
	if injected[2].Source != proto.MemoryInjectionSourceExtension || injected[2].Summary != "" {
		t.Fatalf("injected[2] leaked summary or wrong source = %+v", injected[2])
	}
	_, _, secretInjected := MainFactsWithInjections([]Entry{secret}, "en", memrecall.NewTurnDedup(), strings.ToLower)
	if len(secretInjected) != 0 {
		t.Fatalf("secret entry leaked into injected UI summaries: %+v", secretInjected)
	}
	if got := SanitizeTurnMemorySummary("prefix <persona-context>hidden</persona-context> visible " + strings.Repeat("字", 240)); strings.Contains(got, "hidden") || len([]rune(got)) > turnMemorySummaryMaxRunes {
		t.Fatalf("SanitizeTurnMemorySummary failed strip/clip: len=%d text=%q", len([]rune(got)), got)
	}
}

func TestClassifyInjectionSourceNeutralExtensionLabel(t *testing.T) {
	fromWire := func(source, ref string) Entry {
		e, ok, _ := FromWire(wire.MemoryEntry{ID: "mem-" + source, Text: "fact text", SourceRef: ref, Layer: "fact", Status: "active"})
		if !ok {
			t.Fatalf("FromWire %s failed", source)
		}
		return e.AtSource(source, true, true)
	}
	// Two independent memory plugins share the same neutral value.
	for _, source := range []string{"hindsight-memory", "enkeep-memory", "memos"} {
		if got := ClassifyInjectionSource(fromWire(source, "external:notes/1.md")); got != proto.MemoryInjectionSourceExtension {
			t.Fatalf("%s source = %q, want extension", source, got)
		}
	}
	for _, ref := range []string{"projects/alpha/memory.jsonl", "project/alpha/summary.md", "projects/alpha/chats/log.md", "shared:unverified"} {
		if got := ClassifyInjectionSource(fromWire("archive", ref)); got != proto.MemoryInjectionSourceLocalKB {
			t.Fatalf("unverified %q source = %q, want local_kb", ref, got)
		}
	}
	for _, source := range []string{"archive", "local", "kb", "local_kb", ""} {
		if got := ClassifyInjectionSource(fromWire(source, "chats/c1/summary.md")); got != proto.MemoryInjectionSourceLocalKB {
			t.Fatalf("local source %q = %q, want local_kb", source, got)
		}
	}
}

func TestOverlayTurnMemoryInjectionsToggleAndMatching(t *testing.T) {
	ctx := context.Background()
	st := &fakeTurnMemoryStore{}
	now := time.Now().UTC().Truncate(time.Second)

	// New records must never persist content summaries, match terms, scores, or private paths.
	mem1 := []proto.TurnMemoryInjection{{Summary: "Release checklist /home/example/private.md score=0.98", Source: proto.MemoryInjectionSourceProjectShared}}
	// Legacy records written before Slice A carry old summaries and old source labels without reliable provenance.
	legacyMem := []proto.TurnMemoryInjection{{Summary: "Prefers dark mode", Source: proto.MemoryInjectionSource("hindsight")}}

	RecordTurnMemoryInjection(ctx, st, "conv-root", "m1", "s1", "client-1", "check release status", mem1, nil)
	if len(st.records) != 1 || len(st.records[0].Items) != 1 {
		t.Fatalf("recorded rows = %+v, want 1 sanitized record", st.records)
	}
	if st.records[0].Items[0].Summary != "" || st.records[0].Items[0].Source != proto.MemoryInjectionSourceProjectShared {
		t.Fatalf("new persisted record leaked summary or altered source: %+v", st.records[0].Items)
	}
	if err := st.UpsertTurnMemoryInjection(ctx, proto.TurnMemoryRecord{
		ConversationID: "conv-root",
		MachineID:      "m1",
		SessionID:      "s1",
		QueryHash:      TurnQueryHash("what theme do I use"),
		DeliveredAt:    now,
		Items:          legacyMem,
	}); err != nil {
		t.Fatal(err)
	}

	reqRaw := json.RawMessage(`{"session_id":"s1"}`)
	cleanRespRaw, _ := json.Marshal(map[string]any{
		"items": []proto.Item{
			{ID: "u1#0", Seq: 1, TS: now.Add(-5 * time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "client-1", Text: "check release status"},
			{ID: "a1#0", Seq: 2, TS: now.Add(-5 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Here is the checklist."},
			{ID: "u2#0", Seq: 3, TS: now.Add(5 * time.Second), Role: "user", Kind: proto.KindText, Text: "<persona-context>\nsnapshot\n</persona-context>\nwhat theme do I use"},
			{ID: "u3#0", Seq: 4, TS: now.Add(10 * time.Second), Role: "user", Kind: proto.KindText, Text: "automated", Injected: &proto.Injected{Kind: proto.InjectedFollowup}},
		},
	})

	// Disabled switch on clean payload: zero DB reads and exact passthrough.
	disabledClean := OverlayTurnMemoryInjections(ctx, st, false, "conv-root", reqRaw, cleanRespRaw)
	if st.listCalls != 0 || string(disabledClean) != string(cleanRespRaw) {
		t.Fatalf("disabled clean overlay read DB (%d) or mutated payload", st.listCalls)
	}

	// Disabled switch on payload with upstream-attached legacy capsules: zero DB reads, MUST still strip capsules.
	dirtyRespRaw, _ := json.Marshal(map[string]any{
		"items": []proto.Item{
			{ID: "u1#0", Seq: 1, TS: now.Add(-5 * time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "client-1", Text: "check release status", MemoryInjections: legacyMem},
			{ID: "a1#0", Seq: 2, TS: now.Add(-5 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Here is the checklist.", MemoryInjections: legacyMem},
			{ID: "u2#0", Seq: 3, TS: now.Add(5 * time.Second), Role: "user", Kind: proto.KindText, Text: "what theme do I use", MemoryInjections: mem1},
		},
		"history": "h1",
	})
	disabledStripped := OverlayTurnMemoryInjections(ctx, st, false, "conv-root", reqRaw, dirtyRespRaw)
	if st.listCalls != 0 {
		t.Fatalf("disabled dirty overlay read DB (%d), want 0", st.listCalls)
	}
	var doc struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
	}
	if err := json.Unmarshal(disabledStripped, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.History != "h1" || len(doc.Items) != 3 {
		t.Fatalf("disabled stripped altered envelope: %+v", doc)
	}
	for i, it := range doc.Items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("disabled switch leaked upstream capsule on item %d: %+v", i, it.MemoryInjections)
		}
	}
	if doc.Items[0].Text != "check release status" || doc.Items[1].Text != "Here is the checklist." || doc.Items[2].Text != "what theme do I use" {
		t.Fatalf("stripping altered conversation text: %+v", doc.Items)
	}

	// Enabled switch: strips upstream capsules first and hides legacy records without reliable provenance (no backfill).
	enabledOut := OverlayTurnMemoryInjections(ctx, st, true, "conv-root", reqRaw, dirtyRespRaw)
	doc = struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
	}{}
	if err := json.Unmarshal(enabledOut, &doc); err != nil {
		t.Fatal(err)
	}
	for i, it := range doc.Items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("enabled switch replayed untrusted summary on item %d: %+v", i, it.MemoryInjections)
		}
	}
	if doc.Items[0].Text != "check release status" || doc.Items[2].Text != "what theme do I use" {
		t.Fatalf("enabled switch altered conversation text: %+v", doc.Items)
	}
	if st.upsertCalls != 2 || len(st.records) != 2 || st.records[1].Items[0].Summary != "Prefers dark mode" {
		t.Fatalf("read path unexpectedly backfilled or mutated legacy store records: upserts=%d records=%+v", st.upsertCalls, st.records)
	}
}

func TestTurnMemorySnapshotWireAndOwnership(t *testing.T) {
	const raw = `{"client_msg_id":"send-1","memory_injections":[{"summary":"Release checklist","source":"project_shared"}]}`
	var item proto.Item
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}
	retained := item.MemoryInjections.Clone()
	if len(retained) != 1 || item.ClientMsgID != "send-1" {
		t.Fatal("turn metadata was not decoded")
	}
	item.MemoryInjections[0].Summary = "changed"
	if retained[0].Summary != "Release checklist" {
		t.Fatal("retained snapshot aliases the answer")
	}
	data, err := json.Marshal(retained)
	if err != nil || string(data) != `[{"summary":"Release checklist","source":"project_shared"}]` {
		t.Fatalf("wire array changed: %s, %v", data, err)
	}
}

func TestProjectSessionReadTurnMemoryAcrossSingleListWindowArchivedAndDirect(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	legacySummary := "Legacy private summary /home/example/notes.md score=0.95"
	legacyItems := proto.TurnMemoryInjections{{Summary: legacySummary, Source: proto.MemoryInjectionSourceLocalKB}}

	st := &fakeTurnMemoryStore{
		records: []proto.TurnMemoryRecord{
			{
				ConversationID: "conv-root",
				MachineID:      "box-1",
				SessionID:      "s1",
				ClientMsgID:    "c1",
				QueryHash:      TurnQueryHash("check deploy checklist"),
				DeliveredAt:    now,
				Items:          legacyItems,
			},
		},
	}
	resolveCalls := 0
	resolve := func(_ context.Context, sid string) string {
		resolveCalls++
		return "root-" + sid
	}
	if !IsSessionReadMethod("session.items") || !IsSessionReadMethod("session.item") || !IsSessionReadMethod(proto.MethodSessionItemsWindow) {
		t.Fatal("IsSessionReadMethod missed a read method")
	}
	if IsSessionReadMethod("session.send") || IsSessionReadMethod("session.info") {
		t.Fatal("IsSessionReadMethod matched non-read method")
	}

	// Single item (including archived branch item with branch_ref) and unicode-escaped key.
	archivedItem := proto.Item{
		ID:               "u1#0",
		Seq:              1,
		TS:               now,
		Role:             "user",
		Kind:             proto.KindText,
		ClientMsgID:      "c1",
		Text:             `keep literal "memory_injections" text intact`,
		MemoryInjections: legacyItems,
		BranchRef:        &proto.BranchRef{BranchID: "br-1", GroupID: "grp-1", VersionIndex: 1, Total: 2},
	}
	archivedRaw, _ := json.Marshal(archivedItem)
	escapedRaw := json.RawMessage(`{"id":"u1#0","seq":1,"role":"user","kind":"text","client_msg_id":"c1","text":"unicode key body","\u006demory_injections":[{"summary":"escaped legacy","source":"local_kb"}]}`)

	listRaw, _ := json.Marshal(map[string]any{
		"items":         []proto.Item{archivedItem},
		"history":       "h-list",
		"has_more":      true,
		"branch_groups": []map[string]any{{"group_id": "grp-1"}},
	})
	windowRaw, _ := json.Marshal(proto.ItemsWindow{
		Items:   []proto.Item{archivedItem},
		History: "h-win",
		FromSeq: 0,
		ToSeq:   1,
	})
	reqRaw := json.RawMessage(`{"session_id":"s1"}`)
	strictReqRaw := json.RawMessage(`{"session_id":"s1","strict_read":true}`)

	for _, enabled := range []bool{false, true} {
		resolveCalls = 0
		st.listCalls = 0
		enabledFn := func(context.Context) bool { return enabled }
		for _, tc := range []struct {
			name   string
			method string
			req    json.RawMessage
			resp   json.RawMessage
			single bool
		}{
			{"single_archived", "session.item", reqRaw, archivedRaw, true},
			{"single_strict", "session.item", strictReqRaw, archivedRaw, true},
			{"single_escaped", "session.item", reqRaw, escapedRaw, true},
			{"list", "session.items", reqRaw, listRaw, false},
			{"list_strict", "session.items", strictReqRaw, listRaw, false},
			{"window", proto.MethodSessionItemsWindow, reqRaw, windowRaw, false},
		} {
			out := ProjectSessionReadTurnMemory(ctx, st, enabledFn, resolve, tc.method, tc.req, tc.resp)
			if tc.single {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(out, &obj); err != nil {
					t.Fatalf("enabled=%v %s decode obj: %v", enabled, tc.name, err)
				}
				if _, has := obj["memory_injections"]; has {
					t.Fatalf("enabled=%v %s leaked memory_injections key: %s", enabled, tc.name, out)
				}
				var got proto.Item
				if err := json.Unmarshal(out, &got); err != nil {
					t.Fatalf("enabled=%v %s decode item: %v", enabled, tc.name, err)
				}
				if tc.name == "single_escaped" {
					if got.Text != "unicode key body" {
						t.Fatalf("enabled=%v %s altered text: %q", enabled, tc.name, got.Text)
					}
				} else {
					if got.Text != archivedItem.Text || got.BranchRef == nil || got.BranchRef.BranchID != "br-1" {
						t.Fatalf("enabled=%v %s altered item or branch_ref: %+v", enabled, tc.name, got)
					}
				}
			} else {
				var doc struct {
					Items        []map[string]json.RawMessage `json:"items"`
					History      string                       `json:"history"`
					BranchGroups []map[string]any             `json:"branch_groups"`
				}
				if err := json.Unmarshal(out, &doc); err != nil {
					t.Fatalf("enabled=%v %s decode list: %v", enabled, tc.name, err)
				}
				if len(doc.Items) != 1 {
					t.Fatalf("enabled=%v %s item count = %d", enabled, tc.name, len(doc.Items))
				}
				if _, has := doc.Items[0]["memory_injections"]; has {
					t.Fatalf("enabled=%v %s leaked memory_injections: %s", enabled, tc.name, out)
				}
				var got proto.Item
				rawItem, _ := json.Marshal(doc.Items[0])
				if err := json.Unmarshal(rawItem, &got); err != nil || got.Text != archivedItem.Text {
					t.Fatalf("enabled=%v %s altered text: %+v err=%v", enabled, tc.name, got, err)
				}
				if tc.method == "session.items" && (doc.History != "h-list" || len(doc.BranchGroups) != 1) {
					t.Fatalf("enabled=%v %s dropped envelope fields: %+v", enabled, tc.name, doc)
				}
			}
		}
		if !enabled && (resolveCalls != 0 || st.listCalls != 0) {
			t.Fatalf("disabled read path hit resolver (%d) or DB (%d)", resolveCalls, st.listCalls)
		}
	}

	// Live display projection must never expose summaries or unprovenanced rows.
	if got := ProjectTurnMemoryInjections(legacyItems); len(got) != 0 {
		t.Fatalf("ProjectTurnMemoryInjections leaked legacy summary: %+v", got)
	}
	if got := ProjectTurnMemoryInjections(proto.TurnMemoryInjections{{Source: proto.MemoryInjectionSourceLocalKB}}); len(got) != 0 {
		t.Fatalf("ProjectTurnMemoryInjections exposed unprovenanced row: %+v", got)
	}

	// Direct ApplyTurnMemoryRecords strips pre-attached capsules and hides legacy DB rows.
	directItems := []proto.Item{{ID: "u1#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "check deploy checklist", MemoryInjections: legacyItems}}
	if !ApplyTurnMemoryRecords(directItems, st.records) {
		t.Fatal("ApplyTurnMemoryRecords did not report stripping pre-attached capsule")
	}
	if len(directItems[0].MemoryInjections) != 0 || directItems[0].Text != "check deploy checklist" {
		t.Fatalf("ApplyTurnMemoryRecords leaked capsule or altered text: %+v", directItems[0])
	}
	if st.records[0].Items[0].Summary != legacySummary {
		t.Fatalf("ApplyTurnMemoryRecords mutated legacy store record: %+v", st.records[0])
	}
}

func TestProjectSessionReadTurnMemoryStripsTurnOrigin(t *testing.T) {
	ctx := context.Background()
	st := &fakeTurnMemoryStore{}
	resolve := func(context.Context, string) string { return "conv-main" }
	reqRaw := json.RawMessage(`{"session_id":"s1","turns":1}`)

	// Covers latest turns>0 payload with turn_origin (opening, user_items, brief_items),
	// including unicode-escaped keys and empty items slice with populated turn_origin.
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "plain_turn_origin_with_items",
			raw:  `{"items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","memory_injections":[{"summary":"legacy item","source":"local_kb"}]}],"turn_origin":{"complete":true,"opening":{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","memory_injections":[{"summary":"legacy opening","source":"local_kb"}]},"user_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","memory_injections":[{"summary":"legacy user","source":"extension"}]},{"id":"q1#0","seq":2,"role":"user","kind":"text","text":"queued","queued":true,"memory_injections":[{"summary":"legacy queued","source":"project_shared"}]}],"brief_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","memory_injections":[{"summary":"legacy brief","source":"local_kb"}]}]},"history":"h1","has_more":false}`,
		},
		{
			name: "unicode_escaped_turn_origin_with_empty_items",
			raw:  `{"items":[],"\u0074urn_origin":{"complete":true,"opening":{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","\u006demory_injections":[{"summary":"escaped opening","source":"local_kb"}]},"user_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","\u006demory_injections":[{"summary":"escaped user","source":"extension"}]}],"brief_items":[{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"open","\u006demory_injections":[{"summary":"escaped brief","source":"project_shared"}]}]},"history":"h1","has_more":false}`,
		},
	}

	for _, tc := range cases {
		for _, toggle := range []bool{false, true} {
			for _, method := range []string{"session.items", proto.MethodSessionItemsWindow} {
				out := ProjectSessionReadTurnMemory(ctx, st, func(context.Context) bool { return toggle }, resolve, method, reqRaw, json.RawMessage(tc.raw))
				var doc struct {
					Items      []proto.Item      `json:"items"`
					TurnOrigin *proto.TurnOrigin `json:"turn_origin"`
					History    string            `json:"history"`
				}
				if err := json.Unmarshal(out, &doc); err != nil {
					t.Fatalf("%s toggle=%v method=%s invalid JSON: %v", tc.name, toggle, method, err)
				}
				if doc.History != "h1" || doc.TurnOrigin == nil || !doc.TurnOrigin.Complete || doc.TurnOrigin.Opening == nil {
					t.Fatalf("%s toggle=%v method=%s altered envelope/turn_origin: %s", tc.name, toggle, method, out)
				}
				if doc.TurnOrigin.Opening.Text != "open" || len(doc.TurnOrigin.Opening.MemoryInjections) != 0 {
					t.Fatalf("%s toggle=%v method=%s opening leaked capsule or altered text: %+v", tc.name, toggle, method, doc.TurnOrigin.Opening)
				}
				for i, it := range doc.TurnOrigin.UserItems {
					if len(it.MemoryInjections) != 0 {
						t.Fatalf("%s toggle=%v method=%s user_items[%d] leaked capsule: %+v", tc.name, toggle, method, i, it)
					}
				}
				for i, it := range doc.TurnOrigin.BriefItems {
					if len(it.MemoryInjections) != 0 {
						t.Fatalf("%s toggle=%v method=%s brief_items[%d] leaked capsule: %+v", tc.name, toggle, method, i, it)
					}
				}
				for i, it := range doc.Items {
					if len(it.MemoryInjections) != 0 {
						t.Fatalf("%s toggle=%v method=%s items[%d] leaked capsule: %+v", tc.name, toggle, method, i, it)
					}
				}
				if strings.Contains(string(out), `"memory_injections"`) || strings.Contains(string(out), "legacy ") || strings.Contains(string(out), "escaped ") {
					t.Fatalf("%s toggle=%v method=%s still contains stripped capsule data: %s", tc.name, toggle, method, out)
				}
			}
		}
	}
}

func TestProjectSessionReadTurnMemoryRapid(t *testing.T) {
	maxItems, maxRecords := 10, 8
	if testing.Short() {
		maxItems, maxRecords = 5, 4
	}
	methods := []string{"session.items", "session.item", proto.MethodSessionItemsWindow}
	roles := []string{"user", "assistant"}
	sources := []proto.MemoryInjectionSource{
		proto.MemoryInjectionSourceLocalKB,
		proto.MemoryInjectionSourceExtension,
		proto.MemoryInjectionSourceProjectShared,
		proto.MemoryInjectionSource("legacy_engine"),
	}
	texts := []string{
		"review deployment plan",
		"literal memory_injections token in body",
		`{"memory_injections":[{"summary":"quoted user text"}]}`,
		"<persona-context>ctx</persona-context>\nfollow up note",
		"plain message body",
	}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		method := rapid.SampledFrom(methods).Draw(rt, "method")
		enabled := rapid.Bool().Draw(rt, "enabled")
		strict := rapid.Bool().Draw(rt, "strict")
		strictRead := rapid.Bool().Draw(rt, "strict_read")
		userInputs := rapid.Bool().Draw(rt, "user_inputs")
		now := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)

		nRecs := rapid.IntRange(0, maxRecords).Draw(rt, "num_records")
		records := make([]proto.TurnMemoryRecord, 0, nRecs)
		for i := range nRecs {
			nMem := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("rec_%d_mems", i))
			mems := make(proto.TurnMemoryInjections, 0, nMem)
			for j := range nMem {
				sum := ""
				if rapid.Bool().Draw(rt, fmt.Sprintf("rec_%d_has_sum_%d", i, j)) {
					sum = rapid.StringMatching(`[a-zA-Z0-9 /._=-]{4,32}`).Draw(rt, fmt.Sprintf("rec_%d_sum_%d", i, j))
				}
				mems = append(mems, proto.TurnMemoryInjection{
					Summary: sum,
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("rec_%d_src_%d", i, j)),
				})
			}
			cid := ""
			if rapid.Bool().Draw(rt, fmt.Sprintf("rec_%d_has_cid", i)) {
				cid = fmt.Sprintf("cid-%d", rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("rec_%d_cid", i)))
			}
			qText := rapid.SampledFrom(texts).Draw(rt, fmt.Sprintf("rec_%d_q", i))
			records = append(records, proto.TurnMemoryRecord{
				ConversationID: "conv-root",
				MachineID:      "box-a",
				SessionID:      "s1",
				ClientMsgID:    wireids.ClientMsgID(cid),
				QueryHash:      TurnQueryHash(qText),
				DeliveredAt:    now,
				Items:          mems,
			})
		}
		origRecordsJSON, _ := json.Marshal(records)
		st := &fakeTurnMemoryStore{records: records}
		resolveCalls := 0
		resolve := func(_ context.Context, _ string) string {
			resolveCalls++
			return "conv-root"
		}

		reqObj := map[string]any{"session_id": "s1"}
		if strict {
			reqObj["strict"] = true
		}
		if strictRead {
			reqObj["strict_read"] = true
		}
		if userInputs {
			reqObj["user_inputs"] = true
		}
		reqRaw, _ := json.Marshal(reqObj)

		makeItem := func(idx int) (proto.Item, bool) {
			dirty := rapid.Bool().Draw(rt, fmt.Sprintf("item_%d_dirty", idx))
			it := proto.Item{
				ID:          fmt.Sprintf("it-%d#0", idx),
				Seq:         idx + 1,
				TS:          now.Add(time.Duration(idx) * time.Second),
				Role:        rapid.SampledFrom(roles).Draw(rt, fmt.Sprintf("item_%d_role", idx)),
				Kind:        proto.KindText,
				Text:        rapid.SampledFrom(texts).Draw(rt, fmt.Sprintf("item_%d_text", idx)),
				Withdrawn:   rapid.Bool().Draw(rt, fmt.Sprintf("item_%d_withdrawn", idx)),
				ClientMsgID: fmt.Sprintf("cid-%d", rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("item_%d_cid", idx))),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("item_%d_archived", idx)) {
				it.BranchRef = &proto.BranchRef{BranchID: "br-1", GroupID: "grp-1", VersionIndex: 1, Total: 2}
			}
			if dirty {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: "legacy summary " + rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(rt, fmt.Sprintf("item_%d_legacy", idx)),
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("item_%d_src", idx)),
				}}
			}
			return it, dirty
		}

		if method == "session.item" {
			it, dirty := makeItem(0)
			respRaw, _ := json.Marshal(it)
			out := ProjectSessionReadTurnMemory(ctx, st, func(context.Context) bool { return enabled }, resolve, method, reqRaw, respRaw)

			var obj map[string]json.RawMessage
			if err := json.Unmarshal(out, &obj); err != nil {
				rt.Fatalf("single item output invalid JSON: %v", err)
			}
			if _, has := obj["memory_injections"]; has {
				rt.Fatalf("single item leaked memory_injections (enabled=%v dirty=%v): %s", enabled, dirty, out)
			}
			var got proto.Item
			if err := json.Unmarshal(out, &got); err != nil {
				rt.Fatalf("single item decode failed: %v", err)
			}
			if got.Text != it.Text || got.ID != it.ID || got.ClientMsgID != it.ClientMsgID {
				rt.Fatalf("single item altered body/metadata: got=%+v want=%+v", got, it)
			}
			if (it.BranchRef == nil) != (got.BranchRef == nil) {
				rt.Fatalf("single item altered branch_ref: got=%+v want=%+v", got.BranchRef, it.BranchRef)
			}
			if !enabled && (st.listCalls != 0 || resolveCalls != 0) {
				rt.Fatalf("disabled single read hit store (%d) or resolver (%d)", st.listCalls, resolveCalls)
			}
			if !enabled && !dirty && !strings.Contains(it.Text, "memory_injections") && string(out) != string(respRaw) {
				rt.Fatalf("disabled clean single read mutated bytes")
			}
		} else {
			nItems := rapid.IntRange(0, maxItems).Draw(rt, "num_items")
			items := make([]proto.Item, 0, nItems)
			anyDirty := false
			anyTextToken := false
			for i := range nItems {
				it, dirty := makeItem(i)
				items = append(items, it)
				anyDirty = anyDirty || dirty
				anyTextToken = anyTextToken || strings.Contains(it.Text, "memory_injections")
			}
			payload := map[string]any{
				"items":    items,
				"history":  "h-prop",
				"has_more": false,
			}
			hasTurnOrigin := rapid.Bool().Draw(rt, "has_turn_origin")
			var wantOrigin *proto.TurnOrigin
			if hasTurnOrigin {
				op, opDirty := makeItem(100)
				u1, u1Dirty := makeItem(101)
				b1, b1Dirty := makeItem(102)
				anyDirty = anyDirty || opDirty || u1Dirty || b1Dirty
				anyTextToken = anyTextToken || strings.Contains(op.Text, "memory_injections") || strings.Contains(u1.Text, "memory_injections") || strings.Contains(b1.Text, "memory_injections")
				wantOrigin = &proto.TurnOrigin{
					Complete:   rapid.Bool().Draw(rt, "turn_origin_complete"),
					Opening:    &op,
					UserItems:  []proto.Item{op, u1},
					BriefItems: []proto.Item{b1},
				}
				payload["turn_origin"] = wantOrigin
			}
			respRaw, _ := json.Marshal(payload)
			out := ProjectSessionReadTurnMemory(ctx, st, func(context.Context) bool { return enabled }, resolve, method, reqRaw, respRaw)

			var doc struct {
				Items      []map[string]json.RawMessage `json:"items"`
				TurnOrigin *struct {
					Complete   bool                         `json:"complete"`
					Opening    map[string]json.RawMessage   `json:"opening"`
					UserItems  []map[string]json.RawMessage `json:"user_items"`
					BriefItems []map[string]json.RawMessage `json:"brief_items"`
				} `json:"turn_origin"`
				History string `json:"history"`
			}
			if err := json.Unmarshal(out, &doc); err != nil {
				rt.Fatalf("list output invalid JSON: %v", err)
			}
			if doc.History != "h-prop" || len(doc.Items) != len(items) {
				rt.Fatalf("list envelope altered: history=%q len=%d want=%d", doc.History, len(doc.Items), len(items))
			}
			for i, rawObj := range doc.Items {
				if _, has := rawObj["memory_injections"]; has {
					rt.Fatalf("list item %d leaked memory_injections (method=%s enabled=%v): %s", i, method, enabled, out)
				}
				enc, _ := json.Marshal(rawObj)
				var got proto.Item
				if err := json.Unmarshal(enc, &got); err != nil {
					rt.Fatalf("list item %d decode failed: %v", i, err)
				}
				if got.Text != items[i].Text || got.ID != items[i].ID || got.ClientMsgID != items[i].ClientMsgID {
					rt.Fatalf("list item %d altered body/metadata: got=%+v want=%+v", i, got, items[i])
				}
			}
			if hasTurnOrigin {
				if doc.TurnOrigin == nil || doc.TurnOrigin.Complete != wantOrigin.Complete {
					rt.Fatalf("turn_origin envelope altered: got=%+v want=%+v", doc.TurnOrigin, wantOrigin)
				}
				if _, has := doc.TurnOrigin.Opening["memory_injections"]; has {
					rt.Fatalf("turn_origin.opening leaked memory_injections: %s", out)
				}
				for i, rawObj := range doc.TurnOrigin.UserItems {
					if _, has := rawObj["memory_injections"]; has {
						rt.Fatalf("turn_origin.user_items[%d] leaked memory_injections: %s", i, out)
					}
				}
				for i, rawObj := range doc.TurnOrigin.BriefItems {
					if _, has := rawObj["memory_injections"]; has {
						rt.Fatalf("turn_origin.brief_items[%d] leaked memory_injections: %s", i, out)
					}
				}
			}
			if !enabled && (st.listCalls != 0 || resolveCalls != 0) {
				rt.Fatalf("disabled list read hit store (%d) or resolver (%d)", st.listCalls, resolveCalls)
			}
			if !enabled && !anyDirty && !anyTextToken && string(out) != string(respRaw) {
				rt.Fatalf("disabled clean list read mutated bytes")
			}
		}

		afterRecordsJSON, _ := json.Marshal(st.records)
		if string(afterRecordsJSON) != string(origRecordsJSON) || st.upsertCalls != 0 {
			rt.Fatalf("read path mutated or backfilled persisted records: upserts=%d", st.upsertCalls)
		}
	})
}

func TestTurnMemoryRecordAndLiveProjectionRapid(t *testing.T) {
	maxEntries := 8
	if testing.Short() {
		maxEntries = 4
	}
	allowedSources := map[proto.MemoryInjectionSource]bool{
		proto.MemoryInjectionSourceLocalKB:       true,
		proto.MemoryInjectionSourceExtension:     true,
		proto.MemoryInjectionSourceProjectShared: true,
	}
	sourcePool := []string{"", "archive", "local", "kb", "local_kb", "extension-alpha", "custom-memory", "/private/dir/plugin"}
	pathPool := []string{"chats/c1/summary.md", "projects/alpha/private.jsonl", "/home/example/secrets/notes.md", "docs/internal/plan.md"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, maxEntries).Draw(rt, "entries")
		entries := make([]Entry, 0, n)
		for i := range n {
			body := fmt.Sprintf("fact-%d %s score=0.9%d path=%s", i,
				rapid.StringMatching(`[a-zA-Z0-9 _-]{4,24}`).Draw(rt, fmt.Sprintf("body_%d", i)),
				rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("score_%d", i)),
				rapid.SampledFrom(pathPool).Draw(rt, fmt.Sprintf("path_%d", i)),
			)
			ref := rapid.SampledFrom(pathPool).Draw(rt, fmt.Sprintf("ref_%d", i))
			e, ok, _ := FromWire(wire.MemoryEntry{
				ID:        fmt.Sprintf("e-%d", i),
				Text:      body,
				SourceRef: ref,
				Layer:     "fact",
				Status:    "active",
			})
			if !ok {
				continue
			}
			e = e.AtSource(rapid.SampledFrom(sourcePool).Draw(rt, fmt.Sprintf("src_%d", i)), true, true)
			if rapid.Bool().Draw(rt, fmt.Sprintf("shared_%d", i)) {
				e = e.WithVerifiedWorkerShare()
			}
			entries = append(entries, e)
		}

		_, sent, injected := MainFactsWithInjections(entries, "en", memrecall.NewTurnDedup(), strings.ToLower)
		if len(injected) != len(sent) {
			rt.Fatalf("injected count %d != sent count %d", len(injected), len(sent))
		}
		for i, item := range injected {
			if item.Summary != "" {
				rt.Fatalf("MainFactsWithInjections item %d leaked summary %q", i, item.Summary)
			}
			if !allowedSources[item.Source] {
				rt.Fatalf("MainFactsWithInjections item %d non-closed source %q", i, item.Source)
			}
		}

		// Live display projection must never carry content summaries, raw text, or paths.
		if live := ProjectTurnMemoryInjections(injected); len(live) != 0 {
			rt.Fatalf("ProjectTurnMemoryInjections emitted items without reliable provenance: %+v", live)
		}

		// Persisting even polluted caller-supplied items strips summaries and closes source labels.
		polluted := make(proto.TurnMemoryInjections, len(injected))
		for i, item := range injected {
			polluted[i] = proto.TurnMemoryInjection{
				Summary: fmt.Sprintf("raw body /home/example/private-%d.md match=alpha score=0.99", i),
				Source:  proto.MemoryInjectionSource(rapid.SampledFrom(sourcePool).Draw(rt, fmt.Sprintf("pollute_src_%d", i))),
			}
			if item.Source == proto.MemoryInjectionSourceProjectShared {
				polluted[i].Source = proto.MemoryInjectionSourceProjectShared
			}
		}
		st := &fakeTurnMemoryStore{}
		RecordTurnMemoryInjection(context.Background(), st, "conv-root", "box-a", "s1", "cid-1", "query text", polluted, nil)
		if len(polluted) > 0 {
			if len(st.records) != 1 || len(st.records[0].Items) != len(polluted) {
				rt.Fatalf("recorded rows = %+v, want 1 row with %d items", st.records, len(polluted))
			}
			for i, recItem := range st.records[0].Items {
				if recItem.Summary != "" {
					rt.Fatalf("persisted item %d leaked summary %q", i, recItem.Summary)
				}
				if !allowedSources[recItem.Source] {
					rt.Fatalf("persisted item %d non-closed source %q", i, recItem.Source)
				}
			}
		}
	})
}
