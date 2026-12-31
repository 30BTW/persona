package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestR5_P0_1_BlankOrMismatchedChatMetaSkipped(t *testing.T) {
	cfg := curate.Config{
		BlockChats: []string{"Blocked Chat"},
	}
	baseProj := func(meta *history.KBMeta) *history.UnitProjection {
		return &history.UnitProjection{
			Item:       history.QueueItem{Chat: "synth-chat-1", Day: "2025-06-01", Fingerprint: "fp"},
			KBVerified: true,
			KBMeta:     meta,
			KBDay:      &history.KBDay{Messages: []history.KBMessage{{N: 1, Text: "09:00 Me: clean text"}}},
			Entries: []*entry.Entry{{
				ID: "e1", Facet: entry.World, Text: "Clean entry",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-chat-1", Day: "2025-06-01", N: 1, Who: entry.WhoSelf, Era: entry.EraHistory}},
			}},
		}
	}
	for _, tc := range []struct {
		name string
		meta *history.KBMeta
	}{
		{"empty_name", &history.KBMeta{ID: "synth-chat-1", Name: ""}},
		{"whitespace_name", &history.KBMeta{ID: "synth-chat-1", Name: "   \t  "}},
		{"wrong_chat_id", &history.KBMeta{ID: "other-chat-999", Name: "Safe Name"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept, skipped := filterReplayProjectionForPrivacyAndForget(context.Background(), nil, baseProj(tc.meta), cfg, true, nil)
			if kept != nil || skipped != 1 {
				t.Fatalf("%s: expected fail-closed skip (nil, 1), got kept=%v skipped=%d", tc.name, kept, skipped)
			}
		})
	}
}

func TestR5_P0_2_EventZeroOffsetRotationAndMiddleCorruption(t *testing.T) {
	// 1. Empty events.jsonl (legal 0-byte offset) torn tail repaired from 0.
	dirZero := t.TempDir()
	stZero, err := store.Open(dirZero)
	if err != nil {
		t.Fatal(err)
	}
	evPathZero := filepath.Join(dirZero, "events.jsonl")
	if err := os.WriteFile(evPathZero, []byte(`{"v":2,"at":"2026-12-01T00:00:00Z","run":"partial`), 0o600); err != nil {
		t.Fatal(err)
	}
	repaired, err := stZero.RepairEventTailFrom(0)
	if err != nil || !repaired {
		t.Fatalf("expected legal 0-byte repair to succeed, got repaired=%v err=%v", repaired, err)
	}
	afterZero, _ := os.ReadFile(evPathZero)
	if len(afterZero) != 0 {
		t.Fatalf("expected empty events.jsonl after repairing torn sole line, got %q", afterZero)
	}

	// 2. Cross-month rotation: journal records 2026-11 + huge offset, new active
	// file starts in 2026-12 -> effective offset resets to 0.
	dirRot, idsRot := buildReplayApplyFixture(t)
	applyRep, err := runHistoryReplayWithOptions(dirRot, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hsRot, _ := history.Open(dirRot)
	jpRot := filepath.Join(hsRot.UndoDir(), applyRep.JournalID)
	jRot, _ := history.ReadUndoJournal(jpRot)
	if err := history.MarkUndoJournalUndoing(hsRot, jpRot, jRot); err != nil {
		t.Fatal(err)
	}
	if err := history.RecordUndoEventsBaseOffset(hsRot, jpRot, jRot, 999999, "2026-11"); err != nil {
		t.Fatal(err)
	}
	evPathRot := filepath.Join(dirRot, "events.jsonl")
	if err := os.WriteFile(evPathRot, []byte(`{"v":2,"at":"2026-12-30T00:00:00Z","run":"history-replay-undo:partial`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dirRot, applyRep.JournalID, false); err != nil {
		t.Fatalf("cross-month rotated undo recovery failed: %v", err)
	}
	rawRot, _ := os.ReadFile(evPathRot)
	if !strings.Contains(string(rawRot), idsRot["new_obs"]) || strings.Contains(string(rawRot), "partial") {
		t.Fatalf("cross-month rotated events.jsonl not properly repaired/appended: %s", rawRot)
	}

	// 3. Middle corruption (corrupt line followed by valid JSON event) MUST
	// return an error and refuse truncation!
	dirMid := t.TempDir()
	stMid, err := store.Open(dirMid)
	if err != nil {
		t.Fatal(err)
	}
	midContent := `{"v":2,"at":"2026-12-01T00:00:00Z","run":"bad-middle` + "\n" +
		`{"v":2,"at":"2026-12-01T00:01:00Z","run":"ok-after","kind":"observe","entry":"e1","detail":"after"}` + "\n"
	evPathMid := filepath.Join(dirMid, "events.jsonl")
	if err := os.WriteFile(evPathMid, []byte(midContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := stMid.RepairEventTailFrom(0); err == nil || !strings.Contains(err.Error(), "middle corruption") {
		t.Fatalf("expected middle corruption refusal, got %v", err)
	}
	afterMid, _ := os.ReadFile(evPathMid)
	if string(afterMid) != midContent {
		t.Fatalf("middle corruption refusal mutated events.jsonl: %q", afterMid)
	}
}

func TestR5_P0_3_OrphanCleanupAbortsOnCorruptJournalMAC(t *testing.T) {
	dir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	storeID := history.ComputeStoreID(st.S.Installed, dir)
	jp := history.DefaultUndoJournalPath(hs, "replay", "macbad", now)
	j := &history.UndoJournal{
		OpID:                "op-macbad",
		Op:                  history.UndoOpReplay,
		StoreID:             storeID,
		CreatedAt:           now.Format(time.RFC3339Nano),
		AppliedIDs:          []string{"h3-m1"},
		ExpectedPostDigests: []history.EntryDigest{{ID: "h3-m1", Existed: false}},
	}
	if _, err := history.CreatePreparedUndoJournal(hs, jp, j, &history.UndoPayload{
		Snapshots: []history.EntrySnapshot{{ID: "h3-m1", Existed: false}},
	}); err != nil {
		t.Fatal(err)
	}
	sealedPath := filepath.Join(hs.UndoDir(), j.SealedFile)
	// Also seed a separate unreferenced .sealed file to prove NOTHING is deleted when MAC fails.
	extraSealed := filepath.Join(hs.UndoDir(), "extra-orphan.sealed")
	if err := os.WriteFile(extraSealed, []byte("keep-me-while-corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Tamper with sealed_file in journal JSON without re-signing MetadataMAC.
	rawJ, err := os.ReadFile(jp)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(rawJ), j.SealedFile, "tampered-ref.sealed", 1)
	if err := os.WriteFile(jp, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := history.CleanupOrphanSealedPayloads(hs); err == nil {
		t.Fatal("expected CleanupOrphanSealedPayloads to abort on corrupt journal MAC")
	}
	if _, err := runHistoryQueueClean(dir, historyQueueCleanOptions{Apply: true, Compact: true}); err != nil {
		t.Fatalf("queue clean failed: %v", err)
	}
	if err := hs.Watermarks().Save(map[string]history.ChatWatermark{"c1": {}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{All: true, Apply: true}); err != nil {
		t.Fatalf("watermark reset failed: %v", err)
	}
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false); err == nil {
		t.Fatal("expected undo to fail on corrupt journal MAC")
	}
	for _, p := range []string{sealedPath, extraSealed} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("corrupt-journal orphan cleanup wrongly deleted %s: %v", p, err)
		}
	}
}
