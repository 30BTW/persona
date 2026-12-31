package main

import (
	"encoding/json"
	"errors"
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

func TestR3_P0_08_PreparedCrashRecoveryAndDriftReject(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatalf("replay apply: %v", err)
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
	// Simulate crash right after state.json save, before CommitUndoJournal:
	// journal stays in "prepared" with ExpectedPostDigests and empty PostDigests.
	j.Phase = history.UndoPhasePrepared
	j.CommittedAt = ""
	j.PostDigests = nil
	if err := history.UpdateUndoJournal(hs, jp, j); err != nil {
		t.Fatalf("rewind journal to prepared: %v", err)
	}

	// Retry undo: must pass ValidateUndoJournal and restore pre-state cleanly.
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("prepared crash recovery failed: %v", err)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.S.Entries[ids["new_obs"]] != nil {
		t.Fatal("prepared crash recovery did not delete newly added entry")
	}

	// Negative case: unknown drift while in prepared phase must refuse recovery.
	dir2, ids2 := buildReplayApplyFixture(t)
	applyRep2, err := runHistoryReplayWithOptions(dir2, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hs2, _ := history.Open(dir2)
	jp2 := filepath.Join(hs2.UndoDir(), applyRep2.JournalID)
	j2, _ := history.ReadUndoJournal(jp2)
	j2.Phase = history.UndoPhasePrepared
	j2.CommittedAt = ""
	j2.PostDigests = nil
	if err := history.UpdateUndoJournal(hs2, jp2, j2); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(dir2)
	if err != nil {
		t.Fatal(err)
	}
	st2.S.Entries[ids2["new_obs"]].Text = "Concurrent unknown edit"
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir2, applyRep2.JournalID, false); err == nil || !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("expected drift refusal on prepared recovery, got %v", err)
	}
}

func TestR3_P0_02_PartialForgottenSourceRejectedOnUndo(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Mixed entry: history source A (will be withdrawn) + daily source B (stays).
	st.S.Entries["h3-partial-forget"] = &entry.Entry{
		ID: "h3-partial-forget", Facet: entry.World, Grain: entry.Action,
		Text: "Mixed source entry", Status: entry.Stable, Origin: entry.Behavior, Count: 1,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/srcA-1", Day: "2025-05-01", N: 1, Speaker: "Alice", Who: "person:alice", Role: "other", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/srcB-2", Day: "2026-12-01", N: 2, Speaker: "Me", Who: entry.WhoSelf, Role: "user"},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryAudit(dir, historyAuditOptions{Withdraw: true, Apply: true}); err != nil {
		t.Fatalf("audit withdraw: %v", err)
	}
	// Now forget source "srcA" (leaving srcB untouched so post-digest still matches).
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st2.S.ForgottenSources = map[string]uint64{"srcA": 1}
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, "", false); err == nil || !strings.Contains(err.Error(), "forgotten") {
		t.Fatalf("expected forgotten source refusal on partial snapshot undo, got %v", err)
	}
}

func TestR3_P0_05_ExplicitPrivacyPolicyAndDriftReverify(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	// 1. -apply without any effective config must fail closed.
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{AsOf: "2026-12-15", Apply: true}); err == nil || !strings.Contains(err.Error(), "effective privacy policy") {
		t.Fatalf("expected missing privacy policy refusal on -apply, got %v", err)
	}
	// 2. Unreadable / malformed -config must fail closed.
	badCfg := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badCfg, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{AsOf: "2026-12-15", ConfigPath: badCfg, Apply: true}); err == nil {
		t.Fatal("expected error for malformed -config")
	}
	// 3. Policy changed (private_keywords added) without KB verification must skip unit.
	privCfg := filepath.Join(t.TempDir(), "priv.json")
	if err := os.WriteFile(privCfg, []byte(`{"private_keywords":["secret"],"history_lane":{"enabled":true,"mode":"pilot","pilot_months":["2025-06"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{AsOf: "2026-12-15", ConfigPath: privCfg, Apply: false})
	if err != nil {
		t.Fatalf("replay with changed privacy policy: %v", err)
	}
	if rep.Added != 0 || rep.Merged != 0 || rep.SkippedPrivacy == 0 {
		t.Fatalf("expected changed privacy policy without KB to skip unit, got %+v", rep)
	}
	// 4. block_chats configured without KB verification must fail closed (cannot prove current name from InputMeta).
	blockCfg := filepath.Join(t.TempDir(), "block.json")
	if err := os.WriteFile(blockCfg, []byte(`{"block_chats":["Renamed Blocked"],"history_lane":{"enabled":true,"mode":"pilot","pilot_months":["2025-06"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repBlock, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{AsOf: "2026-12-15", ConfigPath: blockCfg, Apply: false})
	if err != nil {
		t.Fatalf("replay with block_chats: %v", err)
	}
	if repBlock.Added != 0 || repBlock.Merged != 0 || repBlock.SkippedPrivacy == 0 {
		t.Fatalf("expected block_chats without KB to fail closed, got %+v", repBlock)
	}
}

func TestR3_P1_01_CustomJournalFilenameNotEchoed(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	customName := "my-secret-custom-journal-tag.json"
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true, UndoJournal: customName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(applyRep.JournalID, "my-secret-custom-journal-tag") {
		t.Fatalf("apply report echoed custom journal name: %+v", applyRep)
	}
	hs, _ := history.Open(dir)
	sealedByCustom := filepath.Join(hs.UndoDir(), "my-secret-custom-journal-tag.sealed")
	if _, err := os.Stat(sealedByCustom); !os.IsNotExist(err) {
		t.Fatalf("sealed payload filename must not derive from custom journal name: %s", sealedByCustom)
	}
	// Auto-select undo (no -journal flag) must NOT echo custom journal filename!
	undoRep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(undoRep.JournalID, "my-secret-custom-journal-tag") {
		t.Fatalf("auto-selected undo echoed custom journal name: %+v", undoRep)
	}
}

func TestR3_P1_03_ReplayMergePeriodicDiffPersistedForRecovery(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed a periodic evidence record citing the merged entry's newly added history ref.
	mergeID := ids["merge"]
	peRec := curate.PeriodicEvidenceRecord{
		ID: "pe-replay-merge", TargetID: mergeID, TargetKind: "entry",
		SourceTier: "periodic", Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06",
		Provenance: []curate.PeriodicCitation{{EntryID: mergeID, Ref: "chats/synth-replay-chat", Day: "2025-06-15", Era: entry.EraHistory}},
	}
	b, _ := json.Marshal(peRec)
	pePath := filepath.Join(dir, curate.PeriodicEvidenceFile)
	if err := os.WriteFile(pePath, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate crash in undoing phase AFTER state.json was already restored to pre-image
	// (so live st.S.Entries[mergeID] no longer has the replay-added history row!).
	hs, _ := history.Open(dir)
	jp := filepath.Join(hs.UndoDir(), applyRep.JournalID)
	j, err := history.ReadUndoJournal(jp)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := history.ReadUndoPayload(hs, j)
	if err != nil {
		t.Fatal(err)
	}
	if err := history.MarkUndoJournalUndoing(hs, jp, j); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range payload.Snapshots {
		if snap.Existed {
			st.PutNewEntry(snap.Entry.Clone())
		} else {
			delete(st.S.Entries, snap.ID)
		}
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Retry undo: must still scrub pe-replay-merge using persisted ReplayAddedCitations!
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("recovery undo failed: %v", err)
	}
	peAfter, err := os.ReadFile(pePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(peAfter), "pe-replay-merge") {
		t.Fatalf("periodic citation from merged replay entry survived crash recovery: %s", peAfter)
	}
}

func TestR3_P1_12_ClaimMergeFailureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	preEv := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/a", Day: "2025-05-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}}
	pre := &entry.Entry{
		ID: "h3-cl-fail", Facet: entry.World, Grain: entry.Action,
		Text: "Claim merge fail test", Status: entry.Candidate, Origin: entry.Behavior,
		First: "2025-05-01", Last: "2025-05-01", Evidence: preEv,
	}
	lc, err := entry.LegacyClaimsWithEvidence(pre, preEv, entry.ClaimBirthChannel(pre))
	if err != nil {
		t.Fatal(err)
	}
	pre.Claims = lc
	st.S.Entries[pre.ID] = pre

	incoming := &entry.Entry{
		ID: pre.ID, Facet: entry.World, Grain: entry.Action,
		Text: "Claim merge fail test", Status: entry.Candidate, Origin: entry.Behavior,
		First: "2025-05-01", Last: "2025-06-01",
		Vt: &entry.ValidTime{F: "not-a-valid-date"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/b", Day: "2025-06-01", N: 2, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
		},
	}
	proj := &history.UnitProjection{
		Item:    history.QueueItem{Chat: "chats/b", Day: "2025-06-01", Fingerprint: "fp-cl"},
		Entries: []*entry.Entry{incoming},
	}
	st.Lock()
	_, planErr := planHistoryUnitCommit(st, proj, nil, nil)
	st.Unlock()
	if planErr == nil {
		t.Fatal("expected planHistoryUnitCommit to fail closed when incremental claim build fails")
	}
}

func TestR3_P1_19_And_P1_20_EllipsisDigestAndEmptyLineWho(t *testing.T) {
	// P1-19: ellipsis-delimited quote must not collide with concatenated continuous quote.
	dEllipsis := history.VerifiedQuoteDigest(1, "alpha...beta")
	dContinuous := history.VerifiedQuoteDigest(1, "alphabeta")
	if dEllipsis == "" || dContinuous == "" || dEllipsis == dContinuous {
		t.Fatalf("VerifiedQuoteDigest collapsed ellipsis boundary: ellipsis=%q continuous=%q", dEllipsis, dContinuous)
	}

	// P1-20: empty LineWho[1] must NEVER be upgraded to WhoSelf from model speaker="Me".
	raw := `{"summary":[],"observations":[{"facet":"world","type":"fact","text":"Empty attribution","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"hello","speaker":"Me"}]}]}`
	p, err := history.ProjectUnitWithOptions(
		history.QueueItem{Chat: "chat-empty-who", Day: "2025-06-01", Fingerprint: "fp-ew"},
		raw, "2026-12-01T00:00:00Z",
		history.ProjectOptions{
			LineWho:     map[int]string{1: ""},
			LineSpeaker: map[int]string{1: "Me"},
		},
	)
	if err != nil || len(p.Entries) != 1 || len(p.Entries[0].Evidence) != 1 {
		t.Fatalf("unexpected projection: %+v err=%v", p, err)
	}
	ev := p.Entries[0].Evidence[0]
	if ev.Who == entry.WhoSelf {
		t.Fatalf("empty LineWho was promoted to WhoSelf from model speaker: %+v", ev)
	}
	risks, allSelf := classifyHistoryEvidenceRisks(p.Entries[0].Evidence)
	if allSelf || len(risks) == 0 {
		t.Fatalf("empty LineWho classified as verified_self: risks=%v allSelf=%v", risks, allSelf)
	}
}

func TestR3_P1_27_UndoEventAppendCrashRetryBackfillsEvent(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate crash AFTER state.json save succeeds, BEFORE AppendEvents runs.
	afterUndoStateSaveHook = func(_ string) error {
		return errors.New("simulated crash before event append")
	}
	_, err = runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false)
	afterUndoStateSaveHook = nil
	if err == nil || !strings.Contains(err.Error(), "simulated crash") {
		t.Fatalf("expected simulated crash error, got %v", err)
	}

	// Retry undo: state already matches pre, so it MUST still backfill the DeleteEntry event!
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); err != nil {
		t.Fatalf("retry undo after event append crash failed: %v", err)
	}
	evsRaw, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	if !strings.Contains(string(evsRaw), ids["new_obs"]) || !strings.Contains(string(evsRaw), "history-replay-undo delete") {
		t.Fatalf("expected backfilled undo delete event for %s in events.jsonl", ids["new_obs"])
	}
}

func TestR3_P1_28_SharedSourceDayPrunesOtherSpeakerClaims(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	evs := []entry.Evidence{
		{Source: entry.SrcChat, Ref: "chats/shared", Day: "2025-05-01", N: 1, Speaker: "Alice", Who: "person:alice", Role: "other", Authority: entry.AuthReportedByOther, Reported: true, Era: entry.EraHistory},
		{Source: entry.SrcChat, Ref: "chats/shared", Day: "2025-05-01", N: 2, Speaker: "Me", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
	}
	e := &entry.Entry{
		ID: "h3-shared-claims", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Shared day multi-speaker", Status: entry.Candidate, Origin: entry.Behavior, Count: 0,
		Evidence: evs,
	}
	lc, err := entry.LegacyClaimsWithEvidence(e, evs, entry.ClaimBirthChannel(e))
	if err != nil {
		t.Fatal(err)
	}
	e.Claims = lc
	if len(e.Claims.G) != 1 || len(e.Claims.G[0].P) != 2 {
		t.Fatalf("expected 2 distinct ClaimCoords (other + self), got %+v", e.Claims)
	}
	st.S.Entries[e.ID] = e
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryAudit(dir, historyAuditOptions{Withdraw: true, Apply: true}); err != nil {
		t.Fatalf("audit withdraw: %v", err)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := stAfter.S.Entries[e.ID]
	if got == nil || len(got.Evidence) != 1 || got.Evidence[0].Who != entry.WhoSelf {
		t.Fatalf("expected only self evidence kept, got %+v", got)
	}
	if got.Claims == nil || len(got.Claims.G) != 1 {
		t.Fatalf("expected 1 claim group kept, got %+v", got.Claims)
	}
	for _, p := range got.Claims.G[0].P {
		if p.Ro == "other" || p.Au == string(entry.AuthReportedByOther) {
			t.Fatalf("withdrawn other_speaker ClaimCoord survived pruning: %+v", got.Claims.G[0].P)
		}
	}
}

func TestR3_P1_29_LegacyArchiveCLIKBVerification(t *testing.T) {
	dir := t.TempDir()
	kbDir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rawAnswer := `{"summary":[],"observations":[{"facet":"world","type":"fact","text":"Legacy KB verified fact","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"verified quote from kb","speaker":"Me"}]}]}`
	dayLines := []string{"09:00 Me: verified quote from kb"}
	realFP := history.FingerprintDay("synth-legacy", "2025-04-10", dayLines, time.Time{}).Fingerprint
	item := history.QueueItem{Chat: "synth-legacy", Day: "2025-04-10", Fingerprint: realFP, Era: history.EraHistory}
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
		LineWho:     map[int]string{1: entry.WhoSelf},
		LineSpeaker: map[int]string{1: "Me"},
		// Intentionally NO VerifiedQuotes (pre-R3 legacy archive).
	}); err != nil {
		t.Fatal(err)
	}
	// Seed matching read-only KB directory layout for kbsrc.LoadFixture.
	chatDir := filepath.Join(kbDir, "chats", "synth-legacy", "messages")
	if err := os.MkdirAll(chatDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, "chats", "synth-legacy", "meta.json"), []byte(`{"id":"synth-legacy","name":"Legacy Chat","source":"synth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatDir, "2025-04-10.md"), []byte("- 09:00 Me: verified quote from kb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Without -kb, legacy archive without VerifiedQuotes must skip.
	repNoKB, err := runHistoryReplayWithOptions(dir, "2025-04", historyReplayOptions{AsOf: "2026-12-15", Apply: false})
	if err != nil {
		t.Fatal(err)
	}
	if repNoKB.Added != 0 || repNoKB.SkippedUnverifiedCitation != 1 {
		t.Fatalf("expected legacy archive without -kb to skip unverified citation, got %+v", repNoKB)
	}
	// With -kb, read-only KBReader verifies quote and admits entry with zero model calls!
	repWithKB, err := runHistoryReplayWithOptions(dir, "2025-04", historyReplayOptions{AsOf: "2026-12-15", KBDir: kbDir, Apply: false})
	if err != nil {
		t.Fatalf("replay with -kb: %v", err)
	}
	if repWithKB.Added != 1 || repWithKB.Report.ModelCalls != 0 {
		t.Fatalf("expected legacy archive with -kb to add 1 entry with 0 model calls, got %+v", repWithKB)
	}
}

func TestR3_P1_31_ConsumedPayloadCleanupRetry(t *testing.T) {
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
	jp := history.DefaultUndoJournalPath(hs, "replay", "cleanup", now)
	j := &history.UndoJournal{
		OpID:                "replay-cleanup-test",
		Op:                  history.UndoOpReplay,
		StoreID:             storeID,
		CreatedAt:           now.Format(time.RFC3339Nano),
		AppliedIDs:          []string{"h3-c1"},
		ExpectedPostDigests: []history.EntryDigest{{ID: "h3-c1", Existed: false}},
	}
	pl := &history.UndoPayload{
		Snapshots: []history.EntrySnapshot{{ID: "h3-c1", Existed: false}},
	}
	if _, err := history.CreatePreparedUndoJournal(hs, jp, j, pl); err != nil {
		t.Fatal(err)
	}
	// Simulate phase=consumed with CleanupPending=true and sealed file still present.
	oldSealed := j.SealedFile
	j.Phase = history.UndoPhaseConsumed
	j.UndoneAt = now.Format(time.RFC3339Nano)
	j.SealedFile = ""
	j.CleanupPending = true
	j.CleanupSealedFile = oldSealed
	if err := history.UpdateUndoJournal(hs, jp, j); err != nil {
		t.Fatal(err)
	}
	sealedPath := filepath.Join(hs.UndoDir(), oldSealed)
	if _, err := os.Stat(sealedPath); err != nil {
		t.Fatalf("expected sealed payload still present before retry: %v", err)
	}
	// Retry undo completes payload cleanup WITHOUT re-running entry undo.
	rep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, filepath.Base(jp), false)
	if err != nil {
		t.Fatalf("retry cleanup failed: %v", err)
	}
	if rep.Restored != 0 || rep.Deleted != 0 {
		t.Fatalf("cleanup retry must not re-run entry undo: %+v", rep)
	}
	if _, err := os.Stat(sealedPath); !os.IsNotExist(err) {
		t.Fatalf("sealed payload was not deleted by cleanup retry: %v", err)
	}
	// Next undo must now fail with ErrUndoJournalConsumed!
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, filepath.Base(jp), false); !errors.Is(err, history.ErrUndoJournalConsumed) {
		t.Fatalf("expected ErrUndoJournalConsumed after cleanup completed, got %v", err)
	}
}
