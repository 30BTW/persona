package ledger

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func ptr(b bool) *bool { return &b }

func TestStoredBackfillLegacyTrustPointerSemantics(t *testing.T) {
	b, _ := newBook(t, newRowStore())
	run := func(it *record.InboxItem) *record.InboxItem {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.Stored(it)
		return it
	}

	legacy := run(&record.InboxItem{ID: "legacy", Source: "larkcli", Connector: &assistantwire.InboxConnector{Thread: "t1"}})
	if legacy.SourceTrusted == nil || !*legacy.SourceTrusted {
		t.Fatalf("qualifying legacy larkcli row must be backfilled true: %+v", legacy.SourceTrusted)
	}

	spoof := run(&record.InboxItem{ID: "spoof", Source: "larkcli", Connector: nil,
		Group: &assistantwire.InboxGroup{Connector: "lark", Thread: "chat:1"}})
	if spoof.SourceTrusted != nil {
		t.Fatalf("successor plugin group without connector must stay nil: %+v", spoof.SourceTrusted)
	}

	declaredFalse := run(&record.InboxItem{ID: "false", Source: "larkcli", Connector: &assistantwire.InboxConnector{}, SourceTrusted: ptr(false)})
	if declaredFalse.SourceTrusted == nil || *declaredFalse.SourceTrusted {
		t.Fatal("an explicit stored false must never be overwritten by backfill")
	}

	declaredTrue := run(&record.InboxItem{ID: "true", Source: "example", SourceTrusted: ptr(true)})
	if declaredTrue.SourceTrusted == nil || !*declaredTrue.SourceTrusted {
		t.Fatal("an explicit stored true is preserved regardless of source id")
	}
}

func TestTrustMarkerJSONRoundTripAndProjections(t *testing.T) {
	it := &record.InboxItem{ID: "a", Source: "larkcli", SourceTrusted: ptr(false)}
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	var decoded record.InboxItem
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.SourceTrusted == nil || *decoded.SourceTrusted {
		t.Fatalf("false must persist distinctly from nil: %+v", decoded.SourceTrusted)
	}

	nilRow := &record.InboxItem{ID: "old"}
	raw, _ = json.Marshal(nilRow)
	var old record.InboxItem
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if old.SourceTrusted != nil {
		t.Fatal("a row without the field decodes to nil")
	}

	listed := it.Listed()
	if listed.SourceTrusted != nil {
		t.Fatal("Listed must clear the internal marker")
	}
	slot := it.ExtensionSlotCopy()
	if slot.SourceTrusted != nil {
		t.Fatal("ExtensionSlotCopy must clear the internal marker")
	}
}
