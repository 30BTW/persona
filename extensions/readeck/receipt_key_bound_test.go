package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// A label carrying a very long run of leading tabs must not produce a receipt
// entry so large that reloading the receipt file rejects it and bricks init.
func TestHugeWhitespaceLabelReceiptReloadsAndReplays(t *testing.T) {
	f := newFakeReadeck(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store

	// 120,000 tabs escape to ~240 KiB in the argument JSON, so decode accepts
	// the call. Inside the receipt key the JSON text is escaped a second time
	// (~360 KiB), above the old 256 KiB per-entry cap while the whole file stays
	// below the 2 MiB receipt cap.
	args := saveArgs{URL: "https://articles.example.com/huge", Labels: []string{strings.Repeat("\t", 120000) + "x"}}
	raw, _ := json.Marshal(args)

	if _, err := a.doAction(t.Context(), "huge-label-1", "readeck_save_bookmark", raw); err != nil {
		t.Fatalf("save with huge label failed: %v", err)
	}

	// Reloading must accept the file; previously the oversized plaintext key
	// made decodeStrictObject reject the whole store.
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("receipt store failed to reload after huge label: %v", err)
	}
	if _, ok := reloaded.entries["huge-label-1"]; !ok {
		t.Fatal("receipt missing after reload")
	}
	if key := reloaded.entries["huge-label-1"].Key; !strings.HasPrefix(key, "sha256:") {
		t.Fatalf("persisted receipt key is not a bounded digest: %.40q", key)
	}

	// Same request replays the done receipt without a second external write.
	if _, err := a.doAction(t.Context(), "huge-label-1", "readeck_save_bookmark", raw); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	f.mu.Lock()
	creates := len(f.creates)
	f.mu.Unlock()
	if creates != 1 {
		t.Fatalf("creates = %d, want 1", creates)
	}
}

// Receipts written by older versions stored the plaintext name+JSON key. They
// must still load and match a retry with the same arguments, while the on-disk
// per-entry limit follows the receipt file cap rather than the argument cap.
func TestLegacyPlaintextReceiptKeyLoadsAndMatches(t *testing.T) {
	dir := t.TempDir()
	legacyArgs := saveArgs{URL: "https://articles.example.com/legacy", Labels: []string{strings.Repeat("\t", 150000) + "x"}}
	keyBytes, _ := json.Marshal(legacyArgs)
	legacyKey := "readeck_save_bookmark:" + string(keyBytes)

	receipts := map[string]writeReceipt{
		"legacy-1": {Key: legacyKey, Status: "done", StartedAt: time.Now().UTC(), Text: "old result"},
	}
	raw, err := json.Marshal(receipts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/write-receipts.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("legacy oversized receipt rejected on load: %v", err)
	}
	if got := store.entries["legacy-1"].Key; got != legacyKey {
		t.Fatalf("legacy key not preserved: len=%d", len(got))
	}

	calls := 0
	text, err := store.commitCtx(context.Background(), "legacy-1", legacyKey, func() (string, error) {
		calls++
		return "new", nil
	})
	if err != nil || text != "old result" || calls != 0 {
		t.Fatalf("legacy replay = (%q, %v), calls=%d", text, err, calls)
	}

	// A different key for the same id must not match the legacy receipt.
	if _, err := store.commitCtx(context.Background(), "legacy-1", legacyKey+"changed", func() (string, error) {
		t.Fatal("must not execute on key mismatch")
		return "", nil
	}); err == nil {
		t.Fatal("mismatched legacy key accepted")
	}
}
