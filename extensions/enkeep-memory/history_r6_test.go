package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestR6_SameMonthSizeRotationPreservesUnrelatedEventOnUndo(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	evPath := filepath.Join(dir, "events.jsonl")
	// Seed a small pre-apply active log in the same month (2026-12).
	preLine := `{"v":2,"at":"2026-12-01T00:00:00Z","run":"pre","kind":"observe","entry":"p1","detail":"small"}` + "\n"
	if err := os.WriteFile(evPath, []byte(preLine), 0o600); err != nil {
		t.Fatal(err)
	}
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate same-month size rotation: replace events.jsonl with a new
	// active log containing ONE unrelated complete event strictly longer than
	// the Apply-time offset (same month 2026-12!).
	unrelatedLine := `{"v":2,"at":"2026-12-16T00:00:00Z","run":"unrelated-daily","kind":"observe","entry":"keep-unrelated","detail":"this is a long unrelated complete event line that must survive same-month size rotation intact without truncation"}` + "\n"
	if err := os.WriteFile(evPath, []byte(unrelatedLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// Normal undo must capture a fresh Undo boundary, preserve unrelatedLine
	// byte-for-byte, append undo events cleanly, and replay without error.
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("undo after same-month size rotation failed: %v", err)
	}
	afterRaw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(afterRaw), unrelatedLine) {
		t.Fatalf("unrelated event line was corrupted/truncated!\nwant prefix: %q\ngot: %q", unrelatedLine, string(afterRaw))
	}
	lines := strings.Split(strings.TrimSpace(string(afterRaw)), "\n")
	var evs []entry.Event
	seenUndo := make(map[string]int)
	for i, line := range lines {
		var ev entry.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("events.jsonl line %d invalid: %v (%s)", i+1, err, line)
		}
		if strings.HasPrefix(ev.Run, "history-replay-undo:") {
			seenUndo[ev.Entry]++
		}
		evs = append(evs, ev)
	}
	if seenUndo[ids["new_obs"]] != 1 {
		t.Fatalf("expected exactly 1 undo event for %s, got %d", ids["new_obs"], seenUndo[ids["new_obs"]])
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatalf("curate.ReplayEntries failed after same-month size rotation undo: %v", err)
	}
	if replayed[ids["new_obs"]] != nil {
		t.Fatalf("replayed entries still contain undone entry %s", ids["new_obs"])
	}
}

func TestR6_RepairEventTailRefusesNonBoundaryAndDigestMismatch(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	line1 := `{"v":2,"at":"2026-12-01T00:00:00Z","run":"r1","kind":"observe","entry":"e1","detail":"first"}` + "\n"
	line2 := `{"v":2,"at":"2026-12-01T00:01:00Z","run":"r2","kind":"observe","entry":"e2","detail":"second"}` + "\n"
	orig := line1 + line2
	evPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(evPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Non-newline boundary offset MUST be rejected without mutating file.
	if _, err := st.RepairEventTailFrom(10); err == nil || !strings.Contains(err.Error(), "newline boundary") {
		t.Fatalf("expected newline boundary refusal, got %v", err)
	}
	got, _ := os.ReadFile(evPath)
	if string(got) != orig {
		t.Fatalf("non-boundary call mutated events.jsonl: %q", got)
	}

	// 2. Valid newline boundary with mismatched digest MUST be rejected without mutating file.
	if _, err := st.RepairEventTailFrom(int64(len(line1)), strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "boundary digest mismatch") {
		t.Fatalf("expected boundary digest mismatch refusal, got %v", err)
	}
	got, _ = os.ReadFile(evPath)
	if string(got) != orig {
		t.Fatalf("digest mismatch call mutated events.jsonl: %q", got)
	}
}

func TestR7_SameMonthSizeRotationPreservesValidEOFEventWithoutNewline(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	evPath := filepath.Join(dir, "events.jsonl")
	preLine := `{"v":2,"at":"2026-12-01T00:00:00Z","run":"pre","kind":"observe","entry":"p1","detail":"small"}` + "\n"
	if err := os.WriteFile(evPath, []byte(preLine), 0o600); err != nil {
		t.Fatal(err)
	}
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Same-month rotated active log ending with a VALID complete JSON event
	// that lacks a trailing newline '\n'.
	unrelatedNoNL := `{"v":2,"at":"2026-12-16T00:00:00Z","run":"unrelated-daily","kind":"observe","entry":"keep-eof-no-nl","detail":"valid complete event missing trailing newline must be preserved with newline added"}`
	if err := os.WriteFile(evPath, []byte(unrelatedNoNL), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("undo with valid no-NL EOF event failed: %v", err)
	}
	afterRaw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(afterRaw), unrelatedNoNL+"\n") {
		t.Fatalf("valid EOF event without newline was truncated or not separated by newline!\ngot: %q", string(afterRaw))
	}
	lines := strings.Split(strings.TrimSpace(string(afterRaw)), "\n")
	var evs []entry.Event
	seenUndo := make(map[string]int)
	for i, line := range lines {
		var ev entry.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("events.jsonl line %d invalid: %v (%s)", i+1, err, line)
		}
		if strings.HasPrefix(ev.Run, "history-replay-undo:") {
			seenUndo[ev.Entry]++
		}
		evs = append(evs, ev)
	}
	if seenUndo[ids["new_obs"]] != 1 {
		t.Fatalf("expected exactly 1 undo event for %s, got %d", ids["new_obs"], seenUndo[ids["new_obs"]])
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatalf("curate.ReplayEntries failed: %v", err)
	}
	if replayed[ids["new_obs"]] != nil {
		t.Fatalf("replayed entries still contain undone entry %s", ids["new_obs"])
	}
}
