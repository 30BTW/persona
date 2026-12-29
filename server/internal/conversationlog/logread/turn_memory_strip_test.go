package logread

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBoundDecodeAndProjectStripMemoryInjections(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old persisted memory", Source: proto.MemoryInjectionSourceLocalKB}}
	orig := proto.Item{
		ID:               "u1#0",
		Seq:              3,
		Role:             "user",
		Kind:             proto.KindText,
		Text:             "keep user text intact",
		ClientMsgID:      "cid-1",
		MemoryInjections: legacy,
	}

	// 1. Bound must strip MemoryInjections so PutConversationPage never persists legacy capsules.
	row, err := Bound(orig)
	if err != nil {
		t.Fatalf("Bound: %v", err)
	}
	if len(row.Item.MemoryInjections) != 0 || row.Item.Text != orig.Text {
		t.Fatalf("Bound item = %+v, want no MemoryInjections and preserved text", row.Item)
	}
	raw, err := json.Marshal(row.Item)
	if err != nil {
		t.Fatalf("marshal bounded item: %v", err)
	}
	if strings.Contains(string(raw), "memory_injections") || strings.Contains(string(raw), "Old persisted memory") {
		t.Fatalf("bounded JSON leaked legacy capsule: %s", raw)
	}
	if len(orig.MemoryInjections) != 1 {
		t.Fatal("Bound mutated caller input")
	}

	// 2. StoredItems.Decode must strip legacy MemoryInjections already persisted in Postgres rows.
	legacyPayload, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal legacy payload: %v", err)
	}
	stored := StoredItems{{Payload: legacyPayload, Complete: true, SourceBytes: len(legacyPayload)}}
	decoded, err := stored.Decode(context.Background())
	if err != nil || len(decoded) != 1 {
		t.Fatalf("Decode = (%+v, %v), want 1 item", decoded, err)
	}
	if len(decoded[0].Item.MemoryInjections) != 0 || decoded[0].Item.Text != orig.Text {
		t.Fatalf("decoded stored item leaked MemoryInjections: %+v", decoded[0].Item)
	}

	// 3. Project must strip MemoryInjections across logical segments.
	seg := logwire.Segment{ID: "seg-1", Ordinal: 2, State: "active", MachineID: "m1", SessionID: "s1", Offset: 10}
	projected, ok, err := Project(seg, orig, "root", "logical-1", "h1")
	if err != nil || !ok {
		t.Fatalf("Project = (%+v, %v, %v)", projected, ok, err)
	}
	if len(projected.MemoryInjections) != 0 || projected.Text != orig.Text {
		t.Fatalf("projected item leaked MemoryInjections: %+v", projected)
	}
}
