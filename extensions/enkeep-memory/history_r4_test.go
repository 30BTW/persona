package main

import (
	"encoding/json"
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

func TestR4_P0_08_QuotesV3PreparedCrashRecovery(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "quotes-v3.jsonl"), []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatalf("replay apply with quotes-v3: %v", err)
	}
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	jp := filepath.Join(hs.UndoDir(), applyRep.JournalID)
	j, err := history.ReadUndoJournal(jp)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate crash after state.json Save (with quotes externalized to QuoteRef)
	// before CommitUndoJournal transitions prepared -> committed.
	j.Phase = history.UndoPhasePrepared
	j.CommittedAt = ""
	j.PostDigests = nil
	if err := history.UpdateUndoJournal(hs, jp, j); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("quotes-v3 prepared crash recovery failed: %v", err)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.S.Entries[ids["new_obs"]] != nil {
		t.Fatal("prepared recovery with quotes-v3 did not remove newly added entry")
	}
}

func TestR4_P0_05_ConfigEmptyAndNullRejected(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"whitespace", "   \n\t  "},
		{"null", "null"},
		{"array", "[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "cfg.json")
			if err := os.WriteFile(cfg, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
				AsOf: "2026-12-15", ConfigPath: cfg, Apply: true,
			}); err == nil {
				t.Fatalf("expected error for %s config on -apply", tc.name)
			}
		})
	}
}

func TestR4_P0_31_AutoSelectCleanupPendingBeforeEarlierBatch(t *testing.T) {
	dir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["batch-a-entry"] = &entry.Entry{
		ID: "batch-a-entry", Facet: entry.World, Grain: entry.Action,
		Text: "Batch A entry", Status: entry.Candidate, Origin: entry.Behavior,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/a", Day: "2025-05-01", N: 1, Era: entry.EraHistory}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	storeID := history.ComputeStoreID(st.S.Installed, dir)
	tA := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tB := tA.Add(time.Hour)

	// Earlier batch A: still committed (must NOT be touched!).
	jpA := history.DefaultUndoJournalPath(hs, "replay", "batchA", tA)
	jA := &history.UndoJournal{
		OpID: "op-batch-a", Op: history.UndoOpReplay, StoreID: storeID,
		CreatedAt: tA.Format(time.RFC3339Nano), AppliedIDs: []string{"batch-a-entry"},
		ExpectedPostDigests: []history.EntryDigest{{ID: "batch-a-entry", Existed: false}},
	}
	if _, err := history.CreatePreparedUndoJournal(hs, jpA, jA, &history.UndoPayload{
		Snapshots: []history.EntrySnapshot{{ID: "batch-a-entry", Existed: false}},
	}); err != nil {
		t.Fatal(err)
	}
	_, digA, _ := history.ComputeEntryDigestWithEvidence(st.S.Entries["batch-a-entry"], st.S.Entries["batch-a-entry"].Evidence)
	if err := history.CommitUndoJournal(hs, jpA, jA, tA.Add(time.Minute), []history.EntryDigest{{ID: "batch-a-entry", Existed: true, Digest: digA}}, nil); err != nil {
		t.Fatal(err)
	}

	// Later batch B: consumed with CleanupPending=true and sealed file still present.
	jpB := history.DefaultUndoJournalPath(hs, "replay", "batchB", tB)
	jB := &history.UndoJournal{
		OpID: "op-batch-b", Op: history.UndoOpReplay, StoreID: storeID,
		CreatedAt: tB.Format(time.RFC3339Nano), AppliedIDs: []string{"batch-b-entry"},
		ExpectedPostDigests: []history.EntryDigest{{ID: "batch-b-entry", Existed: false}},
	}
	if _, err := history.CreatePreparedUndoJournal(hs, jpB, jB, &history.UndoPayload{
		Snapshots: []history.EntrySnapshot{{ID: "batch-b-entry", Existed: false}},
	}); err != nil {
		t.Fatal(err)
	}
	oldSealedB := jB.SealedFile
	jB.Phase = history.UndoPhaseConsumed
	jB.UndoneAt = tB.Add(time.Minute).Format(time.RFC3339Nano)
	jB.SealedFile = ""
	jB.CleanupPending = true
	jB.CleanupSealedFile = oldSealedB
	if err := history.UpdateUndoJournal(hs, jpB, jB); err != nil {
		t.Fatal(err)
	}

	// Default auto-select undo (empty journalRef) MUST finish B's cleanup and leave A untouched!
	rep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false)
	if err != nil {
		t.Fatalf("auto-select cleanup retry failed: %v", err)
	}
	if rep.OpID != "op-batch-b" || rep.Restored != 0 || rep.Deleted != 0 {
		t.Fatalf("expected auto-select to clean batch B without undoing batch A, got %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(hs.UndoDir(), oldSealedB)); !os.IsNotExist(err) {
		t.Fatalf("batch B sealed payload was not deleted")
	}
	stCheck, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stCheck.S.Entries["batch-a-entry"] == nil {
		t.Fatal("auto-select cleanup retry wrongly undid earlier batch A!")
	}
}

func TestR4_P0_27_EventTailRepairAndIdempotentBackfill(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	evPath := filepath.Join(dir, "events.jsonl")
	fi, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate crash mid-line during undo's own AppendEvents AFTER
	// MarkUndoJournalUndoing recorded EventsBaseOffset at the clean boundary.
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	jp := filepath.Join(hs.UndoDir(), applyRep.JournalID)
	j, err := history.ReadUndoJournal(jp)
	if err != nil {
		t.Fatal(err)
	}
	if err := history.MarkUndoJournalUndoing(hs, jp, j); err != nil {
		t.Fatal(err)
	}
	if err := history.RecordUndoEventsBaseOffset(hs, jp, j, fi.Size()); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"v":2,"at":"2026-12-15T00:00:00Z","run":"history-replay-undo:` + j.OpID); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// Retry undo: must repair torn tail from EventsBaseOffset before appending,
	// succeed, and produce valid JSONL that replays cleanly with zero duplicates.
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("undo after torn events tail failed: %v", err)
	}
	rawEvs, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawEvs)), "\n")
	var evs []entry.Event
	for i, line := range lines {
		var ev entry.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("events.jsonl line %d invalid after repair: %v (%s)", i+1, err, line)
		}
		evs = append(evs, ev)
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatalf("curate.ReplayEntries: %v", err)
	}
	if replayed[ids["new_obs"]] != nil {
		t.Fatalf("replayed events still contain undone entry %s", ids["new_obs"])
	}
}

func TestR4_P1_20_NilLineWhoNeverPromotedToSelf(t *testing.T) {
	raw := `{"summary":[],"observations":[{"facet":"world","type":"fact","text":"Nil attribution","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"hello","speaker":"Me"}]}]}`
	p, err := history.ProjectUnitWithOptions(
		history.QueueItem{Chat: "chat-nil-who", Day: "2025-06-01", Fingerprint: "fp-nw"},
		raw, "2026-12-01T00:00:00Z",
		history.ProjectOptions{
			LineWho:     nil,
			LineSpeaker: map[int]string{1: "Me"},
		},
	)
	if err != nil || len(p.Entries) != 1 || len(p.Entries[0].Evidence) != 1 {
		t.Fatalf("unexpected projection: %+v err=%v", p, err)
	}
	if p.Entries[0].Evidence[0].Who == entry.WhoSelf {
		t.Fatalf("nil LineWho promoted model speaker to WhoSelf: %+v", p.Entries[0].Evidence[0])
	}
}

func TestR4_P1_29_ParsedBodyQuoteRejectsTimestampPrefix(t *testing.T) {
	dir := t.TempDir()
	kbDir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Quote attempts to match "09:00 Alice" (timestamp+speaker prefix, NOT body).
	rawAnswer := `{"summary":[],"observations":[{"facet":"world","type":"fact","text":"Prefix spoof","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"09:00 Alice","speaker":"Alice"}]}]}`
	dayLines := []string{"09:00 Alice: actual message body here"}
	realFP := history.FingerprintDay("synth-prefix", "2025-04-10", dayLines, time.Time{}).Fingerprint
	item := history.QueueItem{Chat: "synth-prefix", Day: "2025-04-10", Fingerprint: realFP, Era: history.EraHistory}
	ak := history.ArchiveKeyFor(item.Chat, item.Day, item.Fingerprint)
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key:  history.QueueKey(item.Chat, item.Day, item.Fingerprint),
		Chat: item.Chat, Day: item.Day, Fingerprint: item.Fingerprint,
		Mode: "shadow", At: "2026-12-01T00:00:00Z", Month: "2025-04",
		ArchiveKey: ak, AnswerBytes: len(rawAnswer), Observations: 1,
	}); err != nil {
		t.Fatal(err)
	}
	arch, _ := hs.RawArchive()
	if err := arch.Append("2025-04", history.RawEntry{
		Key: ak, Chat: item.Chat, Day: item.Day,
		At: "2026-12-01T00:00:00Z", Step: "daily", Text: rawAnswer,
		LineWho:     map[int]string{1: "person:alice"},
		LineSpeaker: map[int]string{1: "Alice"},
	}); err != nil {
		t.Fatal(err)
	}
	chatDir := filepath.Join(kbDir, "chats", "synth-prefix", "messages")
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, "chats", "synth-prefix", "meta.json"), []byte(`{"id":"synth-prefix","name":"Prefix Chat","source":"synth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatDir, "2025-04-10.md"), []byte("- 09:00 Alice: actual message body here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	rep, err := runHistoryReplayWithOptions(dir, "2025-04", historyReplayOptions{
		AsOf: "2026-12-15", KBDir: kbDir, Apply: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Added != 0 || rep.Merged != 0 {
		t.Fatalf("quote matching timestamp/speaker prefix must be rejected, got %+v", rep)
	}
}
