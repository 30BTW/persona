package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSessionBackfillCLIDryRunApplyZeroContentAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	secretQuote := "UNIQUE_SYNTHETIC_QUOTE_MUST_NEVER_APPEAR_IN_CLI_OUTPUT"
	secretTitle := "UNIQUE_SYNTHETIC_TITLE_MUST_NEVER_APPEAR_IN_CLI_OUTPUT"

	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-auto": {
			Title:        secretTitle,
			ByPersona:    true,
			SessionClass: entry.SessionDirectHuman, // legacy mislabel
		},
	}
	stStore.S.Entries = map[string]*entry.Entry{
		"e-1": {
			ID:                 "e-1",
			Facet:              entry.Interaction,
			Grain:              entry.Action,
			Status:             entry.Stable,
			ObservedUserWeeks:  []string{"2026-W49", "2026-W50"},
			ObservedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Evidence: []entry.Evidence{
				{
					Source:       entry.SrcAgent,
					Ref:          "agents/host-a/ses-auto",
					Day:          "2026-12-02",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        secretQuote,
				},
				{
					Source:       entry.SrcAssistant,
					Ref:          "chats/c1",
					Day:          "2026-12-09",
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Genuine human preference line",
				},
			},
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-1"] = &ledger.LedgerRule{
		ID:                 "lr-1",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Status:             ledger.StatusActive,
		Text:               "Keep migrations idempotent",
		EvidenceIDs:        []string{"e-1"},
		HydratedWeeks:      []string{"2026-W49", "2026-W50"},
		HydratedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
		PromotionBasis: &ledger.PromotionBasis{
			ISOWeeks:   2,
			SceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Method:     "2w2s_relaxed",
		},
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	evBefore, err := json.Marshal(stStore.S.Entries["e-1"].Evidence)
	if err != nil {
		t.Fatal(err)
	}
	stateRawBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run: zero disk writes, zero quote/title content, AND real store/ledger cache counts (M6 / supplemental #4).
	var dryBuf bytes.Buffer
	dryRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir: dir,
		DryRun:   true,
		JSON:     true,
		Out:      &dryBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dryRep.Backfill == nil || dryRep.Backfill.Updated != 1 || dryRep.Backfill.CorrectedFromValid != 1 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if dryRep.StoreCache == nil || dryRep.StoreCache.EntriesUpdated != 1 || dryRep.Ledger == nil || dryRep.Ledger.RulesUpdated != 1 {
		t.Fatalf("dry-run must report real store/ledger cache counts: store=%+v ledger=%+v", dryRep.StoreCache, dryRep.Ledger)
	}
	if strings.Contains(dryBuf.String(), secretQuote) || strings.Contains(dryBuf.String(), secretTitle) {
		t.Fatalf("dry-run CLI output leaked quote or title: %s", dryBuf.String())
	}
	stateRawAfterDry, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateRawBefore, stateRawAfterDry) {
		t.Fatalf("dry-run modified state.json on disk")
	}

	// 2. Apply: updates SeenSessions + provenance caches, never mutates Evidence, zero quote/title output.
	var applyBuf bytes.Buffer
	applyRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir: dir,
		DryRun:   false,
		JSON:     false,
		Out:      &applyBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(applyBuf.String(), secretQuote) || strings.Contains(applyBuf.String(), secretTitle) {
		t.Fatalf("apply CLI output leaked quote or title: %s", applyBuf.String())
	}
	if applyRep.Backfill == nil || applyRep.Backfill.Updated != 1 || applyRep.StoreCache == nil || applyRep.Ledger == nil {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}
	journalBeforeRerun, err := os.ReadFile(applyRep.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	stateAfterApply, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	ledgerAfterApply, _ := os.ReadFile(filepath.Join(dir, ledger.File))

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.S.SeenSessions["host-a/ses-auto"].SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("reopened SessionClass = %q, want dispatched_task", reopened.S.SeenSessions["host-a/ses-auto"].SessionClass)
	}
	if !slices.Equal(reopened.S.Entries["e-1"].ObservedUserWeeks, []string{"2026-W50"}) {
		t.Fatalf("reopened ObservedUserWeeks = %v, want [2026-W50]", reopened.S.Entries["e-1"].ObservedUserWeeks)
	}
	evAfter, err := json.Marshal(reopened.S.Entries["e-1"].Evidence)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if string(evBefore) != string(evAfter) {
		t.Fatalf("CLI backfill mutated Entry.Evidence:\nbefore=%s\nafter=%s", evBefore, evAfter)
	}

	lsAfter, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(lsAfter.Rules["lr-1"].HydratedWeeks, []string{"2026-W50"}) {
		t.Fatalf("reopened ledger HydratedWeeks = %v, want [2026-W50]", lsAfter.Rules["lr-1"].HydratedWeeks)
	}

	// 3. Re-running apply is strictly idempotent: entries, rules, and existing journal stay byte-identical.
	var rerunBuf bytes.Buffer
	rerunRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir: dir,
		DryRun:   false,
		Out:      &rerunBuf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rerunRep.Backfill == nil || rerunRep.Backfill.Updated != 0 || !rerunRep.StoreCache.Skipped || !rerunRep.Ledger.Skipped {
		t.Fatalf("second CLI apply was not idempotent: %+v", rerunRep)
	}
	stateAfterRerun, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	ledgerAfterRerun, _ := os.ReadFile(filepath.Join(dir, ledger.File))
	journalAfterRerun, _ := os.ReadFile(applyRep.JournalPath)
	if !bytes.Equal(stateAfterApply, stateAfterRerun) || !bytes.Equal(ledgerAfterApply, ledgerAfterRerun) || !bytes.Equal(journalBeforeRerun, journalAfterRerun) {
		t.Fatal("re-running apply after full completion altered state, ledger, or existing journal")
	}
}

func TestSessionBackfillCLIDryRunStrictReadOnlyNoRawDir(t *testing.T) {
	dir := t.TempDir()
	st := &store.State{
		Version: store.Version,
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{},
	}
	rawBytes, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	hashBefore := sha256.Sum256(rawBytes)
	entriesBefore, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesBefore) != 1 || entriesBefore[0].Name() != "state.json" {
		t.Fatalf("unexpected initial directory entries: %v", entriesBefore)
	}

	var out bytes.Buffer
	rep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir: dir,
		DryRun:   true,
		JSON:     true,
		Out:      &out,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if rep.Backfill.Updated != 1 {
		t.Fatalf("dry-run Updated = %d, want 1", rep.Backfill.Updated)
	}

	entriesAfter, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	namesAfter := make([]string, 0, len(entriesAfter))
	for _, de := range entriesAfter {
		namesAfter = append(namesAfter, de.Name())
	}
	if !slices.Equal(namesAfter, []string{"state.json"}) {
		t.Fatalf("dry-run created unexpected files/directories (e.g. raw/): got %v, want [state.json]", namesAfter)
	}
	rawAfter, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(rawAfter) != hashBefore {
		t.Fatalf("dry-run altered state.json content hash")
	}
}

// Required tests #6 & #7 (CLI end-to-end): dry-run writes nothing to disk (including no journal),
// and CLI apply -> rollback -> repeated rollback restores state and is idempotent.
func TestSessionBackfillCLIDryRunNoJournalAndRollbackIdempotent(t *testing.T) {
	dir := t.TempDir()
	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-unknown": {Title: "Unknown legacy chat", Cwd: "/unmapped/dir", SessionClass: entry.SessionDirectHuman},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	stStore.Close()

	journalPath := filepath.Join(dir, "rollback-journal.json")
	statePath := filepath.Join(dir, "state.json")
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run even with explicit JournalPath must write zero files and keep state.json identical.
	var dryOut bytes.Buffer
	dryRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:    dir,
		JournalPath: journalPath,
		DryRun:      true,
		Out:         &dryOut,
	})
	if err != nil || dryRep.Backfill.Updated != 1 || dryRep.JournalPath != "" {
		t.Fatalf("dry-run report = %+v (err=%v)", dryRep, err)
	}
	if _, statErr := os.Stat(journalPath); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run must not write journal file, stat err=%v", statErr)
	}
	stateAfterDry, _ := os.ReadFile(statePath)
	if !bytes.Equal(stateBefore, stateAfterDry) {
		t.Fatalf("dry-run modified state.json")
	}

	// Apply writes journal and revokes unknown session.
	var applyOut bytes.Buffer
	applyRep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:    dir,
		JournalPath: journalPath,
		Out:         &applyOut,
	})
	if err != nil || applyRep.Backfill.Updated != 1 || applyRep.JournalPath != journalPath {
		t.Fatalf("apply report = %+v (err=%v)", applyRep, err)
	}

	// Rollback #1 restores original SessionClass; Rollback #2 is strictly idempotent.
	var rb1Out, rb2Out bytes.Buffer
	rb1, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:     dir,
		RollbackPath: journalPath,
		Out:          &rb1Out,
	})
	if err != nil || rb1.Rollback == nil || rb1.Rollback.Restored != 1 {
		t.Fatalf("rollback #1 = %+v (err=%v)", rb1, err)
	}
	afterRB1, _ := os.ReadFile(statePath)

	rb2, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{
		StateDir:     dir,
		RollbackPath: journalPath,
		Out:          &rb2Out,
	})
	if err != nil || rb2.Rollback == nil || rb2.Rollback.Restored != 0 || rb2.Rollback.AlreadyRolledBack != 1 {
		t.Fatalf("rollback #2 = %+v (err=%v)", rb2, err)
	}
	afterRB2, _ := os.ReadFile(statePath)
	if !bytes.Equal(afterRB1, afterRB2) {
		t.Fatalf("repeated CLI rollback modified state.json")
	}
}

func setupBackfillCLIFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.Installed = "2026-12-01T00:00:00Z"
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-auto": {Title: "Task run", ByPersona: true, SessionClass: entry.SessionDirectHuman},
	}
	stStore.S.Entries = map[string]*entry.Entry{
		"e-1": {
			ID: "e-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
			ObservedUserWeeks: []string{"2026-W49", "2026-W50"}, ObservedSceneTypes: []string{entry.SceneHumanSession, entry.SceneAssistantChat},
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/host-a/ses-auto", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: "Auto line"},
				{Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-12-09", Who: entry.WhoSelf, Role: "user", Quote: "Keep releases reversible"},
			},
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	stStore.Close()
	ls := ledger.NewState()
	ls.Rules["lr-1"] = &ledger.LedgerRule{
		ID: "lr-1", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive, Text: "Keep releases reversible",
		EvidenceIDs: []string{"e-1"}, HydratedWeeks: []string{"2026-W49", "2026-W50"}, HydratedSceneTypes: []string{entry.SceneHumanSession, entry.SceneAssistantChat},
		PromotionBasis: &ledger.PromotionBasis{ISOWeeks: 2, SceneTypes: []string{entry.SceneHumanSession, entry.SceneAssistantChat}, Method: "2w2s_relaxed"},
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	return dir
}

// M2: exclusive lock blocks apply and rollback while serve holds shared lock;
// crashing between journal->state OR state->ledger recovers byte-identically on BOTH re-run and rollback;
// existing journal is never overwritten (new changes write a second journal file).
func TestSessionBackfillCLIExclusiveLockAndCrashRecoveryM2(t *testing.T) {
	// 1. Exclusive lock check while serve holds shared lock.
	lockDir := setupBackfillCLIFixture(t)
	shared, err := acquireServeSharedLock(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: lockDir}); err == nil {
		t.Fatal("M2: apply succeeded while serve shared lock was held")
	}
	releaseServeLock(shared)

	// 2. Reference uninterrupted apply + pre-backfill snapshots.
	refDir := setupBackfillCLIFixture(t)
	origState, _ := os.ReadFile(filepath.Join(refDir, "state.json"))
	origLedger, _ := os.ReadFile(filepath.Join(refDir, ledger.File))
	refJournal := filepath.Join(refDir, "j.json")
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: refDir, JournalPath: refJournal}); err != nil {
		t.Fatal(err)
	}
	wantPostState, _ := os.ReadFile(filepath.Join(refDir, "state.json"))
	wantPostLedger, _ := os.ReadFile(filepath.Join(refDir, ledger.File))

	// 3. Test ALL THREE crash boundaries ("after_journal", "after_state", "after_ledger") with BOTH recovery modes.
	for _, crashStep := range []string{"after_journal", "after_state", "after_ledger"} {
		for _, mode := range []string{"rerun", "rollback"} {
			t.Run(crashStep+"_"+mode, func(t *testing.T) {
				dir := setupBackfillCLIFixture(t)
				jp := filepath.Join(dir, "j.json")
				pendJP := pendingJournalPath(jp)
				sessionBackfillTestHook = func(step string) error {
					if step == crashStep {
						return os.ErrDeadlineExceeded
					}
					return nil
				}
				_, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, JournalPath: jp})
				sessionBackfillTestHook = nil
				if err == nil {
					t.Fatalf("expected simulated crash at %s", crashStep)
				}
				jBytesBefore, err := os.ReadFile(pendJP)
				if err != nil {
					t.Fatalf("pending journal missing after crash at %s: %v", crashStep, err)
				}
				if _, err := os.Stat(jp); err == nil {
					t.Fatalf("final journal must not exist before completion at %s", crashStep)
				}

				if mode == "rerun" {
					if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, JournalPath: jp}); err != nil {
						t.Fatalf("re-run after %s failed: %v", crashStep, err)
					}
					gotState, _ := os.ReadFile(filepath.Join(dir, "state.json"))
					gotLedger, _ := os.ReadFile(filepath.Join(dir, ledger.File))
					jBytesAfter, err := os.ReadFile(jp)
					if err != nil {
						t.Fatalf("final journal missing after re-run from %s: %v", crashStep, err)
					}
					if _, err := os.Stat(pendJP); err == nil {
						t.Fatalf("pending journal still exists after re-run from %s", crashStep)
					}
					if !bytes.Equal(gotState, wantPostState) || !bytes.Equal(gotLedger, wantPostLedger) {
						t.Fatalf("re-run after %s did not match uninterrupted apply byte-for-byte", crashStep)
					}
					if !bytes.Equal(jBytesBefore, jBytesAfter) {
						t.Fatalf("re-run after %s overwrote existing journal", crashStep)
					}
				} else {
					rbArg := pendJP
					if crashStep == "after_ledger" {
						rbArg = jp // verify rollback also accepts the final name when only .pending.json exists
					}
					if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RollbackPath: rbArg}); err != nil {
						t.Fatalf("rollback after %s failed: %v", crashStep, err)
					}
					gotState, _ := os.ReadFile(filepath.Join(dir, "state.json"))
					gotLedger, _ := os.ReadFile(filepath.Join(dir, ledger.File))
					if _, err := os.Stat(pendJP); err == nil {
						t.Fatalf("pending journal not finalized after rollback from %s", crashStep)
					}
					if _, err := os.Stat(jp); err != nil {
						t.Fatalf("final journal missing after rollback from %s: %v", crashStep, err)
					}
					if !bytes.Equal(gotState, origState) || !bytes.Equal(gotLedger, origLedger) {
						t.Fatalf("rollback after %s did not match pre-backfill state byte-for-byte", crashStep)
					}
				}
			})
		}
	}

	// 4. After replay + new unverified session arrives, existing journal is NEVER overwritten; a new journal file is written.
	jBytesOrig, _ := os.ReadFile(refJournal)
	stStore, err := store.Open(refDir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions["host-a/ses-new-unverified"] = &store.SeenSession{SessionClass: entry.SessionDirectHuman}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	stStore.Close()
	rep2, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: refDir, JournalPath: refJournal})
	if err != nil || rep2.Backfill == nil || rep2.Backfill.Updated != 1 || rep2.JournalPath == refJournal || rep2.JournalPath == "" {
		t.Fatalf("new changes after replay must write a second journal: rep=%+v err=%v", rep2, err)
	}
	if jAfter, _ := os.ReadFile(refJournal); !bytes.Equal(jBytesOrig, jAfter) {
		t.Fatal("existing journal was overwritten when new changes arrived")
	}
}

// M3, M5, M6: strict -rules errors on missing/corrupt file; rollback -dry-run reports real counts
// without empty backfill block; missing entries/rules are counted & listed; recall strips revoked direct_human.
func TestSessionBackfillCLIStrictRulesRealRollbackDryRunAndRecallM5M6(t *testing.T) {
	dir := setupBackfillCLIFixture(t)
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RulesPath: filepath.Join(dir, "nope.json"), DryRun: true}); err == nil {
		t.Fatal("M6: missing explicit -rules must fail")
	}
	badRules := filepath.Join(dir, "bad-rules.json")
	_ = os.WriteFile(badRules, []byte("{bad"), 0o600)
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RulesPath: badRules, DryRun: true}); err == nil {
		t.Fatal("M6: corrupt explicit -rules must fail")
	}

	jp := filepath.Join(dir, "j.json")
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, JournalPath: jp}); err != nil {
		t.Fatal(err)
	}

	// M6: rollback -dry-run reports real non-zero counts, omits backfill block, and writes 0 bytes.
	stateBeforeDry, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	var rbDryBuf bytes.Buffer
	rbDry, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RollbackPath: jp, DryRun: true, JSON: true, Out: &rbDryBuf})
	if err != nil {
		t.Fatal(err)
	}
	if rbDry.Backfill != nil || strings.Contains(rbDryBuf.String(), `"backfill"`) {
		t.Fatalf("M6: rollback -dry-run must omit empty backfill block: %s", rbDryBuf.String())
	}
	if rbDry.Rollback == nil || rbDry.Rollback.Restored != 1 || rbDry.Rollback.EntriesRestored != 1 || rbDry.Rollback.RulesRestored != 1 {
		t.Fatalf("M6: rollback -dry-run counts = %+v, want 1/1/1", rbDry.Rollback)
	}
	if stateAfterDry, _ := os.ReadFile(filepath.Join(dir, "state.json")); !bytes.Equal(stateBeforeDry, stateAfterDry) {
		t.Fatal("M6: rollback -dry-run mutated state.json")
	}

	// Supplemental #6: deleted entry/rule on rollback must be counted & listed (never silently skipped).
	stStore, _ := store.Open(dir)
	delete(stStore.S.Entries, "e-1")
	_ = stStore.Save()
	stStore.Close()
	ls, _ := ledger.LoadState(dir)
	delete(ls.Rules, "lr-1")
	_ = ledger.SaveState(dir, ls)
	rbMiss, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RollbackPath: jp})
	if err != nil {
		t.Fatal(err)
	}
	if rbMiss.Rollback.EntriesSkippedMissing != 1 || !slices.Equal(rbMiss.Rollback.MissingEntryIDs, []string{"e-1"}) ||
		rbMiss.Rollback.RulesSkippedMissing != 1 || !slices.Equal(rbMiss.Rollback.MissingRuleIDs, []string{"lr-1"}) {
		t.Fatalf("missing entry/rule not reported: %+v", rbMiss.Rollback)
	}

	// M5: recallSourceFromEntryWithLookup must strip revoked direct_human from SessionClasses.
	stRecall := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-rev": {SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
		},
	}
	eRev := &entry.Entry{
		ID:       "e-rev",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/ses-rev", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	src := recallSourceFromEntryWithLookup(stRecall, eRev, nil, nil)
	if slices.Contains(src.SessionClasses, string(entry.SessionDirectHuman)) {
		t.Fatalf("M5: recall source leaked revoked direct_human: %+v", src.SessionClasses)
	}
}

// R2-M3 & R2-N2: apply(rules_v1) -> rollback -> apply(rules_v2) must NEVER replay the old
// completed journal; multiple .pending.json files error out listing names; rule conflict on
// rollback preserves state SessionBackfillVersion.
func TestSessionBackfillPendingJournalRollbackRulesV2AndMultiPendingR2M3(t *testing.T) {
	dir := t.TempDir()
	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/enkeep.ses_personal": {Cwd: "/home/demo/spaces/personal-notes", SessionClass: entry.SessionCodingAgent},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	stStore.Close()

	rulesV1 := filepath.Join(dir, "rules-v1.json")
	rulesV2 := filepath.Join(dir, "rules-v2.json")
	if err := os.WriteFile(rulesV1, []byte(`{"version":1,"personal_flow_path_patterns":["/spaces/personal-"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulesV2, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Apply with rules_v1 (default journal location inside stateDir) -> finalized .json.
	rep1, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RulesPath: rulesV1})
	if err != nil {
		t.Fatalf("apply rules_v1: %v", err)
	}
	if strings.HasSuffix(rep1.JournalPath, ".pending.json") || rep1.JournalPath == "" {
		t.Fatalf("R2-M3: expected finalized journal path, got %q", rep1.JournalPath)
	}
	j1Bytes, _ := os.ReadFile(rep1.JournalPath)
	if bytes.Contains(j1Bytes, []byte("\n  \"")) {
		t.Fatalf("R2-N1: expected compact journal JSON, got indented output")
	}

	// 2. Rollback rules_v1 -> state restored, journal remains as completed .json.
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RollbackPath: rep1.JournalPath}); err != nil {
		t.Fatalf("rollback rules_v1: %v", err)
	}

	// 3. Re-run apply with rules_v2 (empty rules): MUST NOT replay old journal!
	rep2, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RulesPath: rulesV2})
	if err != nil {
		t.Fatalf("apply rules_v2: %v", err)
	}
	if rep2.Replayed != nil {
		t.Fatalf("R2-M3: completed rolled-back journal was erroneously replayed: %+v", rep2.Replayed)
	}
	stAfter, err := store.LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := stAfter.SeenSessions["host-a/enkeep.ses_personal"].SessionClass; got != entry.SessionCodingAgent {
		t.Fatalf("R2-M3: rules_v2 run leaked rules_v1 classification: got %q, want coding_agent", got)
	}

	// 4. Multiple .pending.json files in stateDir must fail non-zero and list both filenames.
	pA := filepath.Join(dir, "session-backfill-journal-a.pending.json")
	pB := filepath.Join(dir, "session-backfill-journal-b.pending.json")
	_ = os.WriteFile(pA, []byte("{}"), 0o600)
	_ = os.WriteFile(pB, []byte("{}"), 0o600)
	_, err = RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RulesPath: rulesV2})
	if err == nil || !strings.Contains(err.Error(), "session-backfill-journal-a.pending.json") || !strings.Contains(err.Error(), "session-backfill-journal-b.pending.json") {
		t.Fatalf("R2-M3: multiple pending journals must fail listing both names, got: %v", err)
	}
	_ = os.Remove(pA)
	_ = os.Remove(pB)

	// 5. R2-N2: ledger rule conflict on rollback must prevent state.SessionBackfillVersion downgrade.
	dirC := setupBackfillCLIFixture(t)
	jpC := filepath.Join(dirC, "jc.json")
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dirC, JournalPath: jpC}); err != nil {
		t.Fatal(err)
	}
	lsC, _ := ledger.LoadState(dirC)
	lsC.Rules["lr-1"].HydratedWeeks = []string{"2026-W52"} // online modification creates rule conflict
	_ = ledger.SaveState(dirC, lsC)
	rbC, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dirC, RollbackPath: jpC})
	if err != nil {
		t.Fatal(err)
	}
	if rbC.Rollback.RulesSkippedConflict != 1 {
		t.Fatalf("R2-N2: expected 1 rule conflict, got %+v", rbC.Rollback)
	}
	stC, _ := store.LoadHotReadOnly(filepath.Join(dirC, "state.json"))
	if stC.SessionBackfillVersion != store.CurrentSessionBackfillVersion {
		t.Fatalf("R2-N2: SessionBackfillVersion downgraded to %d despite rule conflict", stC.SessionBackfillVersion)
	}
}

// Verify fast-seen.json reset + LiveDelta replay never overwrite backfilled SessionClass,
// and offline backfill/rollback/restart on a split store never drop reset markers or revert cursors.
func TestSessionBackfillAndRollbackWithFastSeenResetAndSplitState(t *testing.T) {
	dir := t.TempDir()
	const day = "2026-12-27"
	const fastKey = "agents/host-a/ses-rw@" + day
	const curKey = "agent/host-a/ses-rw"

	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-rw": {
			Title:        "Task worker",
			Cwd:          "/worktrees/task-todo-42",
			SessionClass: entry.SessionDirectHuman,
		},
	}
	stStore.S.Cursors = map[string]string{curKey: "2|" + day}
	stStore.S.FastSeen = map[string]int{fastKey: 50}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	// Pending LiveDelta has an older high watermark followed by a downward reset (matching RunFast).
	if _, _, err := stStore.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastSeen, At: "2026-12-27T01:00:00Z", Day: day, RunID: "r1",
		FastSeen: map[string]int{fastKey: 50},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stStore.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastSeen, At: "2026-12-27T01:05:00Z", Day: day, RunID: "r2",
		FastSeen: map[string]int{fastKey: 2}, FastSeenReset: []string{fastKey},
	}); err != nil {
		t.Fatal(err)
	}
	if err := stStore.RecordFastSeenWithReset(day, []string{fastKey}, map[string]int{fastKey: 2}, nil); err != nil {
		t.Fatal(err)
	}
	stStore.Close()

	// 1. Dry-run leaves fast-seen.json reset marker and state.json untouched.
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, DryRun: true}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	rawFS, err := os.ReadFile(filepath.Join(dir, store.FastSeenFile))
	if err != nil || !strings.Contains(string(rawFS), `"reset"`) {
		t.Fatalf("dry-run dropped fast-seen reset marker: raw=%q err=%v", string(rawFS), err)
	}

	// 2. Apply syncs lowered cursor (2, never 50) into split state and reclassifies session.
	jp := filepath.Join(dir, "bf-reset.json")
	rep, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, JournalPath: jp})
	if err != nil || rep.Backfill == nil || rep.Backfill.Updated != 1 {
		t.Fatalf("apply failed: rep=%+v err=%v", rep, err)
	}
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ss := reopened.S.SeenSessions["host-a/ses-rw"]; ss == nil || ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "worktree_ops_path" {
		t.Fatalf("post-apply SeenSession = %+v, want dispatched_task/worktree_ops_path", ss)
	}
	if reopened.S.FastSeen[fastKey] != 2 || reopened.S.Cursors[curKey] != "2|"+day {
		t.Fatalf("post-apply cursors reverted: fast_seen=%d cursor=%q", reopened.S.FastSeen[fastKey], reopened.S.Cursors[curKey])
	}
	// Replaying pending LiveDelta reset keeps FastSeen=2, emits no tombstones, and never overwrites backfilled SessionClass.
	eff, addedTombstones, restoredTombstones := store.ApplyLiveDeltaOverlay(reopened.S, reopened.LiveDelta().Snapshot())
	if len(addedTombstones) != 0 || len(restoredTombstones) != 0 {
		t.Fatalf("LiveDelta fast_seen replay unexpectedly mutated tombstones: added=%d restored=%d", len(addedTombstones), len(restoredTombstones))
	}
	if eff.FastSeen[fastKey] != 2 {
		t.Fatalf("LiveDelta overlay reverted FastSeen to %d, want 2", eff.FastSeen[fastKey])
	}
	if ss := eff.SeenSessions["host-a/ses-rw"]; ss == nil || ss.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("LiveDelta replay overwrote backfilled SessionClass: %+v", ss)
	}

	// 3. Record a fresh unsynced downward reset (2 -> 1); idempotent second backfill (stateDirty==false)
	// must keep the reset marker in fast-seen.json intact.
	if err := reopened.RecordFastSeenWithReset(day, []string{fastKey}, map[string]int{fastKey: 1}, nil); err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir}); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	rawFS2, err := os.ReadFile(filepath.Join(dir, store.FastSeenFile))
	if err != nil || !strings.Contains(string(rawFS2), `"reset"`) || !strings.Contains(string(rawFS2), `"`+fastKey+`":1`) {
		t.Fatalf("no-op backfill dropped unsynced reset marker: raw=%q err=%v", string(rawFS2), err)
	}

	// 4. Rollback + restart restores original SessionClass while preserving the lowered FastSeen=1 and Cursor.
	if _, err := RunSessionBackfillCLI(SessionBackfillCLIOptions{StateDir: dir, RollbackPath: jp}); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	afterRB, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer afterRB.Close()
	if ss := afterRB.S.SeenSessions["host-a/ses-rw"]; ss == nil || ss.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("rollback did not restore SessionClass: %+v", ss)
	}
	if afterRB.S.SessionBackfillVersion != 0 {
		t.Fatalf("rollback SessionBackfillVersion = %d, want 0", afterRB.S.SessionBackfillVersion)
	}
	if afterRB.S.FastSeen[fastKey] != 1 || afterRB.S.Cursors[curKey] != "2|"+day {
		t.Fatalf("rollback reverted cursors: fast_seen=%d cursor=%q", afterRB.S.FastSeen[fastKey], afterRB.S.Cursors[curKey])
	}
}
