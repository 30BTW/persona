package updateprogram

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSwitchBlocksPreservesCodesAndNamesOnlySessions(t *testing.T) {
	items := []BusyItem{
		{MachineID: "box", SessionID: "c1", Title: "working", Code: BusyConversationTurn},
		{MachineID: "box", SessionID: "c2", Title: "needed", Code: BusyConversationNeedsYou},
		{MachineID: "box", Code: BusyMachineRedeploying},
		{MachineID: "offline", Title: "offline", Code: BusyOther},
	}
	blocks := SwitchBlocks(items)
	want := []struct {
		code string
		n    int
		refs int
	}{
		{BusyConversationTurn, 1, 1},
		{BusyConversationNeedsYou, 1, 1},
		{BusyMachineRedeploying, 1, 0},
		{BusyOther, 1, 0},
	}
	if len(blocks) != len(want) {
		t.Fatalf("blocks = %+v", blocks)
	}
	for i, w := range want {
		b := blocks[i]
		if b.Code != w.code || b.Count != w.n || len(b.Refs) != w.refs {
			t.Fatalf("block %d = %+v, want %s count %d refs %d", i, b, w.code, w.n, w.refs)
		}
		for _, ref := range b.Refs {
			if ref.Kind != "conversation" || ref.ID == "" {
				t.Fatalf("invalid conversation ref: %+v", ref)
			}
		}
	}
}

func TestSwitchBlocksFoldsUnknownCodesIntoOther(t *testing.T) {
	blocks := SwitchBlocks([]BusyItem{{MachineID: "box", Code: "device_offline"}, {MachineID: "box", Code: ""}})
	if len(blocks) != 1 || blocks[0].Code != BusyOther || blocks[0].Count != 2 || len(blocks[0].Refs) != 0 {
		t.Fatalf("blocks = %+v", blocks)
	}
}

func TestProjectIdleRefusalNodeLevelRowsHaveNoSession(t *testing.T) {
	for _, reason := range []string{"device_offline", "node_outdated", "native_idle_rpc_failed"} {
		err := IdleRefusal("box", reason)
		rows := ProjectIdleRefusal(err, nil, nil, "Box", i18n.En)
		if len(rows) != 1 || rows[0].Code != BusyOther || rows[0].SessionID != "" ||
			rows[0].MachineID != "box" || rows[0].Machine != "Box" || rows[0].Title == "" {
			t.Fatalf("%s projected as %+v", reason, rows)
		}
	}
	if rows := ProjectIdleRefusal(errors.New("unrelated"), nil, nil, "Box", i18n.En); rows != nil {
		t.Fatalf("an unrelated error projected as %+v", rows)
	}
}

func TestProjectIdleRefusalSessionRowsAndDeduping(t *testing.T) {
	err := IdleRefusal("box", "session_busy_or_unknown")
	sessions := []BusyItem{
		{MachineID: "box", SessionID: "c1", Code: BusyConversationTurn},
		{MachineID: "box", SessionID: "c2", Code: BusyConversationNeedsYou},
	}
	if got := ProjectIdleRefusal(err, nil, sessions, "Box", i18n.En); len(got) != 2 || got[0].SessionID != "c1" {
		t.Fatalf("session rows = %+v", got)
	}
	shown := []BusyItem{{MachineID: "box", SessionID: "ordinary", Code: BusyConversationTurn}}
	if got := ProjectIdleRefusal(IdleRefusal("box", BusyConversationTurn), shown, nil, "Box", i18n.En); got != nil {
		t.Fatalf("the ordinary row already covers the device: %+v", got)
	}
	if got := ProjectIdleRefusal(IdleRefusal("box", BusyConversationTurn),
		[]BusyItem{{MachineID: "other", Code: BusyOther}}, nil, "Box", i18n.En); len(got) != 1 || got[0].SessionID != "" {
		t.Fatalf("another device must not suppress the refusal: %+v", got)
	}
	redeploy := ProjectIdleRefusal(IdleRefusal("box", BusyMachineRedeploying), nil, nil, "Box", i18n.En)
	if len(redeploy) != 1 || redeploy[0].Code != BusyMachineRedeploying || redeploy[0].SessionID != "" {
		t.Fatalf("redeploy refusal = %+v", redeploy)
	}
}

func TestMergeBusyItemsDedupesMachineAndConversationRows(t *testing.T) {
	base := []BusyItem{
		{MachineID: "box", Code: BusyOther},
		{MachineID: "box", SessionID: "c1", Code: BusyConversationTurn},
	}
	extra := []BusyItem{
		{MachineID: "box", Code: BusyOther},
		{MachineID: "box", SessionID: "c1", Code: BusyConversationTurn},
		{MachineID: "box", SessionID: "c2", Code: BusyConversationTurn},
	}
	merged := MergeBusyItems(base, extra)
	if len(merged) != 3 || merged[2].SessionID != "c2" {
		t.Fatalf("merged = %+v", merged)
	}
}
