package logicalhistory

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSegmentListOmitsUnpickedModel(t *testing.T) {
	logical := &db.LogicalConversation{
		MachineID: "server", SessionID: "chat", Epoch: 2,
		Segments: []logwire.Segment{
			{ID: "seg-2", Ordinal: 2, MachineID: "server", SessionID: "active", State: "active",
				Engine: "claude", Launcher: "claude", Model: "claude-opus", Effort: "high"},
			{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "first", State: "retired",
				Engine: "claude", Launcher: "claude"},
		},
	}
	raw, err := segmentList(proto.Session{MachineID: "server", SessionID: "chat", Launcher: "claude"}, logical)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Epoch    int64 `json:"epoch"`
		Segments []struct {
			Ordinal  int    `json:"ordinal"`
			Launcher string `json:"launcher"`
			Model    string `json:"model"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("segment list json: %v (%s)", err, raw)
	}
	if list.Epoch != 2 || len(list.Segments) != 2 {
		t.Fatalf("epoch/segments = %d/%d", list.Epoch, len(list.Segments))
	}
	// Ordered by ordinal; the unpicked first segment keeps its launcher but omits model.
	if list.Segments[0].Ordinal != 1 || list.Segments[0].Launcher != "claude" || list.Segments[0].Model != "" {
		t.Fatalf("first segment = %+v", list.Segments[0])
	}
	if list.Segments[1].Ordinal != 2 || list.Segments[1].Model != "claude-opus" {
		t.Fatalf("second segment = %+v", list.Segments[1])
	}

	// A nil logical conversation falls back to the listed session row.
	raw, err = segmentList(proto.Session{MachineID: "server", SessionID: "chat", Launcher: "claude", Model: ""}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var fallback struct {
		Segments []struct {
			Launcher string `json:"launcher"`
			Model    string `json:"model"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(raw, &fallback); err != nil || len(fallback.Segments) != 1 {
		t.Fatalf("fallback list: %s err=%v", raw, err)
	}
	if fallback.Segments[0].Model != "" || fallback.Segments[0].Launcher != "claude" {
		t.Fatalf("fallback segment = %+v", fallback.Segments[0])
	}
}
