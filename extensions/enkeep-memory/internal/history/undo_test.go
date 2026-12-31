package history

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestUndoJournalLifecycleSealedAndStateMachine(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := LatestPendingUndoJournal(hs, UndoOpReplay); !errors.Is(err, ErrUndoJournalNotFound) {
		t.Fatalf("empty undo dir error = %v, want ErrUndoJournalNotFound", err)
	}

	const secretBody = "SYNTH_SEALED_SECRET_BODY_43170"
	storeID := ComputeStoreID("2026-12-01T00:00:00Z", dir)
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	p1 := DefaultUndoJournalPath(hs, "replay", "2025-06", t1)
	p2 := DefaultUndoJournalPath(hs, "replay", "2025-07", t2)
	pOther := DefaultUndoJournalPath(hs, "audit-withdraw", "era-history", t2)

	j1 := &UndoJournal{
		OpID: "op-1", Op: UndoOpReplay, StoreID: storeID, Month: "2025-06",
		CreatedAt: t1.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-1"},
	}
	pl1 := &UndoPayload{
		Snapshots: []EntrySnapshot{{ID: "h3-1", Existed: false}},
	}
	if _, err := CreatePreparedUndoJournal(hs, p1, j1, pl1); err != nil {
		t.Fatalf("CreatePreparedUndoJournal p1: %v", err)
	}
	// Duplicate create must fail (O_CREATE|O_EXCL).
	if _, err := CreatePreparedUndoJournal(hs, p1, j1, pl1); err == nil {
		t.Fatal("expected error overwriting existing undo journal")
	}

	j2 := &UndoJournal{
		OpID: "op-2", Op: UndoOpReplay, StoreID: storeID, Month: "2025-07",
		CreatedAt: t2.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-2"},
	}
	pl2 := &UndoPayload{
		Snapshots: []EntrySnapshot{{
			ID: "h3-2", Existed: true,
			Entry: &entry.Entry{ID: "h3-2", Facet: entry.World, Text: secretBody, Status: entry.Candidate},
		}},
	}
	if _, err := CreatePreparedUndoJournal(hs, p2, j2, pl2); err != nil {
		t.Fatalf("CreatePreparedUndoJournal p2: %v", err)
	}
	// Metadata JSON must NEVER contain plaintext entry body.
	metaBytes, err := os.ReadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(metaBytes), secretBody) {
		t.Fatalf("undo journal metadata leaked plaintext entry body: %s", metaBytes)
	}
	// Sealed file must also NOT contain plaintext entry body (AES-256-GCM).
	sealedPath := filepath.Join(hs.UndoDir(), j2.SealedFile)
	sealedBytes, err := os.ReadFile(sealedPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealedBytes), secretBody) {
		t.Fatal("sealed payload leaked plaintext entry body")
	}

	jOther := &UndoJournal{
		OpID: "op-other", Op: UndoOpWithdraw, StoreID: storeID,
		CreatedAt: t2.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-3"},
	}
	plOther := &UndoPayload{
		Snapshots: []EntrySnapshot{{ID: "h3-3", Existed: true, Entry: &entry.Entry{ID: "h3-3", Facet: entry.World}}},
	}
	if _, err := CreatePreparedUndoJournal(hs, pOther, jOther, plOther); err != nil {
		t.Fatalf("CreatePreparedUndoJournal pOther: %v", err)
	}
	// P1-21: Existed=true with nil Entry must be rejected.
	pBad := DefaultUndoJournalPath(hs, "replay", "bad-nil", t2)
	if _, err := CreatePreparedUndoJournal(hs, pBad, &UndoJournal{
		OpID: "op-bad", Op: UndoOpReplay, StoreID: storeID, CreatedAt: t2.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-nil"},
	}, &UndoPayload{
		Snapshots: []EntrySnapshot{{ID: "h3-nil", Existed: true, Entry: nil}},
	}); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt for existed=true with nil entry, got %v", err)
	}

	// Commit j2 and verify phase progression.
	dig2 := ComputeBytesDigest([]byte("post-entry-2"))
	if err := CommitUndoJournal(hs, p2, j2, t2.Add(time.Second), []EntryDigest{{ID: "h3-2", Existed: true, Digest: dig2}}, nil); err != nil {
		t.Fatalf("CommitUndoJournal: %v", err)
	}
	gotPath, gotJ, err := LatestPendingUndoJournal(hs, UndoOpReplay)
	if err != nil {
		t.Fatalf("LatestPendingUndoJournal: %v", err)
	}
	if gotPath != p2 || gotJ.Month != "2025-07" || gotJ.Phase != UndoPhaseCommitted {
		t.Fatalf("latest replay journal = (%s, %s, %s)", gotPath, gotJ.Month, gotJ.Phase)
	}
	// Decrypt payload succeeds and matches.
	gotPayload, err := ReadUndoPayload(hs, gotJ)
	if err != nil || len(gotPayload.Snapshots) != 1 || gotPayload.Snapshots[0].Entry.Text != secretBody {
		t.Fatalf("ReadUndoPayload failed: %v", err)
	}

	// Mark undoing -> consume deletes sealed file and leaves content-free marker.
	if err := MarkUndoJournalUndoing(hs, p2, gotJ); err != nil {
		t.Fatal(err)
	}
	if err := ConsumeUndoJournal(hs, p2, gotJ, t2.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sealedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected sealed file removed after consume, stat err=%v", err)
	}
	consumedMeta, err := ReadUndoJournal(p2)
	if err != nil || consumedMeta.Phase != UndoPhaseConsumed || consumedMeta.SealedFile != "" {
		t.Fatalf("unexpected consumed metadata: %+v err=%v", consumedMeta, err)
	}

	// After consuming j2, latest pending falls back to j1.
	gotPath2, gotJ2, err := LatestPendingUndoJournal(hs, UndoOpReplay)
	if err != nil || gotPath2 != p1 || gotJ2.Month != "2025-06" {
		t.Fatalf("second latest replay journal = (%s, %+v) err=%v", gotPath2, gotJ2, err)
	}
}

func TestUndoJournalPathSafetyAndCorruptionFailClosed(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"../state.json",
		"../../outside.json",
		filepath.Join(dir, "state.json"),
		"nested/journal.json",
		"journal.txt",
		"foo..bar.json",
	} {
		if _, err := ResolveUndoJournalPath(hs, bad); !errors.Is(err, ErrUndoJournalPathUnsafe) {
			t.Fatalf("ResolveUndoJournalPath(%q) = %v, want ErrUndoJournalPathUnsafe", bad, err)
		}
	}

	// Read-only resolution must NOT create history/undo/ when missing (P1-15).
	emptyDir := t.TempDir()
	hsRO := OpenReadOnly(emptyDir)
	if _, err := ResolveUndoJournalPathReadOnly(hsRO, "nonexistent.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist on missing undo dir, got %v", err)
	}
	if _, err := os.Stat(hsRO.UndoDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ResolveUndoJournalPathReadOnly created undo directory: %v", err)
	}

	// A corrupt journal in undo/ must cause LatestPendingUndoJournal to fail closed
	// rather than silently falling back to an older journal.
	storeID := ComputeStoreID("2026-12-01T00:00:00Z", dir)
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p1 := DefaultUndoJournalPath(hs, "replay", "2025-06", t1)
	if _, err := CreatePreparedUndoJournal(hs, p1, &UndoJournal{
		OpID: "op-good", Op: UndoOpReplay, StoreID: storeID, CreatedAt: t1.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-1"},
	}, &UndoPayload{Snapshots: []EntrySnapshot{{ID: "h3-1", Existed: false}}}); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(hs.UndoDir(), "replay-20261202-corrupt.json")
	if err := os.WriteFile(corruptPath, []byte(`{"version":2,"broken":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LatestPendingUndoJournal(hs, UndoOpReplay); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt on corrupt journal, got %v", err)
	}
	_ = os.Remove(corruptPath)

	// Time comparison uses parsed time.Time (not string comparison).
	tEarly := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tLater := time.Date(2026, 12, 1, 12, 0, 0, 100, time.FixedZone("UTC+2", 2*3600))
	// In UTC: tEarly is 12:00:00Z, tLater is 10:00:00.0000001Z (actually earlier!).
	pEarly := DefaultUndoJournalPath(hs, "replay", "a", tEarly)
	pLater := DefaultUndoJournalPath(hs, "replay", "b", tLater)
	if _, err := CreatePreparedUndoJournal(hs, pEarly, &UndoJournal{
		OpID: "op-real-latest", Op: UndoOpReplay, StoreID: storeID, CreatedAt: tEarly.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-e"},
	}, &UndoPayload{Snapshots: []EntrySnapshot{{ID: "h3-e", Existed: false}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePreparedUndoJournal(hs, pLater, &UndoJournal{
		OpID: "op-tz-trick", Op: UndoOpReplay, StoreID: storeID, CreatedAt: tLater.Format(time.RFC3339Nano), AppliedIDs: []string{"h3-l"},
	}, &UndoPayload{Snapshots: []EntrySnapshot{{ID: "h3-l", Existed: false}}}); err != nil {
		t.Fatal(err)
	}
	_, latest, err := LatestPendingUndoJournal(hs, UndoOpReplay)
	if err != nil || latest.OpID != "op-real-latest" {
		t.Fatalf("time.Time comparison picked wrong journal: %+v err=%v", latest, err)
	}

	// P1-07: missing sidecar_digests on committed journal with SidecarSnapshots must fail closed.
	pSC := DefaultUndoJournalPath(hs, "audit-withdraw", "sc", tEarly.Add(time.Minute))
	jSC := &UndoJournal{
		OpID: "op-sc", Op: UndoOpWithdraw, StoreID: storeID, CreatedAt: tEarly.Add(time.Minute).Format(time.RFC3339Nano), AppliedIDs: []string{"h3-sc"},
	}
	plSC := &UndoPayload{
		Snapshots:        []EntrySnapshot{{ID: "h3-sc", Existed: false}},
		SidecarSnapshots: []SidecarSnapshot{{File: "periodic-evidence.jsonl", Existed: true, Content: []byte("{}\n")}},
	}
	if _, err := CreatePreparedUndoJournal(hs, pSC, jSC, plSC); err != nil {
		t.Fatal(err)
	}
	// Commit with empty sidecar_digests -> ReadUndoPayload must reject 1:1 mismatch!
	if err := CommitUndoJournal(hs, pSC, jSC, tEarly.Add(2*time.Minute), []EntryDigest{{ID: "h3-sc", Existed: false}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadUndoPayload(hs, jSC); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt when sidecar_digests missing, got %v", err)
	}
	// Tampering with AppliedIDs must fail AES-GCM AAD / metadata MAC verification.
	jTampered := *jSC
	jTampered.AppliedIDs = []string{"h3-other"}
	if _, err := ReadUndoPayload(hs, &jTampered); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt on metadata AAD tamper, got %v", err)
	}
	// Phase downgrade (committed -> prepared stripping post_digests) must fail metadata MAC!
	jDowngrade := *jSC
	jDowngrade.Phase = UndoPhasePrepared
	jDowngrade.PostDigests = nil
	if _, err := ReadUndoPayload(hs, &jDowngrade); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt on phase downgrade tamper, got %v", err)
	}

	// P1-07: tampering with CreatedAt on a pending journal without updating MAC
	// must fail LatestPendingUndoJournal BEFORE sorting/filtering!
	dirTamper := t.TempDir()
	hsTamper, err := Open(dirTamper)
	if err != nil {
		t.Fatal(err)
	}
	tOld := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	pOld := DefaultUndoJournalPath(hsTamper, "replay", "old", tOld)
	pNew := DefaultUndoJournalPath(hsTamper, "replay", "new", tNew)
	if _, err := CreatePreparedUndoJournal(hsTamper, pOld, &UndoJournal{
		OpID: "op-old", Op: UndoOpReplay, StoreID: storeID, CreatedAt: tOld.Format(time.RFC3339Nano),
		AppliedIDs: []string{"h3-old"}, ExpectedPostDigests: []EntryDigest{{ID: "h3-old", Existed: false}},
	}, &UndoPayload{Snapshots: []EntrySnapshot{{ID: "h3-old", Existed: false}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePreparedUndoJournal(hsTamper, pNew, &UndoJournal{
		OpID: "op-new", Op: UndoOpReplay, StoreID: storeID, CreatedAt: tNew.Format(time.RFC3339Nano),
		AppliedIDs: []string{"h3-new"}, ExpectedPostDigests: []EntryDigest{{ID: "h3-new", Existed: false}},
	}, &UndoPayload{Snapshots: []EntrySnapshot{{ID: "h3-new", Existed: false}}}); err != nil {
		t.Fatal(err)
	}
	rawNew, err := os.ReadFile(pNew)
	if err != nil {
		t.Fatal(err)
	}
	// Backdate CreatedAt on disk without updating MetadataMAC.
	tamperedRaw := strings.Replace(string(rawNew), tNew.Format(time.RFC3339Nano), "2020-01-01T00:00:00Z", 1)
	if err := os.WriteFile(pNew, []byte(tamperedRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LatestPendingUndoJournal(hsTamper, UndoOpReplay); !errors.Is(err, ErrUndoJournalCorrupt) {
		t.Fatalf("expected ErrUndoJournalCorrupt when newer journal CreatedAt was tampered, got %v", err)
	}
}

func TestTypedQueueCleanDryRunApplyAndCompact(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	items := []QueueItem{
		{Chat: "chat-a", Day: "2025-05-01", Fingerprint: "fp-1", Era: EraHistory, Batch: "b1"},
		{Chat: "chat-a", Day: "2025-06-15", Fingerprint: "fp-2", Era: EraHistory, Batch: "b1"},
		{Chat: "chat-b", Day: "2025-05-10", Fingerprint: "fp-3", Era: EraCurrent, Batch: "b1"},
		{Chat: "chat-c", Day: "2025-07-01", Fingerprint: "fp-4", Era: EraHistory, Batch: "b1"},
	}
	for _, it := range items {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Ack(items[3]); err != nil {
		t.Fatal(err)
	}

	dryRep, err := q.Clean(CleanQueueOptions{
		Apply: false, Compact: true, Reason: "operator_clean",
		Match: func(it QueueItem) bool { return it.Day < "2025-06-01" },
	})
	if err != nil {
		t.Fatalf("dry clean: %v", err)
	}
	if dryRep.PendingBefore != 3 || dryRep.SkippedCount != 2 || dryRep.PendingAfter != 1 || dryRep.LinesBefore != 5 || dryRep.CompactedLines != 6 {
		t.Fatalf("unexpected dry report: %+v", dryRep)
	}
	pendingAfterDry, err := q.Pending()
	if err != nil || len(pendingAfterDry) != 3 {
		t.Fatalf("dry clean mutated pending: got %d, err=%v", len(pendingAfterDry), err)
	}

	applyRep, err := q.Clean(CleanQueueOptions{
		Apply: true, Compact: true, Reason: "operator_clean",
		Match: func(it QueueItem) bool { return it.Day < "2025-06-01" },
	})
	if err != nil {
		t.Fatalf("apply clean: %v", err)
	}
	if applyRep.PendingBefore != 3 || applyRep.SkippedCount != 2 || applyRep.PendingAfter != 1 || applyRep.CompactedLines != 6 {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}
	pendingAfterApply, err := q.Pending()
	if err != nil || len(pendingAfterApply) != 1 || pendingAfterApply[0].Fingerprint != "fp-2" {
		t.Fatalf("unexpected remaining pending: %+v err=%v", pendingAfterApply, err)
	}
	counts, err := q.EventCounts()
	if err != nil || counts.Pending != 1 || counts.EnqueuedEvents != 1 || counts.AckedEvents != 0 || counts.SkippedEvents != 0 {
		t.Fatalf("unexpected compacted counts: %+v err=%v", counts, err)
	}
}

func TestTypedQueueCleanNewlineRepairAndIncompleteReject(t *testing.T) {
	dir := t.TempDir()
	hs, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	qPath := hs.TypedQueue().Queue().Log().Path()
	// Write a valid JSON record WITHOUT trailing newline.
	line := `{"chat":"chat-nl","day":"2025-05-01","fingerprint":"fp-nl","era":"history","kind":"enqueued"}`
	if err := os.WriteFile(qPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hs.TypedQueue().Clean(CleanQueueOptions{
		Apply: true, Reason: "operator_clean",
		Match: func(it QueueItem) bool { return it.Chat == "chat-nl" },
	}); err != nil {
		t.Fatalf("Clean on missing-newline tail failed: %v", err)
	}
	raw, err := os.ReadFile(qPath)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 2 {
		t.Fatalf("expected 2 separate JSONL lines after missing-newline append, got %d: %s", len(lines), raw)
	}

	// Incomplete record missing chat/day must refuse rewrite.
	if err := os.WriteFile(qPath, []byte(`{"chat":"","day":"2025-05-01","fingerprint":"fp-x","era":"history","kind":"enqueued"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hs.TypedQueue().Clean(CleanQueueOptions{Apply: true, Compact: true}); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("expected incomplete record refusal, got %v", err)
	}
}
