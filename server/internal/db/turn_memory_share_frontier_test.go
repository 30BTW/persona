package db

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func shareTestLegacyItems() []proto.Item {
	legacy := proto.TurnMemoryInjections{{
		Summary: "legacy share summary",
		Source:  proto.MemoryInjectionSourceLocalKB,
	}}
	return []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Keep share question", ClientMsgID: "cid-1", MemoryInjections: legacy},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Keep share answer", MemoryInjections: legacy},
	}
}

func shareTestProject(items []assistantshare.LedgerItem, previous *assistantshare.Frontier) assistantshare.Result {
	input := assistantshare.NewConversationInput("m1", "conv-share").
		WithOrigin("user").
		WithLogicalState(1, 0, false, false, true).
		WithSegments(assistantshare.NewSegmentInput(1, "seg-1", "m1", "phys-1", "hist-1", 0, 2, nil, true, items))
	return assistantshare.Project(input, previous)
}

func shareTestLedgerFromPrepared(tb interface{ Fatalf(string, ...any) }, prepared []preparedConversationItem) []assistantshare.LedgerItem {
	rows := append([]preparedConversationItem(nil), prepared...)
	slices.SortFunc(rows, func(a, b preparedConversationItem) int {
		if a.seq != b.seq {
			return a.seq - b.seq
		}
		if a.position != b.position {
			return a.position - b.position
		}
		return strings.Compare(a.id, b.id)
	})
	out := make([]assistantshare.LedgerItem, 0, len(rows))
	for _, row := range rows {
		var it proto.Item
		if err := json.Unmarshal(row.payload, &it); err != nil {
			tb.Fatalf("decode prepared payload %s: %v", row.id, err)
		}
		out = append(out, assistantshare.NewLedgerItem(row.id, row.seq, row.position, row.complete, row.sourceBytes, row.payload, it))
	}
	return out
}

func shareTestStoredFrontier(tb interface{ Fatalf(string, ...any) }, res assistantshare.Result) assistantshare.Frontier {
	raw, err := json.Marshal(res.Frontier())
	if err != nil {
		tb.Fatalf("marshal frontier: %v", err)
	}
	var stored assistantshare.Frontier
	if err := json.Unmarshal(raw, &stored); err != nil {
		tb.Fatalf("unmarshal frontier: %v", err)
	}
	return stored
}

func shareTestExisting(items []proto.Item) map[string]existingConversationItem {
	existing := make(map[string]existingConversationItem, len(items))
	for _, it := range items {
		raw, _ := json.Marshal(it)
		existing[it.ID] = existingConversationItem{payload: raw, sourceBytes: len(raw)}
	}
	return existing
}

func TestEquivalentItemPayloadIgnoringMemoryInjections(t *testing.T) {
	plain := []byte(`{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"hello"}`)
	legacy := []byte(`{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"hello","memory_injections":[{"summary":"old","source":"local_kb"}]}`)
	escaped := []byte(fmt.Sprintf(`{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"hello","%s":[{"summary":"old","source":"local_kb"}]}`, "\\u006demory_injections"))
	if !equivalentItemPayloadIgnoringMemoryInjections(plain, legacy) || !equivalentItemPayloadIgnoringMemoryInjections(plain, escaped) {
		t.Fatal("payloads differing only by memory_injections must be equivalent")
	}
	if equivalentItemPayloadIgnoringMemoryInjections(plain, []byte(`{"id":"u1#0","seq":1,"role":"user","kind":"text","text":"changed"}`)) {
		t.Fatal("changed body must not be equivalent")
	}
	if equivalentItemPayloadIgnoringMemoryInjections(plain, []byte(`{"id":"u1#0","seq":1,"role":"assistant","kind":"text","text":"hello"}`)) {
		t.Fatal("changed role must not be equivalent")
	}
	if equivalentItemPayloadIgnoringMemoryInjections(plain, []byte(`not-json`)) || equivalentItemPayloadIgnoringMemoryInjections(plain, []byte(`null`)) {
		t.Fatal("invalid payloads must not be equivalent")
	}

	prepared := []preparedConversationItem{
		{id: "u1#0", seq: 1, payload: plain, sourceBytes: len(plain)},
		{id: "u2#0", seq: 2, payload: []byte(`{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"new"}`), sourceBytes: 10},
	}
	existing := map[string]existingConversationItem{
		"u1#0": {payload: legacy, sourceBytes: len(legacy)},
		"u2#0": {payload: []byte(`{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"old","memory_injections":[{"summary":"old","source":"local_kb"}]}`), sourceBytes: 99},
	}
	preserveLegacyMemoryInjectionPayloads(prepared, existing)
	if string(prepared[0].payload) != string(legacy) || prepared[0].sourceBytes != len(legacy) {
		t.Fatalf("equivalent rewrite = (%s, %d), want legacy payload preserved", prepared[0].payload, prepared[0].sourceBytes)
	}
	if string(prepared[1].payload) != `{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"new"}` || prepared[1].sourceBytes != 10 {
		t.Fatalf("changed rewrite = (%s, %d), want new payload kept", prepared[1].payload, prepared[1].sourceBytes)
	}
}

func TestLegacyAssistantShareFrontierSurvivesMemoryInjectionStripRewrite(t *testing.T) {
	legacyItems := shareTestLegacyItems()
	legacyLedger := make([]assistantshare.LedgerItem, 0, len(legacyItems))
	for _, it := range legacyItems {
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatalf("marshal legacy item: %v", err)
		}
		legacyLedger = append(legacyLedger, assistantshare.NewLedgerItem(it.ID, it.Seq, 0, true, len(raw), raw, it))
	}
	legacy := shareTestProject(legacyLedger, nil)
	if !legacy.Complete() || len(legacy.Messages()) != 2 {
		t.Fatalf("legacy project = complete %v reason %q messages %d", legacy.Complete(), legacy.Reason(), len(legacy.Messages()))
	}
	stored := shareTestStoredFrontier(t, legacy)

	stripped := make([]proto.Item, 0, len(legacyItems))
	for _, it := range legacyItems {
		it.MemoryInjections = nil
		stripped = append(stripped, it)
	}
	prepared, _, err := prepareConversationPageRows(ConversationPage{
		MachineID:  "m1",
		SessionID:  "phys-1",
		History:    "hist-1",
		FromSeq:    0,
		ThroughSeq: 2,
		Items:      stripped,
	})
	if err != nil {
		t.Fatalf("prepare stripped page: %v", err)
	}
	for _, row := range prepared {
		if strings.Contains(string(row.payload), "memory_injections") {
			t.Fatalf("prepared rewrite payload still contains memory_injections: %s", row.payload)
		}
	}

	preserveLegacyMemoryInjectionPayloads(prepared, shareTestExisting(legacyItems))
	for i, it := range legacyItems {
		raw, _ := json.Marshal(it)
		if string(prepared[i].payload) != string(raw) || prepared[i].sourceBytes != len(raw) {
			t.Fatalf("prepared[%d] = payload %s source_bytes %d, want preserved %s (%d)", i, prepared[i].payload, prepared[i].sourceBytes, raw, len(raw))
		}
	}

	continued := shareTestProject(shareTestLedgerFromPrepared(t, prepared), &stored)
	if !continued.Complete() {
		t.Fatalf("projection after rewrite failed: reason %q", continued.Reason())
	}
	if len(continued.Messages()) != len(legacy.Messages()) {
		t.Fatalf("messages after rewrite = %d, want %d", len(continued.Messages()), len(legacy.Messages()))
	}
	for i, m := range continued.Messages() {
		if m.Message.Text != legacy.Messages()[i].Message.Text || m.Identity != legacy.Messages()[i].Identity {
			t.Fatalf("message[%d] = %+v, want %+v", i, m, legacy.Messages()[i])
		}
	}
	beforeFrontier, _ := json.Marshal(legacy.Frontier())
	afterFrontier, _ := json.Marshal(continued.Frontier())
	if string(beforeFrontier) != string(afterFrontier) {
		t.Fatalf("frontier changed across metadata-only rewrite: %s -> %s", beforeFrontier, afterFrontier)
	}
	rawMessages, err := json.Marshal(continued.Messages())
	if err != nil {
		t.Fatalf("marshal share messages: %v", err)
	}
	if strings.Contains(string(rawMessages), "memory_injections") || strings.Contains(string(rawMessages), "legacy share summary") {
		t.Fatalf("share output leaked legacy capsule: %s", rawMessages)
	}

	tamperCases := []struct {
		name string
		edit func([]proto.Item)
	}{
		{name: "body", edit: func(items []proto.Item) { items[0].Text = "Tampered share question" }},
		{name: "role", edit: func(items []proto.Item) { items[0].Role = "assistant" }},
		{name: "kind", edit: func(items []proto.Item) { items[0].Kind = proto.KindNotice }},
		{name: "structure", edit: func(items []proto.Item) { items[0].Seq, items[1].Seq = items[1].Seq, items[0].Seq }},
		{name: "extra_field", edit: func(items []proto.Item) { items[0].ToolName = "unexpected" }},
	}
	for _, tc := range tamperCases {
		t.Run("tamper_"+tc.name, func(t *testing.T) {
			changed := append([]proto.Item(nil), stripped...)
			tc.edit(changed)
			page, _, err := prepareConversationPageRows(ConversationPage{
				MachineID:  "m1",
				SessionID:  "phys-1",
				History:    "hist-1",
				FromSeq:    0,
				ThroughSeq: 2,
				Items:      changed,
			})
			if err != nil {
				t.Fatalf("prepare tampered page: %v", err)
			}
			preserveLegacyMemoryInjectionPayloads(page, shareTestExisting(legacyItems))
			res := shareTestProject(shareTestLedgerFromPrepared(t, page), &stored)
			if res.Complete() || res.Reason() != assistantshare.ReasonSourceChanged {
				t.Fatalf("tampered %s result = (complete %v, reason %q), want source_changed", tc.name, res.Complete(), res.Reason())
			}
		})
	}

	t.Run("tamper_complete_flag", func(t *testing.T) {
		page, _, err := prepareConversationPageRows(ConversationPage{
			MachineID:  "m1",
			SessionID:  "phys-1",
			History:    "hist-1",
			FromSeq:    0,
			ThroughSeq: 2,
			Items:      stripped,
		})
		if err != nil {
			t.Fatalf("prepare page: %v", err)
		}
		preserveLegacyMemoryInjectionPayloads(page, shareTestExisting(legacyItems))
		page[0].complete = false
		res := shareTestProject(shareTestLedgerFromPrepared(t, page), &stored)
		if res.Complete() || res.Reason() != assistantshare.ReasonSourceChanged {
			t.Fatalf("tampered complete flag result = (complete %v, reason %q), want source_changed", res.Complete(), res.Reason())
		}
	})

	t.Run("tamper_stored_payload_directly", func(t *testing.T) {
		raw, err := json.Marshal(legacyItems[0])
		if err != nil {
			t.Fatalf("marshal legacy item: %v", err)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("decode legacy payload: %v", err)
		}
		obj["text"], _ = json.Marshal("Directly tampered question")
		tamperedRaw, err := json.Marshal(obj)
		if err != nil {
			t.Fatalf("encode tampered payload: %v", err)
		}
		var tamperedItem proto.Item
		if err := json.Unmarshal(tamperedRaw, &tamperedItem); err != nil {
			t.Fatalf("decode tampered item: %v", err)
		}
		ledger := []assistantshare.LedgerItem{
			assistantshare.NewLedgerItem(legacyItems[0].ID, legacyItems[0].Seq, 0, true, len(tamperedRaw), tamperedRaw, tamperedItem),
		}
		rawSecond, _ := json.Marshal(legacyItems[1])
		ledger = append(ledger, assistantshare.NewLedgerItem(legacyItems[1].ID, legacyItems[1].Seq, 0, true, len(rawSecond), rawSecond, legacyItems[1]))
		res := shareTestProject(ledger, &stored)
		if res.Complete() || res.Reason() != assistantshare.ReasonSourceChanged {
			t.Fatalf("direct tamper result = (complete %v, reason %q), want source_changed", res.Complete(), res.Reason())
		}
	})
}

func TestPreserveLegacyMemoryInjectionPayloadsRapid(t *testing.T) {
	maxItems := 5
	minRuns := 20
	if testing.Short() {
		maxItems = 3
		minRuns = 4
	}
	runs, preservedSeen, tamperSeen := 0, 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		runs++
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			it := proto.Item{
				ID:   fmt.Sprintf("i-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("keep share text %d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy share summary %d", i),
					Source:  proto.MemoryInjectionSourceLocalKB,
				}}
				preservedSeen++
			}
			items = append(items, it)
		}
		legacyLedger := make([]assistantshare.LedgerItem, 0, n)
		for _, it := range items {
			raw, err := json.Marshal(it)
			if err != nil {
				rt.Fatalf("marshal legacy item: %v", err)
			}
			legacyLedger = append(legacyLedger, assistantshare.NewLedgerItem(it.ID, it.Seq, 0, true, len(raw), raw, it))
		}
		legacyInput := assistantshare.NewConversationInput("m1", "conv-rapid").
			WithOrigin("user").
			WithLogicalState(1, 0, false, false, true).
			WithSegments(assistantshare.NewSegmentInput(1, "seg-1", "m1", "phys-1", "hist-1", 0, n, nil, true, legacyLedger))
		legacy := assistantshare.Project(legacyInput, nil)
		if !legacy.Complete() {
			rt.Fatalf("legacy project failed: %q", legacy.Reason())
		}
		stored := shareTestStoredFrontier(rt, legacy)

		stripped := make([]proto.Item, 0, n)
		for _, it := range items {
			it.MemoryInjections = nil
			stripped = append(stripped, it)
		}
		tamper := rapid.Bool().Draw(rt, "tamper")
		if tamper {
			tamperSeen++
			kind := rapid.IntRange(0, 2).Draw(rt, "tamper_kind")
			for i := range stripped {
				switch kind {
				case 0:
					stripped[i].Text = "changed share text"
				case 1:
					if stripped[i].Role == "assistant" {
						stripped[i].Role = "user"
					} else {
						stripped[i].Role = "assistant"
					}
				default:
					stripped[i].Kind = proto.KindNotice
				}
			}
		}
		prepared, _, err := prepareConversationPageRows(ConversationPage{
			MachineID:  "m1",
			SessionID:  "phys-1",
			History:    "hist-1",
			FromSeq:    0,
			ThroughSeq: n,
			Items:      stripped,
		})
		if err != nil {
			rt.Fatalf("prepare page: %v", err)
		}
		preserveLegacyMemoryInjectionPayloads(prepared, shareTestExisting(items))
		if tamper {
			for _, row := range prepared {
				if strings.Contains(string(row.payload), "memory_injections") {
					rt.Fatalf("tampered rewrite kept legacy payload: %s", row.payload)
				}
			}
			ledger := shareTestLedgerFromPrepared(rt, prepared)
			res := assistantshare.Project(assistantshare.NewConversationInput("m1", "conv-rapid").
				WithOrigin("user").
				WithLogicalState(1, 0, false, false, true).
				WithSegments(assistantshare.NewSegmentInput(1, "seg-1", "m1", "phys-1", "hist-1", 0, n, nil, true, ledger)), &stored)
			if res.Complete() || res.Reason() != assistantshare.ReasonSourceChanged {
				rt.Fatalf("tampered projection = (complete %v, reason %q), want source_changed", res.Complete(), res.Reason())
			}
			return
		}
		for i, it := range items {
			raw, err := json.Marshal(it)
			if err != nil {
				rt.Fatalf("marshal legacy item: %v", err)
			}
			if string(prepared[i].payload) != string(raw) || prepared[i].sourceBytes != len(raw) {
				rt.Fatalf("prepared[%d] payload changed: %s (%d), want %s (%d)", i, prepared[i].payload, prepared[i].sourceBytes, raw, len(raw))
			}
		}
		ledger := shareTestLedgerFromPrepared(rt, prepared)
		continued := assistantshare.Project(assistantshare.NewConversationInput("m1", "conv-rapid").
			WithOrigin("user").
			WithLogicalState(1, 0, false, false, true).
			WithSegments(assistantshare.NewSegmentInput(1, "seg-1", "m1", "phys-1", "hist-1", 0, n, nil, true, ledger)), &stored)
		if !continued.Complete() {
			rt.Fatalf("continued projection failed: %q", continued.Reason())
		}
		rawMessages, err := json.Marshal(continued.Messages())
		if err != nil {
			rt.Fatalf("marshal messages: %v", err)
		}
		if strings.Contains(string(rawMessages), "memory_injections") || strings.Contains(string(rawMessages), "legacy share summary") {
			rt.Fatalf("share output leaked legacy capsule: %s", rawMessages)
		}
	})
	if runs < minRuns {
		t.Fatalf("property ran %d times, want at least %d", runs, minRuns)
	}
	if preservedSeen == 0 {
		t.Fatal("property never drew a legacy memory capsule")
	}
	if tamperSeen == 0 {
		t.Fatal("property never drew a tampered rewrite")
	}
}
