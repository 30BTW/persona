package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDecorateStateSeparatesTodoCreationIDFromShareCreationID(t *testing.T) {
	n := &Node{state: newRecords()}

	// 1. New node with both opaque sharing creation_id and todo_creation_id:
	// decorateState MUST expose todo_creation_id (not sharing creation_id).
	sNew := &proto.Session{SessionID: "sess-new", Launcher: "claude", Cwd: "/workspace"}
	out, err := n.creationResultWithTodo(sNew, nil, "", "SHAREOPAQUE1234567890", "SHAREINC1234567890", "todo_abc123")
	if err != nil {
		t.Fatalf("creationResultWithTodo: %v", err)
	}
	reply := out.(map[string]any)
	if reply["creation_id"] != "SHAREOPAQUE1234567890" || reply["incarnation"] != "SHAREINC1234567890" {
		t.Fatalf("expected opaque sharing receipt in reply, got %+v", reply)
	}
	st, ok := recordtest.Get(n.state, "sess-new")
	if !ok || st.CreationID != "SHAREOPAQUE1234567890" || st.Incarnation != "SHAREINC1234567890" || st.TodoCreationID != "todo_abc123" {
		t.Fatalf("unexpected persisted state: ok=%v %+v", ok, st)
	}
	// Subsequent state update must keep TodoCreationID immutable.
	recordtest.Put(n.state, "sess-new", recordtest.Row{Launcher: "claude", Cwd: "/workspace", TodoCreationID: "todo_overwrite_attempt"})
	st, _ = recordtest.Get(n.state, "sess-new")
	if st.TodoCreationID != "todo_abc123" || st.CreationID != "SHAREOPAQUE1234567890" {
		t.Fatalf("state merge did not preserve immutable IDs: %+v", st)
	}
	decNew := &proto.Session{SessionID: "sess-new"}
	n.decorateState(decNew, false)
	if decNew.CreationID() != "todo_abc123" {
		t.Fatalf("decorateState CreationID = %q, want %q", decNew.CreationID(), "todo_abc123")
	}

	// 2. Direct human-started session with opaque sharing creation_id only (no todo_creation_id):
	// decorateState MUST NOT leak opaque sharing creation_id onto proto.Session.Hierarchy.CreationID.
	sDirect := &proto.Session{SessionID: "sess-direct", Launcher: "claude", Cwd: "/workspace"}
	if _, err := n.creationResultWithTodo(sDirect, nil, "", "SHAREONLY999999999999", "SHAREINC9999999999", ""); err != nil {
		t.Fatalf("creationResultWithTodo direct: %v", err)
	}
	decDirect := &proto.Session{SessionID: "sess-direct"}
	n.decorateState(decDirect, false)
	if decDirect.CreationID() != "" {
		t.Fatalf("opaque sharing creation_id leaked to Session.CreationID(): %q", decDirect.CreationID())
	}

	// 3. Unattended delegated start on new node with todo_creation_id only (no sharing receipt):
	// TodoCreationID is recorded, CreationID/Incarnation remain empty, decorateState exposes todo_id.
	sUnattended := &proto.Session{SessionID: "sess-unattended", Launcher: "claude", Cwd: "/workspace"}
	if _, err := n.creationResultWithTodo(sUnattended, nil, "", "", "", "todo_unattended1"); err != nil {
		t.Fatalf("creationResultWithTodo unattended: %v", err)
	}
	stUn, ok := recordtest.Get(n.state, "sess-unattended")
	if !ok || stUn.TodoCreationID != "todo_unattended1" || stUn.CreationID != "" || stUn.Incarnation != "" {
		t.Fatalf("unexpected unattended state: ok=%v %+v", ok, stUn)
	}
	decUn := &proto.Session{SessionID: "sess-unattended"}
	n.decorateState(decUn, false)
	if decUn.CreationID() != "todo_unattended1" {
		t.Fatalf("unattended decorateState CreationID = %q, want %q", decUn.CreationID(), "todo_unattended1")
	}

	// 4. Legacy node state (old manager sent creation_id=todo_legacy1, incarnation=start_xxx, no TodoCreationID):
	// decorateState keeps legacy todo_ auto-link compatibility.
	recordtest.Put(n.state, "sess-legacy", recordtest.Row{Launcher: "claude", Cwd: "/workspace", CreationID: "todo_legacy1", Incarnation: "start_abcdef01"})
	decLegacy := &proto.Session{SessionID: "sess-legacy"}
	n.decorateState(decLegacy, false)
	if decLegacy.CreationID() != "todo_legacy1" {
		t.Fatalf("legacy decorateState CreationID = %q, want %q", decLegacy.CreationID(), "todo_legacy1")
	}
}
