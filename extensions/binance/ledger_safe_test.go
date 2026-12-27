package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLedgerReadRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ledger.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := openNamedLedger(dir, "ledger.json"); err == nil {
		t.Fatal("symlinked ledger was followed")
	}
}

func TestLedgerReadRejectsOversize(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.json")
	blob := `{"pad":"` + strings.Repeat("a", 9<<20) + `"}`
	if err := os.WriteFile(big, []byte(blob), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openNamedLedger(dir, "big.json"); err == nil {
		t.Fatal("oversize ledger was accepted")
	}
}

func TestLedgerStrictDecodeRejectsDuplicateKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), []byte(`{"day":"a","day":"b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openNamedLedger(dir, "ledger.json"); err == nil {
		t.Fatal("duplicate ledger key accepted")
	}
}

// TestLedgerMapKeysAreCaseSensitive ensures request-id style map keys that
// differ only in case survive a save/reload cycle. Struct fields stay exact;
// only map keys are treated as case sensitive.
func TestLedgerMapKeysAreCaseSensitive(t *testing.T) {
	dir := t.TempDir()
	st := emptyState()
	st.Results["reqA"] = writeResult{Text: "upper"}
	st.Results["reqa"] = writeResult{Text: "lower"}
	st.Notified["keyA"] = "x"
	st.Notified["keya"] = "y"
	st.Snap["2026-01-01"] = 1
	st.Snap["2026-01-02"] = 2
	l := &ledger{path: filepath.Join(dir, "ledger.json"), st: st}
	if err := l.save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	opened, err := openNamedLedger(dir, "ledger.json")
	if err != nil {
		t.Fatalf("case-sensitive map keys broke ledger reload: %v", err)
	}
	if len(opened.st.Results) != 2 || len(opened.st.Notified) != 2 || len(opened.st.Snap) != 2 {
		t.Fatalf("map entries lost: results=%d notified=%d snapshots=%d",
			len(opened.st.Results), len(opened.st.Notified), len(opened.st.Snap))
	}
	if opened.st.Results["reqA"].Text != "upper" || opened.st.Results["reqa"].Text != "lower" {
		t.Fatalf("request ids collapsed: %+v", opened.st.Results)
	}
}

func TestLedgerSaveRechecksDirectory(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	l := &ledger{path: filepath.Join(link, "ledger.json"), st: emptyState()}
	if err := l.save(); err == nil {
		t.Fatal("save accepted a symlinked data directory")
	}
}

func TestLedgerSaveRejectsOversize(t *testing.T) {
	dir := t.TempDir()
	st := emptyState()
	st.Results["big"] = writeResult{Text: strings.Repeat("x", maxLedgerBytes+10)}
	l := &ledger{path: filepath.Join(dir, "ledger.json"), st: st}
	if err := l.save(); err == nil {
		t.Fatal("oversize ledger save accepted")
	}
}

func TestLedgerWriteFnFailureRollsBackMemory(t *testing.T) {
	dir := t.TempDir()
	l := &ledger{path: filepath.Join(dir, "ledger.json"), st: emptyState()}
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	persistErr := errors.New("injected disk failure")
	l.writeFn = func(string, []byte) error { return persistErr }
	err := l.update(func(s *ledgerState) error {
		s.Orders = 99
		return nil
	})
	if !errors.Is(err, persistErr) {
		t.Fatalf("want injected error, got %v", err)
	}
	if l.st.Orders != 0 {
		t.Fatalf("memory not rolled back after persist failure: %+v", l.st)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
