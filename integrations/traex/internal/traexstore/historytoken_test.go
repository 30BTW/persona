package traexstore

import (
	"os"
	"path/filepath"
	"testing"
)

// P2-6: the history token is stable across pure appends but changes on
// same-path rewrite and truncation even when the item count is unchanged.
func TestRound2HistoryTokenRewrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	v1 := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question one\"}]}}\n"
	if err := os.WriteFile(path, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	t1 := HistoryToken(path)
	if t1 == "" {
		t.Fatal("empty token")
	}

	// A pure append keeps the generation token.
	appendLine := "{\"timestamp\":\"2026-12-19T10:00:02Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"b\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}}\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appendLine); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t2 := HistoryToken(path)
	if t2 != t1 {
		t.Fatalf("append changed token %q -> %q (must stay generation-stable)", t1, t2)
	}

	// A same-path rewrite with the same number of records that GROWS the file
	// and keeps the first line identical must still change the token: the
	// mutated prefix contains replaced item content/ids (P2-6).
	oldSize := int64(len(v1) + len(appendLine))
	grown := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question REWRITTEN WITH MORE CONTEXT THAT MAKES THE FILE LONGER\"}]}}\n" +
		appendLine
	if int64(len(grown)) <= oldSize {
		t.Fatalf("test setup: grown rewrite len %d must exceed previous %d", len(grown), oldSize)
	}
	if err := os.WriteFile(path, []byte(grown), 0o644); err != nil {
		t.Fatal(err)
	}
	t2g := HistoryToken(path)
	if t2g == t2 {
		t.Fatal("growing same-path rewrite with changed prefix did not change the history token")
	}

	// A further pure append after the rewrite stays stable at the new generation.
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appendLine); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t2g2 := HistoryToken(path)
	if t2g2 != t2g {
		t.Fatalf("append after rewrite changed token %q -> %q", t2g, t2g2)
	}

	// A same-path rewrite that keeps the same item count changes the token.
	rewritten := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question REWRITTEN\"}]}}\n"
	if err := os.WriteFile(path, []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}
	t3 := HistoryToken(path)
	if t3 == t2g2 {
		t.Fatal("same-path rewrite did not change the history token")
	}

	// Shortening the file changes the token too.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	t4 := HistoryToken(path)
	if t4 == t3 {
		t.Fatal("truncation did not change the history token")
	}
}
