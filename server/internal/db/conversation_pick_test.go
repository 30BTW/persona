package db

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A second connection can replace the same choice after inspection. Both
// the pick and its version must roll back when the conditional write loses.
func TestConversationPickGuardPostgres(t *testing.T) {
	ctx := t.Context()
	d, url := historyDB(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	other, err := Open(ctx, url, ManagerSet)
	must(err)
	defer other.Close()
	const m, id = "root-machine", "root-chat"
	read := func() PickVersion {
		t.Helper()
		got, err := other.ConversationPickVersion(ctx, m, id)
		must(err)
		return got
	}
	reject := func(err error, v PickVersion) {
		t.Helper()
		if !errors.Is(err, ErrConversationEpoch) || read() != v {
			t.Fatalf("stale write: %v, version %+v, want %+v", err, read(), v)
		}
	}

	book := json.RawMessage(`{"root-chat":{"machine_id":"root-machine","launcher":"backup"}}`)
	forward := PickVersion{Epoch: 1, OperationID: "resume", Level: proto.SwitchResume}
	must(d.PutOriginalConversationPick(ctx, m, id, book, &forward))
	if v := read(); v.Revision != 1 || v.OperationID != "resume" || v.Level != proto.SwitchResume {
		t.Fatalf("original resume: %+v", v)
	}
	back := PickVersion{Epoch: 1, Revision: 1, OperationID: "back", Level: proto.SwitchResume}
	must(other.PutOriginalConversationPick(ctx, m, id, book, nil))
	v := read()
	reject(d.PutOriginalConversationPick(ctx, m, id, json.RawMessage(`{}`), &back), v)
	var picks map[string]json.RawMessage
	_, err = d.Setting(ctx, ModelPicksKey, &picks)
	must(err)
	if len(picks[id]) == 0 || v.Revision != 2 || v.OperationID != "" {
		t.Fatalf("reselection lost: %+v %+v", picks, v)
	}

	op := prepareLogicalSwitch(t, d)
	must(d.ActivateConversationSegment(ctx, m, id, op.OperationID, 1))
	must(d.ResolveConversationSwitch(ctx, m, id, op.OperationID, "accepted", ""))
	v = read()
	if v.Revision != 3 || v.SegmentID != "second" || v.Epoch != 2 || v.OperationID != op.OperationID || v.Level != proto.SwitchHandoff {
		t.Fatalf("handoff: %+v", v)
	}
	sw := PickVersion{Epoch: 2, Revision: v.Revision, OperationID: "switch", Level: proto.SwitchResume, SegmentID: "second"}
	must(d.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "backup", Model: "b", Switch: &sw}))
	v = read()
	if v.Revision != 4 || v.Level != proto.SwitchResume || v.OperationID != "switch" {
		t.Fatalf("segment resume: %+v", v)
	}
	sw.OperationID, sw.Revision = "late", v.Revision
	for _, model := range []string{"c", "b"} {
		must(other.SetConversationSegmentModes(ctx, m, id, 2, "second", &model, nil, nil))
	}
	v = read()
	if v.Revision != 6 || v.OperationID != "" {
		t.Fatalf("mode writes: %+v", v)
	}
	reject(d.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "original", Switch: &sw}), v)

	// A handoff return must check at admission and again after preparation.
	ret := ConversationSwitch{OperationID: "return", ExpectedEpoch: 2, SourceSegment: "second", Request: json.RawMessage(`{}`), ExpectedPickRevision: &sw.Revision}
	reject(d.BeginConversationSwitch(ctx, m, id, ret), v)
	ret.ExpectedPickRevision = &v.Revision
	must(d.BeginConversationSwitch(ctx, m, id, ret))
	must(d.PrepareConversationSegment(ctx, m, id, "return", switchTestTarget("third", "third-chat", "h3"), SegmentRoute{}, 8))
	must(other.SetConversationPick(ctx, m, id, 2, ConversationPick{Launcher: "backup", Model: "b"}))
	reject(other.ActivateConversationSegment(ctx, m, id, "return", 2), read())
	c, err := d.LogicalConversation(ctx, m, id)
	must(err)
	if a, ok := c.Active(); !ok || c.Epoch != 2 || c.Switch != nil || a.ID != "second" || a.Launcher != "backup" || a.Model != "b" {
		t.Fatalf("late return changed the source: %+v", c)
	}
	receipt, err := d.ConversationSwitch(ctx, m, id, "return")
	must(err)
	if receipt == nil || receipt.Phase != "rejected" {
		t.Fatalf("late activation did not settle: %+v", receipt)
	}

	must(d.PutConversationDeletion(ctx, m, id, json.RawMessage(`{}`)))
	if read() != (PickVersion{}) {
		t.Fatal("a deleted conversation retained switch ownership")
	}
	if err := other.PutOriginalConversationPick(ctx, m, id, book, &back); !errors.Is(err, ErrConversationDeleted) {
		t.Fatalf("late pick after deletion: %v", err)
	}
}
