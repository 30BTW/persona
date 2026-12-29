//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"os"
	"path/filepath"
	"testing"
)

// The bytes of inbox.item for the item with every stored field set.
func TestInboxItemJSONBytes(t *testing.T) {
	stored, err := os.ReadFile(filepath.Join("inbox", "record", "testdata", "item_bytes", "filled_stored.json"))
	if err != nil {
		t.Fatal(err)
	}
	it := &record.InboxItem{}
	if err := json.Unmarshal(stored, it); err != nil {
		t.Fatal(err)
	}
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	h.Service.inbox.Publish(it.ID, it)
	h.Service.inbox.Release()
	raw, ok := h.Service.InboxItemJSON(context.Background(), it.ID)
	if !ok {
		t.Fatal("no such item")
	}
	var got bytes.Buffer
	if err := json.Indent(&got, raw, "", " "); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "inbox_item_json.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, append(got.Bytes(), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got.Bytes(), '\n'), want) {
		t.Fatalf("inbox.item changed: %d bytes, want %d", got.Len()+1, len(want))
	}
}
