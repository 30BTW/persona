package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const legacyRequestID = "req legacy 1"

func seedReceipts(t *testing.T, raw string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLegacyRequestIDReceiptsLoadOnUpgrade(t *testing.T) {
	dir := seedReceipts(t, `{
		"req legacy 1": {
			"key": "homebox_create_item:legacy",
			"status": "done",
			"started_at": "2026-01-01T00:00:00Z",
			"text": "Created legacy item"
		},
		"req-two": {
			"key": "homebox_create_item:two",
			"status": "pending",
			"started_at": "2026-01-01T00:00:00Z"
		}
	}`)
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("legacy receipts with internal-space request ids must load: %v", err)
	}
	s.mu.Lock()
	got, ok := s.entries[legacyRequestID]
	s.mu.Unlock()
	if !ok {
		t.Fatal("legacy request id missing after load")
	}
	if got.Status != "done" || got.Text != "Created legacy item" {
		t.Fatalf("legacy receipt not readable: %+v", got)
	}
}

func TestLegacyRequestIDStillRejectedAtNewActionEntry(t *testing.T) {
	a := &app{client: newClient("https://homebox.example", testToken), receipts: mustOpenStore(t)}
	_, err := a.doAction(context.Background(), legacyRequestID, "homebox_create_item", []byte(redCreateArgs))
	if !errors.Is(err, errInvalidRequestID) {
		t.Fatalf("doAction err=%v, want errInvalidRequestID for a new legacy-shaped id", err)
	}

	// The connector entry rejects before dispatching as well.
	envelope, _ := json.Marshal(map[string]any{
		"contribution": connectorID,
		"request_id":   legacyRequestID,
		"name":         "homebox_create_item",
		"args":         json.RawMessage(redCreateArgs),
	})
	if _, err := a.connector(context.Background(), "actions.do", envelope); !errors.Is(err, errInvalidRequestID) {
		t.Fatalf("connector err=%v, want errInvalidRequestID", err)
	}
}

func TestLegacyRequestIDLoadRejectsEmptyBlankAndOverlongKeys(t *testing.T) {
	overlong := make([]byte, maxRequestIDBytes+1)
	for i := range overlong {
		overlong[i] = 'a'
	}
	for name, id := range map[string]string{
		"empty":    "",
		"blank":    "   \t\n",
		"overlong": string(overlong),
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]map[string]string{
				id: {"key": "k", "status": "done", "started_at": "2026-01-01T00:00:00Z"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(seedReceipts(t, string(raw))); !errors.Is(err, errReceiptInvalid) {
				t.Fatalf("err=%v, want errReceiptInvalid for %q", err, id)
			}
		})
	}
}
