package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/safefile"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReceiptTrimmingKeepsPendingReservations(t *testing.T) {
	pending := toolReceipt{RequestID: "pending", Contribution: "household_save", ArgsHash: "h", Pending: true}
	committed := func(id string) toolReceipt {
		return toolReceipt{RequestID: id, Contribution: "household_save", ArgsHash: "h", ResultText: id}
	}
	got, err := trimReceipts([]toolReceipt{committed("c1"), pending, committed("c2"), committed("c3")}, 2, 0, "c3")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].RequestID != "pending" || got[1].RequestID != "c3" {
		t.Fatalf("trimmed = %+v, want pending and newest committed", got)
	}
	onlyPending := []toolReceipt{pending}
	raw, err := encodeReceipts(onlyPending)
	if err != nil {
		t.Fatal(err)
	}
	pendingLimit := int64(len(raw))
	keptRaw, err := encodeReceipts([]toolReceipt{pending, committed("c2")})
	if err != nil {
		t.Fatal(err)
	}
	keptLimit := int64(len(keptRaw))
	got, err = trimReceipts([]toolReceipt{committed("c1"), pending, committed("c2")}, 0, keptLimit, "c2")
	if err != nil || len(got) != 2 || got[0].RequestID != "pending" || got[1].RequestID != "c2" {
		t.Fatalf("byte trim = %+v, %v; want pending and kept entry", got, err)
	}
	if _, err := trimReceipts(onlyPending, 0, pendingLimit-1, ""); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("over-limit pending trim = %v, want ErrTooLarge", err)
	}
	onlyRaw, err := encodeReceipts([]toolReceipt{committed("only")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trimReceipts([]toolReceipt{committed("only")}, 0, int64(len(onlyRaw))-1, "only"); !errors.Is(err, safefile.ErrTooLarge) {
		t.Fatalf("over-limit kept entry trim = %v, want ErrTooLarge", err)
	}
}

func TestReceiptBeginTrimsCommittedEntriesForRoom(t *testing.T) {
	dir := t.TempDir()
	rs := openReceiptStore(dir)
	rs.maxBytes = 1024
	record := func(id, text string) {
		t.Helper()
		if err := rs.record(toolReceipt{RequestID: id, Contribution: "household_save", ArgsHash: "h", ResultText: text}); err != nil {
			t.Fatal(err)
		}
	}
	record("c1", strings.Repeat("a", 380))
	record("c2", strings.Repeat("b", 380))
	if err := rs.begin(toolReceipt{RequestID: "p1", Contribution: "household_save", ArgsHash: "h"}); err != nil {
		t.Fatalf("begin near limit: %v", err)
	}
	if rec, found, err := rs.lookup("p1"); err != nil || !found || !rec.Pending {
		t.Fatalf("pending reservation = %+v found=%v err=%v", rec, found, err)
	}
	if _, found, err := rs.lookup("c1"); err != nil || found {
		t.Fatalf("oldest committed was not trimmed for room: found=%v err=%v", found, err)
	}
	if _, found, err := rs.lookup("c2"); err != nil || !found {
		t.Fatalf("newer committed was lost: found=%v err=%v", found, err)
	}
	if err := rs.record(toolReceipt{RequestID: "c3", Contribution: "household_save", ArgsHash: "h", ResultText: strings.Repeat("c", 380)}); err != nil {
		t.Fatalf("record while pending: %v", err)
	}
	if rec, found, err := rs.lookup("p1"); err != nil || !found || !rec.Pending {
		t.Fatalf("pending reservation was evicted by commit: %+v found=%v err=%v", rec, found, err)
	}
	reloaded := openReceiptStore(dir)
	if _, found, err := reloaded.lookup("p1"); err != nil || !found {
		t.Fatalf("reloaded pending reservation = found=%v err=%v", found, err)
	}
	if _, found, err := reloaded.lookup("c3"); err != nil || !found {
		t.Fatalf("reloaded newest receipt = found=%v err=%v", found, err)
	}
}

func legacyArgsDigest(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func TestReceiptReplaysLegacyFloatHashAndVersionsNewHashes(t *testing.T) {
	dir := t.TempDir()
	args := `{"id":"item-1","amount":1.0}`
	legacy := receiptFile{Version: receiptFileVersion, Entries: []toolReceipt{{
		RequestID:    "legacy-1",
		Contribution: "household_use",
		ArgsHash:     legacyArgsDigest(t, args),
		ResultText:   `{"legacy":true}`,
		At:           time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}}}
	raw, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, receiptFileName), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	var changes int
	h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { changes++ })
	out, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(args)),
		RequestID:    "legacy-1",
	})
	if err != nil || out.(wire.MCPToolCallResult).Text != `{"legacy":true}` || changes != 0 {
		t.Fatalf("legacy replay = %+v, err=%v, changes=%d", out, err, changes)
	}

	newArgs := `{"type":"item","title":"牛奶","values":{"qty":1.0}}`
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(newArgs)),
		RequestID:    "new-1",
	}); err != nil {
		t.Fatal(err)
	}
	rec, found, err := h.receipts.lookup("new-1")
	if err != nil || !found || rec.HashVersion != receiptHashVersion {
		t.Fatalf("new receipt = %+v found=%v err=%v", rec, found, err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"牛奶","values":{"qty":1}}`)),
		RequestID:    "new-1",
	}); extCode(err) != "conflict" {
		t.Fatalf("changed number spelling code = %q (%v), want conflict", extCode(err), err)
	}
}
