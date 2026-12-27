package localext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryPurgeErasesProfileCopiesAndRecoveryPayloads(t *testing.T) {
	root := t.TempDir()
	shared, private, unrelated := filepath.Join(root, "shared"), filepath.Join(root, "private"), filepath.Join(root, "unrelated")
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const name = "forgotten.md"
	for _, dir := range []string{shared, private, unrelated} {
		write(dir, name, "Removed memory")
		write(dir, memoryIndexName, "- [Forgotten](forgotten.md)\n- [Kept](keep.md)\n")
		write(dir, "keep.md", "Keep")
	}
	mergeRoot := filepath.Join(root, "merge")
	backup := filepath.Join(mergeRoot, "run", "before")
	write(backup, name, "Historical memory")
	write(backup, memoryIndexName, "- [Forgotten](forgotten.md)\n")
	receiptDir := filepath.Join(root, "dream")
	write(receiptDir, "old.json", `{"index":"[Forgotten](forgotten.md)"}`)
	op := memoryOp{Op: "delete", Name: name, PurgeID: "purge", PolicyEpoch: 2}
	out, err := PurgeMemoryFile(op, []string{shared, private}, mergeRoot, receiptDir)
	if err != nil || out.(map[string]any)["verified"] != true {
		t.Fatalf("purge receipt: %v %v", out, err)
	}
	for _, dir := range []string{shared, private, backup} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) || strings.Contains(read(dir, memoryIndexName), name) {
			t.Fatalf("retained payload in %v", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(receiptDir, "old.json")); !os.IsNotExist(err) {
		t.Fatalf("undo payload remains: %v", err)
	}
	if read(unrelated, name) != "Removed memory" || read(shared, "keep.md") != "Keep" {
		t.Fatal("unrelated memory was changed")
	}
	if _, err := PurgeMemoryFile(op, []string{shared, private}, mergeRoot, receiptDir); err != nil {
		t.Fatalf("idempotent purge: %v", err)
	}
}

func TestMemoryIndexMatchesExactLinkTarget(t *testing.T) {
	index := "- [Tea](tea.md) — goes with (coffee.md)\n- [Notes](./notes.md) — relative\n- [Old](<old.md> \"title\") — angle brackets"
	if line, ok := memoryIndexLineOf(index, "coffee.md"); ok {
		t.Errorf("coffee.md matched %q", line)
	}
	for name, want := range map[string]string{"tea.md": "- [Tea](tea.md) — goes with (coffee.md)", "notes.md": "- [Notes](./notes.md) — relative", "old.md": "- [Old](<old.md> \"title\") — angle brackets"} {
		if line, ok := memoryIndexLineOf(index, name); !ok || line != want {
			t.Errorf("%s: %q %v", name, line, ok)
		}
	}
}
