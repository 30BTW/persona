package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// All fixtures in this file use synthetic, neutral placeholders.

func seedBackingOwnerQuoteEntries(a *app, quotes map[string]string) {
	a.c.St.Lock()
	defer a.c.St.Unlock()
	if a.c.St.S.Entries == nil {
		a.c.St.S.Entries = map[string]*entry.Entry{}
	}
	for id, text := range quotes {
		a.c.St.S.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.Judgement,
			Grain:  entry.Action,
			Type:   "decision",
			Text:   text,
			Status: entry.Candidate,
			Count:  1,
			Last:   "2026-12-01",
			Origin: entry.Behavior,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/persona-" + id,
				Day:       "2026-12-01",
				Who:       entry.WhoSelf,
				Role:      "user",
				Quote:     text,
				Authority: entry.AuthDirectSelfStatement,
			}},
		}
	}
}

func seedSharedEvidencePair(t *testing.T, a *app, statusA, statusB ledger.RuleStatus, claimStatusA, claimStatusB string) (string, string) {
	t.Helper()
	const (
		compactA = "Close vents in frost"
		compactB = "Log soil temp weekly"
	)
	seedBackingOwnerQuoteEntries(a, map[string]string{
		"ev-only-a": "Keep greenhouse vents closed overnight during frost",
		"ev-only-b": "Log soil thermometer readings every Sunday morning",
	})
	claimIDA := portrait.ClaimID(entry.PortraitDimGuardrails, compactA)
	claimIDB := portrait.ClaimID(entry.PortraitDimGuardrails, compactB)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-rule-a"] = &ledger.LedgerRule{
			ID:              "lr-rule-a",
			Kind:            ledger.KindGuardrail,
			Scope:           "global",
			Text:            "Keep greenhouse vents closed overnight during frost",
			CompactText:     compactA,
			Status:          statusA,
			Origin:          ledger.OriginUserAuthored,
			ConfirmedBy:     "user",
			ConfirmedAt:     "2026-12-01",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"ev-shared", "ev-only-a"},
			EvidenceCount:   2,
			DistinctDays:    []string{"2026-12-01"},
			FirstSeen:       "2026-12-01",
			LastEvidenceAt:  "2026-12-01",
		}
		ls.Rules["lr-rule-b"] = &ledger.LedgerRule{
			ID:              "lr-rule-b",
			Kind:            ledger.KindGuardrail,
			Scope:           "global",
			Text:            "Log soil thermometer readings every Sunday morning",
			CompactText:     compactB,
			Status:          statusB,
			Origin:          ledger.OriginUserAuthored,
			ConfirmedBy:     "user",
			ConfirmedAt:     "2026-12-01",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"ev-shared", "ev-only-b"},
			EvidenceCount:   2,
			DistinctDays:    []string{"2026-12-01"},
			FirstSeen:       "2026-12-01",
			LastEvidenceAt:  "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger rules: %v", err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	sec, ok := pt.Section(entry.PortraitDimGuardrails)
	if !ok {
		t.Fatal("guardrails section missing")
	}
	sec.Claims = append(sec.Claims,
		portrait.PortraitClaim{
			ID:              claimIDA,
			Dimension:       entry.PortraitDimGuardrails,
			Text:            compactA,
			Status:          claimStatusA,
			SourceKind:      portrait.SourceLedgerSynced,
			Confidence:      portrait.ConfidenceHigh,
			GuardrailExempt: true,
			LedgerRef:       "lr-rule-a",
			EvidenceIDs:     []string{"lr-rule-a", "ev-shared", "ev-only-a"},
			UpdatedAt:       "2026-12-01T08:00:00Z",
		},
		portrait.PortraitClaim{
			ID:              claimIDB,
			Dimension:       entry.PortraitDimGuardrails,
			Text:            compactB,
			Status:          claimStatusB,
			SourceKind:      portrait.SourceLedgerSynced,
			Confidence:      portrait.ConfidenceHigh,
			GuardrailExempt: true,
			LedgerRef:       "lr-rule-b",
			EvidenceIDs:     []string{"lr-rule-b", "ev-shared", "ev-only-b"},
			UpdatedAt:       "2026-12-01T08:00:00Z",
		},
	)
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatalf("save portrait: %v", err)
	}
	a.setPortrait(pt)
	return claimIDA, claimIDB
}

func TestSharedEvidenceLedgerRetireDoesNotCollateralRetireSiblingRule(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, claimIDB := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "lr:lr-rule-a"}, "ledger:retire:lr-rule-a", nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("ledger:retire:lr-rule-a failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if got := ls.Rules["lr-rule-a"].Status; got != ledger.StatusRetired {
		t.Fatalf("target rule status = %q, want retired", got)
	}
	if got := ls.Rules["lr-rule-b"].Status; got != ledger.StatusActive {
		t.Fatalf("sibling rule sharing evidence was collaterally retired: status=%q, want active", got)
	}
	if ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]) {
		t.Fatalf("sibling rule lr-rule-b was collaterally tombstoned by retiring lr-rule-a: tombstones=%+v", ls.RejectedLineages)
	}

	pt := a.portraitLoadedSnapshot()
	if cl, ok := pt.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("target portrait claim not rejected: ok=%v cl=%+v", ok, cl)
	}
	if cl, ok := pt.FindClaim(claimIDB); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("sibling portrait claim sharing evidence was collaterally rejected: ok=%v cl=%+v", ok, cl)
	}
}

func TestSharedEvidenceRestoreDoesNotClearOtherRuleTombstone(t *testing.T) {
	a := newV06PR2App(t)
	seedSharedEvidencePair(t, a, ledger.StatusRetired, ledger.StatusRetired, entry.PortraitStatusRejected, entry.PortraitStatusRejected)

	// Seed legacy tombstones for both rules sharing ev-shared (no operation IDs).
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef:       "lr-rule-a",
			EvidenceIDs:     []string{"ev-only-a", "ev-shared"},
			TextFingerprint: "Keep greenhouse vents closed overnight during frost",
			MarkedBy:        "ledger_retire",
			MarkedAt:        "2026-12-02",
			Reason:          "retired",
		})
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef:       "lr-rule-b",
			EvidenceIDs:     []string{"ev-only-b", "ev-shared"},
			TextFingerprint: "Log soil thermometer readings every Sunday morning",
			MarkedBy:        "ledger_retire",
			MarkedAt:        "2026-12-02",
			Reason:          "retired",
		})
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger tombstones: %v", err)
	}
	ptCopy, err := portrait.LoadExisting(a.c.St.Dir)
	if err != nil || ptCopy == nil {
		t.Fatalf("load portrait: %v", err)
	}
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       "lr-rule-a",
		EvidenceIDs:     []string{"ev-only-a", "ev-shared"},
		TextFingerprint: "Keep greenhouse vents closed overnight during frost",
		MarkedBy:        "ledger_retire",
		MarkedAt:        "2026-12-02T09:00:00Z",
		Reason:          "ledger_retired",
	})
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       "lr-rule-b",
		EvidenceIDs:     []string{"ev-only-b", "ev-shared"},
		TextFingerprint: "Log soil thermometer readings every Sunday morning",
		MarkedBy:        "ledger_retire",
		MarkedAt:        "2026-12-02T09:00:00Z",
		Reason:          "ledger_retired",
	})
	if err := portrait.Save(a.c.St.Dir, ptCopy); err != nil {
		t.Fatalf("save portrait tombstones: %v", err)
	}
	a.setPortrait(ptCopy)

	// Restore lr-rule-a via ledger:confirm:lr-rule-a.
	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "lr:lr-rule-a"}, "ledger:confirm:lr-rule-a", nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("ledger:confirm on retired lr-rule-a failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if got := ls.Rules["lr-rule-a"].Status; got != ledger.StatusActive {
		t.Fatalf("restored lr-rule-a status = %q, want active", got)
	}
	if ls.IsRuleTombstoned(ls.Rules["lr-rule-a"]) {
		t.Fatalf("restored lr-rule-a is still blocked by tombstones: %+v", ls.RejectedLineages)
	}
	if got := ls.Rules["lr-rule-b"].Status; got != ledger.StatusRetired {
		t.Fatalf("unrelated lr-rule-b status changed to %q, want retired", got)
	}
	if !ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]) {
		t.Fatalf("restoring lr-rule-a wiped lr-rule-b ledger tombstone! remaining=%+v", ls.RejectedLineages)
	}

	ptAfter := a.portraitLoadedSnapshot()
	if ptAfter.IsLineageTombstoned("lr-rule-a", []string{"ev-only-a", "ev-shared"}, "Keep greenhouse vents closed overnight during frost") {
		t.Fatalf("restoring lr-rule-a did not clear lr-rule-a portrait tombstone: %+v", ptAfter.RejectedLineages)
	}
	if !ptAfter.IsLineageTombstoned("lr-rule-b", []string{"ev-only-b"}, "Log soil thermometer readings every Sunday morning") {
		t.Fatalf("restoring lr-rule-a wiped lr-rule-b portrait tombstone! remaining=%+v", ptAfter.RejectedLineages)
	}
}

func TestSharedEvidencePortraitConfirmDoesNotClearOtherRuleTombstone(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusRetired, ledger.StatusRetired, entry.PortraitStatusRejected, entry.PortraitStatusRejected)

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef:       "lr-rule-a",
			EvidenceIDs:     []string{"ev-only-a", "ev-shared"},
			TextFingerprint: "Keep greenhouse vents closed overnight during frost",
			MarkedBy:        "ledger_retire",
			MarkedAt:        "2026-12-02",
			Reason:          "retired",
		})
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef:       "lr-rule-b",
			EvidenceIDs:     []string{"ev-only-b", "ev-shared"},
			TextFingerprint: "Log soil thermometer readings every Sunday morning",
			MarkedBy:        "ledger_retire",
			MarkedAt:        "2026-12-02",
			Reason:          "retired",
		})
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger tombstones: %v", err)
	}
	ptCopy, err := portrait.LoadExisting(a.c.St.Dir)
	if err != nil || ptCopy == nil {
		t.Fatalf("load portrait: %v", err)
	}
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       "lr-rule-a",
		EvidenceIDs:     []string{"ev-only-a", "ev-shared"},
		TextFingerprint: "Keep greenhouse vents closed overnight during frost",
		MarkedBy:        "ledger_retire",
		MarkedAt:        "2026-12-02T09:00:00Z",
		Reason:          "ledger_retired",
	})
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       "lr-rule-b",
		EvidenceIDs:     []string{"ev-only-b", "ev-shared"},
		TextFingerprint: "Log soil thermometer readings every Sunday morning",
		MarkedBy:        "ledger_retire",
		MarkedAt:        "2026-12-02T09:00:00Z",
		Reason:          "ledger_retired",
	})
	if err := portrait.Save(a.c.St.Dir, ptCopy); err != nil {
		t.Fatalf("save portrait tombstones: %v", err)
	}
	a.setPortrait(ptCopy)

	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "pt:" + claimIDA}, "portrait:confirm:"+claimIDA, nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("portrait:confirm:%s failed: handled=%v err=%v", claimIDA, handled, err)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if ls.IsRuleTombstoned(ls.Rules["lr-rule-a"]) {
		t.Fatalf("confirming claim A did not clear lr-rule-a ledger tombstone: %+v", ls.RejectedLineages)
	}
	if !ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]) {
		t.Fatalf("confirming claim A wiped unrelated lr-rule-b ledger tombstone! remaining=%+v", ls.RejectedLineages)
	}
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A was not confirmed: ok=%v cl=%+v", ok, cl)
	}
	if ptAfter.IsLineageTombstoned("lr-rule-a", []string{"ev-only-a", "ev-shared"}, "Close vents in frost") {
		t.Fatalf("confirming claim A did not clear lr-rule-a portrait tombstone: %+v", ptAfter.RejectedLineages)
	}
	if !ptAfter.IsLineageTombstoned("lr-rule-b", []string{"ev-only-b"}, "Log soil temp weekly") {
		t.Fatalf("confirming claim A wiped unrelated lr-rule-b portrait tombstone! remaining=%+v", ptAfter.RejectedLineages)
	}
}

func TestLedgerRetireAndUndoViaPageActionRoundTrip(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	// 1. Retire lr-rule-a via UI action.
	res, next := act(t, a, page{Tab: tabStart, Open: "lr:lr-rule-a"}, "ledger:retire:lr-rule-a", nil, "en")
	if !strings.Contains(res.Toast, "retired") || next.Open != "ledger" {
		t.Fatalf("ledger:retire response: toast=%q next=%+v", res.Toast, next)
	}
	waitWarmMemoryPool(t, a)

	// 2. Verify lr-rule-a is absent from memoryPage while retired (anti-vacuity before undo).
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()
	mpRetired, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage while retired: %v", err)
	}
	for _, it := range mpRetired.Entries {
		if it.ID == "lr-rule-a" {
			t.Fatalf("retired lr-rule-a still exported in memoryPage: %+v", it)
		}
	}

	// 3. Verify persisted operation ID on disk via fresh ledger.Open.
	diskLed, err := ledger.Open(a.c.St.Dir)
	if err != nil {
		t.Fatalf("reopen ledger: %v", err)
	}
	ops := diskLed.Snapshot().RecentUndoableRetirementOps(5)
	if len(ops) != 1 || ops[0].TargetRuleID != "lr-rule-a" || len(ops[0].Rules) != 1 || len(ops[0].Claims) != 1 {
		t.Fatalf("persisted undoable ops = %+v", ops)
	}
	opID := ops[0].ID

	// 3. Render ledger overview & retired rule detail in both locales, asserting wire.CheckView and undo button.
	for _, locale := range []string{"zh-Hans", "en"} {
		vList, rawList := render(t, a, page{Tab: tabStart, Open: "ledger"}, locale)
		if err := wire.CheckView(vList); err != nil {
			t.Fatalf("ledger view (%s) failed CheckView: %v", locale, err)
		}
		if !strings.Contains(rawList, "ledger:undo:"+opID) {
			t.Fatalf("ledger view (%s) missing undo button for %s: %s", locale, opID, rawList)
		}
		vDetail, rawDetail := render(t, a, page{Tab: tabStart, Open: "lr:lr-rule-a"}, locale)
		if err := wire.CheckView(vDetail); err != nil {
			t.Fatalf("retired rule detail (%s) failed CheckView: %v", locale, err)
		}
		if !strings.Contains(rawDetail, "ledger:undo:"+opID) {
			t.Fatalf("retired rule detail (%s) missing undo button for %s: %s", locale, opID, rawDetail)
		}
	}

	// 4. Undo by exact operation ID via UI action.
	undoRes, _ := act(t, a, page{Tab: tabStart, Open: "ledger"}, "ledger:undo:"+opID, nil, "en")
	if !strings.Contains(undoRes.Toast, "restored 2") {
		t.Fatalf("ledger:undo toast = %q, want restored 2", undoRes.Toast)
	}
	waitWarmMemoryPool(t, a)

	lsAfter := a.ledgerSnapshot()
	if lsAfter.Rules["lr-rule-a"].Status != ledger.StatusActive || lsAfter.IsRuleTombstoned(lsAfter.Rules["lr-rule-a"]) {
		t.Fatalf("lr-rule-a not restored cleanly: %+v tombstones=%+v", lsAfter.Rules["lr-rule-a"], lsAfter.RejectedLineages)
	}
	if lsAfter.Rules["lr-rule-b"].Status != ledger.StatusActive {
		t.Fatalf("lr-rule-b altered: %+v", lsAfter.Rules["lr-rule-b"])
	}
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A not restored cleanly: ok=%v cl=%+v", ok, cl)
	}

	// Verify restored lr-rule-a is back in memory.entries export.
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()
	mp, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage after undo: %v", err)
	}
	foundA := false
	for _, it := range mp.Entries {
		if it.ID == "lr-rule-a" {
			foundA = true
			break
		}
	}
	if !foundA {
		t.Fatalf("restored lr-rule-a missing from memoryPage after undo: %+v", mp.Entries)
	}
	// Verify undo button is removed from the ledger view after undo completes.
	_, rawAfterUndo := render(t, a, page{Tab: tabStart, Open: "ledger"}, "en")
	if strings.Contains(rawAfterUndo, "ledger:undo:"+opID) {
		t.Fatalf("ledger view still shows already-undone op %s: %s", opID, rawAfterUndo)
	}

	// 5. Repeat undo via UI action must be strictly idempotent.
	revBefore := a.ledgerSnapshot().Rules["lr-rule-a"].Revision
	repeatRes, _ := act(t, a, page{Tab: tabStart, Open: "ledger"}, "ledger:undo:"+opID, nil, "en")
	if !strings.Contains(repeatRes.Toast, "already undone") {
		t.Fatalf("repeat undo toast = %q, want already undone", repeatRes.Toast)
	}
	if gotRev := a.ledgerSnapshot().Rules["lr-rule-a"].Revision; gotRev != revBefore {
		t.Fatalf("repeat undo mutated rule revision: before=%d after=%d", revBefore, gotRev)
	}
}

func TestPortraitRejectAndUndoRestoresRuleCounterAndClaim(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	// Reject claim A -> retires lr-rule-a with counter sighting, leaves lr-rule-b active.
	res, _ := act(t, a, page{Tab: tabStart, Open: "pt:" + claimIDA}, "portrait:reject:"+claimIDA, nil, "en")
	if !strings.Contains(res.Toast, "Removed") {
		t.Fatalf("portrait:reject toast = %q", res.Toast)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if ls.Rules["lr-rule-a"].Status != ledger.StatusRetired || ls.Rules["lr-rule-a"].CounterCount != 1 {
		t.Fatalf("lr-rule-a after portrait:reject: status=%q counters=%d", ls.Rules["lr-rule-a"].Status, ls.Rules["lr-rule-a"].CounterCount)
	}
	if ls.Rules["lr-rule-b"].Status != ledger.StatusActive || ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]) {
		t.Fatalf("lr-rule-b collaterally affected by portrait:reject: status=%q tombstoned=%v",
			ls.Rules["lr-rule-b"].Status, ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]))
	}

	ops := ls.RecentUndoableRetirementOps(5)
	if len(ops) != 1 || ops[0].Kind != ledger.RetireOpPortraitReject {
		t.Fatalf("expected 1 portrait_reject op, got %+v", ops)
	}

	// Undo via portrait:undo:<opID> -> restores BOTH portrait claim and ledger rule (with 0 counters).
	undoRes, _ := act(t, a, page{Tab: tabStart, Open: "portrait"}, "portrait:undo:"+ops[0].ID, nil, "en")
	if !strings.Contains(undoRes.Toast, "restored 2") {
		t.Fatalf("portrait:undo toast = %q", undoRes.Toast)
	}
	waitWarmMemoryPool(t, a)

	lsAfter := a.ledgerSnapshot()
	ra := lsAfter.Rules["lr-rule-a"]
	if ra.Status != ledger.StatusActive || ra.CounterCount != 0 || len(ra.CounterIDs) != 0 || lsAfter.IsRuleTombstoned(ra) {
		t.Fatalf("lr-rule-a not cleanly restored from portrait reject: %+v", ra)
	}
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A not restored: ok=%v cl=%+v", ok, cl)
	}
}

func TestPortraitRejectConfirmedHardIsolationUndoRestoresClaimOnly(t *testing.T) {
	a := newV06PR2App(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-hard-1"] = &ledger.LedgerRule{
			ID: "lr-hard-1", Kind: ledger.KindRule, Scope: "global",
			Text: "Lock the tool shed latch before dusk", Status: ledger.StatusHard,
			Origin: ledger.OriginSeedConfirmed, ConfirmedBy: "seed", HardReason: ledger.HardSeedHard,
			EvidenceIDs: []string{"ev-hard-1"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	pt := portraitWithClaimFixture(t, "pt-hard-1", "lr-hard-1", "Lock the tool shed latch before dusk", "ev-hard-1")
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	res, _ := act(t, a, page{Tab: tabStart, Open: "pt:pt-hard-1"}, "portrait:reject:pt-hard-1", nil, "en")
	if !strings.Contains(res.Toast, "confirmed required rule") {
		t.Fatalf("toast = %q", res.Toast)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if ls.Rules["lr-hard-1"].Status != ledger.StatusHard || len(ls.RejectedLineages) != 0 {
		t.Fatalf("hard rule or ledger tombstones mutated: status=%q tombstones=%+v", ls.Rules["lr-hard-1"].Status, ls.RejectedLineages)
	}
	ops := ls.RecentUndoableRetirementOps(5)
	if len(ops) != 1 || len(ops[0].Rules) != 0 || len(ops[0].Claims) != 1 {
		t.Fatalf("isolated hard op record unexpected: %+v", ops)
	}

	undoRes, err := a.undoRetirementOperation(context.Background(), ops[0].ID)
	if err != nil {
		t.Fatalf("undo isolated portrait reject: %v", err)
	}
	if !slices.Equal(undoRes.RestoredClaims, []string{"pt-hard-1"}) || len(undoRes.Conflicts) != 0 {
		t.Fatalf("unexpected undo result: %+v", undoRes)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim("pt-hard-1"); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("pt-hard-1 not restored: ok=%v cl=%+v", ok, cl)
	}
	if a.ledgerSnapshot().Rules["lr-hard-1"].Status != ledger.StatusHard {
		t.Fatal("confirmed hard rule status altered by portrait undo")
	}
}

func TestConflictRetireCrossStoreUndoPreservesSubsequentIndependentActions(t *testing.T) {
	a := newV06PR2App(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		for _, spec := range []struct {
			id, text string
			ev       []string
		}{
			{"lr-winner", "Summarize changes in bullet points first", []string{"ev-win"}},
			{"lr-loser-a", "Summarize changes in prose paragraphs first", []string{"ev-shared", "ev-la"}},
			{"lr-loser-b", "Start every answer with a long preamble", []string{"ev-shared", "ev-lb"}},
			{"lr-loser-c", "Include raw debug logs in every summary", []string{"ev-shared", "ev-lc"}},
			{"lr-unrelated", "Keep watering charts sorted by bed number", []string{"ev-shared", "ev-unrel"}},
		} {
			ls.Rules[spec.id] = &ledger.LedgerRule{
				ID: spec.id, Kind: ledger.KindGuardrail, Scope: "global", Text: spec.text,
				Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user",
				GuardrailExempt: true,
				EvidenceIDs:     spec.ev, EvidenceCount: len(spec.ev),
				FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
			}
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	seedBackingOwnerQuoteEntries(a, map[string]string{
		"ev-la":    "Summarize changes in prose paragraphs first",
		"ev-lb":    "Start every answer with a long preamble",
		"ev-lc":    "Include raw debug logs in every summary",
		"ev-unrel": "Keep watering charts sorted by bed number",
	})
	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	sec, _ := pt.Section(entry.PortraitDimGuardrails)
	claimLoserA := portrait.ClaimID(entry.PortraitDimGuardrails, "Summarize changes in prose paragraphs first")
	claimLoserB := portrait.ClaimID(entry.PortraitDimGuardrails, "Start every answer with a long preamble")
	claimLoserC := portrait.ClaimID(entry.PortraitDimGuardrails, "Include raw debug logs in every summary")
	claimUnrelated := portrait.ClaimID(entry.PortraitDimGuardrails, "Keep watering charts sorted by bed number")
	for _, spec := range []struct {
		cid, rid, text string
		ev             []string
	}{
		{claimLoserA, "lr-loser-a", "Summarize changes in prose paragraphs first", []string{"lr-loser-a", "ev-shared", "ev-la"}},
		{claimLoserB, "lr-loser-b", "Start every answer with a long preamble", []string{"lr-loser-b", "ev-shared", "ev-lb"}},
		{claimLoserC, "lr-loser-c", "Include raw debug logs in every summary", []string{"lr-loser-c", "ev-shared", "ev-lc"}},
		{claimUnrelated, "lr-unrelated", "Keep watering charts sorted by bed number", []string{"lr-unrelated", "ev-shared", "ev-unrel"}},
	} {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: spec.cid, Dimension: entry.PortraitDimGuardrails, Text: spec.text,
			Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceLedgerSynced,
			Confidence: portrait.ConfidenceHigh, GuardrailExempt: true,
			LedgerRef: spec.rid, EvidenceIDs: spec.ev, UpdatedAt: "2026-12-01T08:00:00Z",
		})
	}
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	// 1. Run conflict retirement retiring losers a, b, c with winner lr-winner.
	op, err := a.retireConflictRulesOp("lr-winner", []string{"lr-loser-a", "lr-loser-b", "lr-loser-c"}, "conflict_retire", "preference_override")
	if err != nil {
		t.Fatalf("retireConflictRulesOp: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// Unrelated sibling sharing ev-shared must stay active/confirmed and untombstoned.
	if ls := a.ledgerSnapshot(); ls.Rules["lr-unrelated"].Status != ledger.StatusActive || ls.IsRuleTombstoned(ls.Rules["lr-unrelated"]) {
		t.Fatalf("unrelated rule collaterally affected: status=%q tombstoned=%v", ls.Rules["lr-unrelated"].Status, ls.IsRuleTombstoned(ls.Rules["lr-unrelated"]))
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim(claimUnrelated); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("unrelated claim collaterally rejected: ok=%v cl=%+v", ok, cl)
	}

	// 2. Subsequent independent actions before undo:
	//    - lr-loser-b deleted from ledger + claimLoserB edited by user
	//    - lr-loser-c explicitly re-retired via ledger:retire:lr-loser-c
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		delete(ls.Rules, "lr-loser-b")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "pt:" + claimLoserB}, "portrait:edit:"+claimLoserB, map[string]string{"text": "User custom edited wording for b"}, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:edit claimLoserB: handled=%v err=%v", handled, err)
	}
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "lr:lr-loser-c"}, "ledger:retire:lr-loser-c", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("second ledger:retire lr-loser-c: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	// 3. Undo conflict op via UI action.
	actRes, _ := act(t, a, page{Tab: tabStart, Open: "ledger"}, "ledger:undo:"+op.ID, nil, "en")
	if !strings.Contains(actRes.Toast, "skipped") {
		t.Fatalf("expected partial undo toast mentioning skipped conflicts, got %q", actRes.Toast)
	}
	waitWarmMemoryPool(t, a)

	lsAfter := a.ledgerSnapshot()
	// Restored: lr-loser-a (active) and lr-winner (SupersedesRuleID cleared).
	if lsAfter.Rules["lr-loser-a"].Status != ledger.StatusActive || lsAfter.IsRuleTombstoned(lsAfter.Rules["lr-loser-a"]) {
		t.Fatalf("lr-loser-a not restored cleanly: %+v", lsAfter.Rules["lr-loser-a"])
	}
	if lsAfter.Rules["lr-winner"].SupersedesRuleID != "" {
		t.Fatalf("lr-winner SupersedesRuleID not reverted: %q", lsAfter.Rules["lr-winner"].SupersedesRuleID)
	}
	// Preserved conflicts: lr-loser-b stays deleted, lr-loser-c stays retired & tombstoned.
	if lsAfter.Rules["lr-loser-b"] != nil {
		t.Fatalf("deleted lr-loser-b was recreated: %+v", lsAfter.Rules["lr-loser-b"])
	}
	if lsAfter.Rules["lr-loser-c"].Status != ledger.StatusRetired || !lsAfter.IsRuleTombstoned(lsAfter.Rules["lr-loser-c"]) {
		t.Fatalf("re-retired lr-loser-c was wrongly revived: status=%q tombstoned=%v",
			lsAfter.Rules["lr-loser-c"].Status, lsAfter.IsRuleTombstoned(lsAfter.Rules["lr-loser-c"]))
	}
	// Portrait claims: claimLoserA restored, claimLoserB keeps user edit, claimLoserC stays rejected.
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(claimLoserA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claimLoserA not restored: ok=%v cl=%+v", ok, cl)
	}
	if cl, ok := ptAfter.FindClaim(claimLoserB); !ok || cl.Status != entry.PortraitStatusConfirmed || cl.Shown() != "User custom edited wording for b" {
		t.Fatalf("claimLoserB subsequent edit was overwritten: ok=%v cl=%+v", ok, cl)
	}
	if cl, ok := ptAfter.FindClaim(claimLoserC); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("claimLoserC linked to re-retired rule was wrongly revived: ok=%v cl=%+v", ok, cl)
	}
	// Unrelated rule and claim remain untouched throughout.
	if lsAfter.Rules["lr-unrelated"].Status != ledger.StatusActive || lsAfter.IsRuleTombstoned(lsAfter.Rules["lr-unrelated"]) {
		t.Fatalf("lr-unrelated disturbed after undo: %+v", lsAfter.Rules["lr-unrelated"])
	}
	if cl, ok := ptAfter.FindClaim(claimUnrelated); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claimUnrelated disturbed after undo: ok=%v cl=%+v", ok, cl)
	}
}

func TestConcurrentRetirementAndDuplicateUndoIdempotency(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, claimIDB := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)
	// Publish snapshot so warmMemoryPoolAsync executes concurrently with racing retire/undo goroutines under -race.
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	opA, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// 16 goroutines race to undo the exact same opID concurrently while another goroutine retires lr-rule-b.
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]ledger.UndoSummary, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = a.undoRetirementOperation(context.Background(), opA.ID)
		}()
	}
	var opB ledger.RetirementOperation
	var errB error
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		opB, errB = a.retireLedgerRuleOp("lr-rule-b", trOf("en", "en"))
	}()

	close(start)
	wg.Wait()
	waitWarmMemoryPool(t, a)

	if errB != nil || opB.ID == "" {
		t.Fatalf("concurrent retire lr-rule-b failed: op=%+v err=%v", opB, errB)
	}
	firstApplied := 0
	alreadyUndone := 0
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d undo error: %v", i, errs[i])
		}
		if results[i].AlreadyUndone {
			alreadyUndone++
		} else {
			firstApplied++
		}
	}
	if firstApplied != 1 || alreadyUndone != workers-1 {
		t.Fatalf("concurrent duplicate undo counts: firstApplied=%d alreadyUndone=%d, want 1 and %d",
			firstApplied, alreadyUndone, workers-1)
	}

	// Verify durable disk integrity and exact isolation after concurrent race.
	diskLed, err := ledger.LoadState(a.c.St.Dir)
	if err != nil {
		t.Fatalf("reload ledger after concurrent race: %v", err)
	}
	if diskLed.Rules["lr-rule-a"].Status != ledger.StatusActive || diskLed.IsRuleTombstoned(diskLed.Rules["lr-rule-a"]) {
		t.Fatalf("lr-rule-a final disk state invalid: status=%q tombstoned=%v",
			diskLed.Rules["lr-rule-a"].Status, diskLed.IsRuleTombstoned(diskLed.Rules["lr-rule-a"]))
	}
	if diskLed.Rules["lr-rule-b"].Status != ledger.StatusRetired || !diskLed.IsRuleTombstoned(diskLed.Rules["lr-rule-b"]) {
		t.Fatalf("lr-rule-b final disk state invalid: status=%q tombstoned=%v",
			diskLed.Rules["lr-rule-b"].Status, diskLed.IsRuleTombstoned(diskLed.Rules["lr-rule-b"]))
	}
	diskPt, err := portrait.LoadExisting(a.c.St.Dir)
	if err != nil || diskPt == nil {
		t.Fatalf("reload portrait after concurrent race: %v", err)
	}
	if cl, ok := diskPt.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A disk state invalid: ok=%v cl=%+v", ok, cl)
	}
	if cl, ok := diskPt.FindClaim(claimIDB); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("claim B disk state invalid: ok=%v cl=%+v", ok, cl)
	}
}

func TestLegacyNoOpIDRuleRestoreAndUnknownUndoError(t *testing.T) {
	a := newV06PR2App(t)
	// Seed legacy on-disk ledger JSON with zero operation records and shared evidence.
	legacyLed := map[string]any{
		"version": 1,
		"rules": map[string]any{
			"lr-old-a": map[string]any{
				"id": "lr-old-a", "kind": "rule", "scope": "global",
				"text": "Water ferns at sunrise", "status": "retired", "origin": "user_authored",
				"evidence_ids": []string{"ev-shared", "ev-old-a"}, "evidence_count": 2,
				"first_seen": "2026-11-01", "last_evidence_at": "2026-11-01",
			},
			"lr-old-b": map[string]any{
				"id": "lr-old-b", "kind": "rule", "scope": "global",
				"text": "Repot orchids every spring", "status": "retired", "origin": "user_authored",
				"evidence_ids": []string{"ev-shared", "ev-old-b"}, "evidence_count": 2,
				"first_seen": "2026-11-01", "last_evidence_at": "2026-11-01",
			},
		},
		"rejected_lineages": []map[string]any{
			{"ledger_ref": "lr-old-a", "evidence_ids": []string{"ev-old-a", "ev-shared"}, "marked_by": "ledger_retire", "marked_at": "2026-11-05"},
			{"ledger_ref": "lr-old-b", "evidence_ids": []string{"ev-old-b", "ev-shared"}, "marked_by": "ledger_retire", "marked_at": "2026-11-05"},
		},
	}
	raw, _ := json.Marshal(legacyLed)
	parsed, err := ledger.ParseState(raw)
	if err != nil {
		t.Fatalf("ParseState: %v", err)
	}
	if err := ledger.SaveState(a.c.St.Dir, parsed); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	_ = a.led.Reload()

	// Unknown operation ID returns typed error cleanly.
	if _, err := a.undoRetirementOperation(context.Background(), "rop-does-not-exist"); !errors.Is(err, ledger.ErrRetirementOpNotFound) {
		t.Fatalf("unknown op undo err = %v, want ErrRetirementOpNotFound", err)
	}

	// Legacy retired rule detail page renders cleanly with Restore action in both locales.
	for _, locale := range []string{"zh-Hans", "en"} {
		v, rawView := render(t, a, page{Tab: tabStart, Open: "lr:lr-old-a"}, locale)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("legacy retired rule view (%s) failed CheckView: %v", locale, err)
		}
		if !strings.Contains(rawView, "ledger:confirm:lr-old-a") {
			t.Fatalf("legacy retired rule view (%s) missing restore button: %s", locale, rawView)
		}
	}

	// Promote legacy retired lr-old-a -> succeeds without clearing lr-old-b's tombstone.
	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "lr:lr-old-a"}, "ledger:promote:lr-old-a", nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("ledger:promote legacy retired lr-old-a failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if ls.Rules["lr-old-a"].Status != ledger.StatusHard || ls.IsRuleTombstoned(ls.Rules["lr-old-a"]) {
		t.Fatalf("lr-old-a not restored to hard cleanly: status=%q tombstoned=%v", ls.Rules["lr-old-a"].Status, ls.IsRuleTombstoned(ls.Rules["lr-old-a"]))
	}
	if ls.Rules["lr-old-b"].Status != ledger.StatusRetired || !ls.IsRuleTombstoned(ls.Rules["lr-old-b"]) {
		t.Fatalf("lr-old-b tombstone lost after legacy restore of lr-old-a: status=%q tombstoned=%v tombstones=%+v",
			ls.Rules["lr-old-b"].Status, ls.IsRuleTombstoned(ls.Rules["lr-old-b"]), ls.RejectedLineages)
	}
}

func TestSharedEvidencePortraitEditDoesNotClearOtherRuleTombstone(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusRetired, ledger.StatusRetired, entry.PortraitStatusRejected, entry.PortraitStatusRejected)

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef: "lr-rule-a", EvidenceIDs: []string{"ev-only-a", "ev-shared"},
			TextFingerprint: "Keep greenhouse vents closed overnight during frost",
			MarkedBy:        "ledger_retire", MarkedAt: "2026-12-02", Reason: "retired",
		})
		ls.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef: "lr-rule-b", EvidenceIDs: []string{"ev-only-b", "ev-shared"},
			TextFingerprint: "Log soil thermometer readings every Sunday morning",
			MarkedBy:        "ledger_retire", MarkedAt: "2026-12-02", Reason: "retired",
		})
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	ptCopy, err := portrait.LoadExisting(a.c.St.Dir)
	if err != nil || ptCopy == nil {
		t.Fatalf("load portrait: %v", err)
	}
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-rule-a", EvidenceIDs: []string{"ev-only-a", "ev-shared"},
		TextFingerprint: "Keep greenhouse vents closed overnight during frost",
		MarkedBy:        "ledger_retire", MarkedAt: "2026-12-02T09:00:00Z", Reason: "ledger_retired",
	})
	ptCopy.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-rule-b", EvidenceIDs: []string{"ev-only-b", "ev-shared"},
		TextFingerprint: "Log soil thermometer readings every Sunday morning",
		MarkedBy:        "ledger_retire", MarkedAt: "2026-12-02T09:00:00Z", Reason: "ledger_retired",
	})
	if err := portrait.Save(a.c.St.Dir, ptCopy); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(ptCopy)

	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "pt:" + claimIDA}, "portrait:edit:"+claimIDA,
		map[string]string{"text": "User refined wording for vents in frost"}, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("portrait:edit:%s failed: handled=%v err=%v", claimIDA, handled, err)
	}
	waitWarmMemoryPool(t, a)

	ls := a.ledgerSnapshot()
	if ls.IsRuleTombstoned(ls.Rules["lr-rule-a"]) {
		t.Fatalf("portrait:edit did not clear lr-rule-a ledger tombstone: %+v", ls.RejectedLineages)
	}
	if !ls.IsRuleTombstoned(ls.Rules["lr-rule-b"]) {
		t.Fatalf("portrait:edit wiped lr-rule-b ledger tombstone: %+v", ls.RejectedLineages)
	}
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed || cl.Shown() != "User refined wording for vents in frost" {
		t.Fatalf("claim A edit not saved: ok=%v cl=%+v", ok, cl)
	}
	if !ptAfter.IsLineageTombstoned("lr-rule-b", []string{"ev-only-b"}, "Log soil temp weekly") {
		t.Fatalf("portrait:edit wiped lr-rule-b portrait tombstone: %+v", ptAfter.RejectedLineages)
	}
}

func TestPortraitRefreshPreservesOpScopedIsolationAndAllowsUndo(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, claimIDB := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// Trigger portrait:refresh explicitly after retirement.
	_, handled, err := a.v4Action(context.Background(), &page{Tab: tabStart, Open: "portrait"}, "portrait:refresh", nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("portrait:refresh failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	// Sibling rule and portrait claim sharing ev-shared must remain unaffected after rebuild.
	ptMid := a.portraitLoadedSnapshot()
	if clB, ok := ptMid.FindClaim(claimIDB); !ok || clB.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("portrait:refresh collaterally rejected claim B: ok=%v cl=%+v", ok, clB)
	}
	if clA, ok := ptMid.FindClaim(claimIDA); !ok || clA.Status != entry.PortraitStatusRejected {
		t.Fatalf("portrait:refresh dropped op-tracked rejected claim A: ok=%v cl=%+v", ok, clA)
	}
	// Undo must cleanly restore BOTH lr-rule-a and claim A with 0 conflicts!
	undoRes, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo after portrait:refresh failed: %v", err)
	}
	if len(undoRes.Conflicts) != 0 || !slices.Equal(undoRes.RestoredRules, []string{"lr-rule-a"}) || !slices.Equal(undoRes.RestoredClaims, []string{claimIDA}) {
		t.Fatalf("undo after portrait:refresh had unexpected conflicts/restores: %+v", undoRes)
	}
	if a.ledgerSnapshot().Rules["lr-rule-a"].Status != ledger.StatusActive {
		t.Fatal("lr-rule-a not restored to active")
	}
	if clA, ok := a.portraitLoadedSnapshot().FindClaim(claimIDA); !ok || clA.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A not restored to confirmed: ok=%v cl=%+v", ok, clA)
	}
}

func TestPortraitClaimDeletedBeforeUndoDoesNotGhostRestoredRule(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	if len(op.Claims) == 0 {
		t.Fatalf("expected op to capture at least one portrait claim: %+v", op)
	}
	opClaimIDs := map[string]bool{}
	for _, c := range op.Claims {
		opClaimIDs[c.ClaimID] = true
	}
	if !opClaimIDs[claimIDA] {
		t.Fatalf("expected op.Claims to include %s: %+v", claimIDA, op.Claims)
	}

	// Delete every portrait claim captured by op directly from portrait.json before undo.
	if err := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
		for i := range pt.Sections {
			pt.Sections[i].Claims = slices.DeleteFunc(pt.Sections[i].Claims, func(cl portrait.PortraitClaim) bool {
				return opClaimIDs[cl.ID]
			})
		}
		return true, nil
	}); err != nil {
		t.Fatalf("delete op claims: %v", err)
	}
	waitWarmMemoryPool(t, a)

	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo with deleted claim: %v", err)
	}
	if !slices.Equal(res.RestoredRules, []string{"lr-rule-a"}) || len(res.RestoredClaims) != 0 ||
		len(res.Conflicts) != len(op.Claims) {
		t.Fatalf("unexpected undo result when portrait claims deleted: %+v", res)
	}
	for _, c := range res.Conflicts {
		if c.Kind != "claim" || c.Reason != ledger.ConflictDeleted || !opClaimIDs[c.ID] {
			t.Fatalf("unexpected conflict when portrait claims deleted: %+v", c)
		}
	}
	// Restored lr-rule-a must NOT be ghosted by a stale portrait tombstone in sharedRejectedLineages or memoryPage.
	for _, ts := range a.sharedRejectedLineages() {
		if ts.LedgerRef == "lr-rule-a" {
			t.Fatalf("stale portrait tombstone ghosts restored lr-rule-a: %+v", ts)
		}
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()
	mp, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	foundA := false
	for _, it := range mp.Entries {
		if it.ID == "lr-rule-a" {
			foundA = true
			break
		}
	}
	if !foundA {
		t.Fatalf("restored lr-rule-a ghosted from memoryPage after deleted portrait claim: %+v", mp.Entries)
	}
}

func TestMultiLoserConflictRetireSharedUnlinkedClaimUndo(t *testing.T) {
	a := newV06PR2App(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-win"] = &ledger.LedgerRule{
			ID: "lr-win", Kind: ledger.KindGuardrail, Scope: "global", Text: "Winner guardrail",
			Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user",
			GuardrailExempt: true, EvidenceIDs: []string{"ev-win"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		ls.Rules["lr-l1"] = &ledger.LedgerRule{
			ID: "lr-l1", Kind: ledger.KindGuardrail, Scope: "global", Text: "Loser one",
			Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user",
			GuardrailExempt: true, EvidenceIDs: []string{"ev-l1"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		ls.Rules["lr-l2"] = &ledger.LedgerRule{
			ID: "lr-l2", Kind: ledger.KindGuardrail, Scope: "global", Text: "Loser two",
			Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user",
			GuardrailExempt: true, EvidenceIDs: []string{"ev-l2"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	sec, _ := pt.Section(entry.PortraitDimGuardrails)
	// Unlinked portrait claim carrying evidence from BOTH losers.
	sec.Claims = append(sec.Claims, portrait.PortraitClaim{
		ID: "pt-shared-unlinked", Dimension: entry.PortraitDimGuardrails, Text: "Merged claim from both losers",
		Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement,
		Confidence: portrait.ConfidenceHigh, GuardrailExempt: true,
		EvidenceIDs: []string{"ev-l1", "ev-l2"}, UpdatedAt: "2026-12-01T08:00:00Z",
	})
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	op, err := a.retireConflictRulesOp("lr-win", []string{"lr-l1", "lr-l2"}, "conflict_retire", "merged_preference")
	if err != nil {
		t.Fatalf("retireConflictRulesOp: %v", err)
	}
	if len(op.Claims) != 1 {
		t.Fatalf("expected unlinked claim recorded once in op.Claims, got %d: %+v", len(op.Claims), op.Claims)
	}
	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo conflict op: %v", err)
	}
	if len(res.Conflicts) != 0 || !slices.Equal(res.RestoredClaims, []string{"pt-shared-unlinked"}) {
		t.Fatalf("multi-loser conflict undo failed on shared unlinked claim: %+v", res)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim("pt-shared-unlinked"); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("pt-shared-unlinked not restored to confirmed: ok=%v cl=%+v", ok, cl)
	}
}

func TestMergedLedgerRefPortraitRejectAndUndo(t *testing.T) {
	a := newV06PR2App(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-old"] = &ledger.LedgerRule{
			ID: "lr-old", Kind: ledger.KindGuardrail, Scope: "global", Text: "Old merged rule",
			Status: ledger.StatusRetired, MergedInto: "lr-canon",
			EvidenceIDs: []string{"ev-m1"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		ls.Rules["lr-canon"] = &ledger.LedgerRule{
			ID: "lr-canon", Kind: ledger.KindGuardrail, Scope: "global", Text: "Canonical rule",
			Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user",
			GuardrailExempt: true, EvidenceIDs: []string{"ev-m1"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Portrait claim still holds legacy LedgerRef lr-old.
	pt := portraitWithClaimFixture(t, "pt-merged", "lr-old", "Canonical rule", "ev-m1")
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	op, _, err := a.rejectPortraitClaimOp("pt-merged", trOf("en", "en"))
	if err != nil {
		t.Fatalf("rejectPortraitClaimOp: %v", err)
	}
	if op.TargetRuleID != "lr-canon" || len(op.Claims) != 1 || op.Claims[0].LedgerRef != "lr-canon" {
		t.Fatalf("expected canonical LedgerRef lr-canon on op and claim, got %+v", op)
	}
	// Independently delete canonical rule before undo.
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		delete(ls.Rules, "lr-canon")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo merged-ref reject: %v", err)
	}
	if len(res.RestoredClaims) != 0 {
		t.Fatalf("portrait claim restored despite deleted canonical rule: %+v", res)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim("pt-merged"); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("pt-merged should remain rejected after canonical rule deletion: ok=%v cl=%+v", ok, cl)
	}
}

func TestUntargetedPortraitRejectAndUndo(t *testing.T) {
	a := newV06PR2App(t)
	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	sec, _ := pt.Section(entry.PortraitDimValuesBeliefs)
	sec.Claims = append(sec.Claims, portrait.PortraitClaim{
		ID: "pt-unlinked-1", Dimension: entry.PortraitDimValuesBeliefs,
		Text:   "Prefer handwritten garden journals over spreadsheets",
		Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceSelfStatement,
		Confidence: portrait.ConfidenceHigh, EvidenceIDs: []string{"ev-unlinked-1"},
		UpdatedAt: "2026-12-01T08:00:00Z",
	})
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	op, isolated, err := a.rejectPortraitClaimOp("pt-unlinked-1", trOf("en", "en"))
	if err != nil || isolated || op.ID == "" {
		t.Fatalf("reject untargeted claim: op=%+v isolated=%v err=%v", op, isolated, err)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim("pt-unlinked-1"); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("unlinked claim not rejected: ok=%v cl=%+v", ok, cl)
	}
	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo untargeted portrait reject: %v", err)
	}
	if !slices.Equal(res.RestoredClaims, []string{"pt-unlinked-1"}) || len(res.Conflicts) != 0 {
		t.Fatalf("unexpected untargeted undo result: %+v", res)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim("pt-unlinked-1"); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("unlinked claim not restored: ok=%v cl=%+v", ok, cl)
	}
}

func TestPortraitConfirmOnOpRetiredClaimThenUndoLedgerOp(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// User independently confirms claim A while lr-rule-a remains retired in ledger.
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "pt:" + claimIDA}, "portrait:confirm:"+claimIDA, nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:confirm:%s: handled=%v err=%v", claimIDA, handled, err)
	}
	waitWarmMemoryPool(t, a)

	// Undoing op restores lr-rule-a cleanly while preserving claim A's independent confirmation as a conflict.
	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo op after portrait confirm: %v", err)
	}
	if !slices.Equal(res.RestoredRules, []string{"lr-rule-a"}) || len(res.RestoredClaims) != 0 ||
		len(res.Conflicts) != 1 || res.Conflicts[0].Kind != "claim" || res.Conflicts[0].Reason != ledger.ConflictStatusChanged {
		t.Fatalf("unexpected undo result after independent portrait confirm: %+v", res)
	}
	if a.ledgerSnapshot().Rules["lr-rule-a"].Status != ledger.StatusActive {
		t.Fatal("lr-rule-a not restored")
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A independent confirm not preserved: ok=%v cl=%+v", ok, cl)
	}
}

func TestCrossStoreErrorRecoveryWindowsSafe(t *testing.T) {
	// Scenario 1: Portrait I/O failure during Phase 2 of undo leaves UndoneAt unset so retry completes cleanly.
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// Windows-safe I/O failure injection: replace portrait.json with a directory holding a dummy file.
	ptPath := filepath.Join(a.c.St.Dir, portrait.FileName)
	ptBackup, err := os.ReadFile(ptPath)
	if err != nil {
		t.Fatalf("read portrait.json: %v", err)
	}
	if err := os.Remove(ptPath); err != nil {
		t.Fatalf("remove portrait.json: %v", err)
	}
	if err := os.Mkdir(ptPath, 0o700); err != nil {
		t.Fatalf("mkdir portrait.json trap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ptPath, "lock.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write trap file: %v", err)
	}

	if _, err := a.undoRetirementOperation(context.Background(), op.ID); err == nil {
		t.Fatal("expected error when portrait.json path is blocked by a non-empty directory")
	}
	// Op must NOT be marked fully undone yet, while ledger phase already committed.
	storedMid, ok := a.ledgerSnapshot().FindRetirementOp(op.ID)
	if !ok || storedMid.LedgerUndoneAt == "" || storedMid.UndoneAt != "" {
		t.Fatalf("expected LedgerUndoneAt set and UndoneAt empty after Phase 2 failure: %+v", storedMid)
	}
	if a.ledgerSnapshot().Rules["lr-rule-a"].Status != ledger.StatusActive {
		t.Fatal("Phase 1 ledger restore should already be committed")
	}

	// Clear the I/O trap and restore portrait.json, then retry undo -> completes Phase 2 & 3 idempotently!
	if err := os.RemoveAll(ptPath); err != nil {
		t.Fatalf("remove trap dir: %v", err)
	}
	if err := os.WriteFile(ptPath, ptBackup, 0o600); err != nil {
		t.Fatalf("restore portrait.json: %v", err)
	}
	resRetry, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("retry undo after clearing I/O error failed: %v", err)
	}
	if resRetry.AlreadyUndone || !slices.Equal(resRetry.RestoredRules, []string{"lr-rule-a"}) || !slices.Equal(resRetry.RestoredClaims, []string{claimIDA}) {
		t.Fatalf("retry undo summary mismatch: %+v", resRetry)
	}
	if cl, ok := a.portraitLoadedSnapshot().FindClaim(claimIDA); !ok || cl.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("claim A not restored on retry: ok=%v cl=%+v", ok, cl)
	}
	// Subsequent repeat undo must now report AlreadyUndone.
	resRepeat, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil || !resRepeat.AlreadyUndone {
		t.Fatalf("post-recovery repeat undo = (%+v, %v), want AlreadyUndone", resRepeat, err)
	}
}

func TestLedgerAndPortraitUndoInvalidAndAllConflictViaV4Action(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	for _, action := range []string{"ledger:undo:", "ledger:undo:rop-missing", "portrait:undo:", "portrait:undo:rop-missing"} {
		_, handled, err := a.v4Action(context.Background(), &page{}, action, nil, trOf("en", "en"))
		if !handled || err == nil {
			t.Fatalf("action %q: handled=%v err=%v, want handled=true err!=nil", action, handled, err)
		}
	}

	// All-conflict toast branch (restored == 0 && conflicts > 0) via v4Action.
	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	if _, handled, err := a.v4Action(context.Background(), &page{}, "ledger:edit:lr-rule-a", map[string]string{"text": "Independent edited rule"}, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("ledger:edit failed: handled=%v err=%v", handled, err)
	}
	if _, handled, err := a.v4Action(context.Background(), &page{}, "portrait:edit:"+claimIDA, map[string]string{"text": "Independent edited claim"}, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:edit failed: handled=%v err=%v", handled, err)
	}
	toast, handled, err := a.v4Action(context.Background(), &page{}, "ledger:undo:"+op.ID, nil, trOf("en", "en"))
	if !handled || err != nil {
		t.Fatalf("ledger:undo all-conflict: handled=%v err=%v", handled, err)
	}
	if !strings.Contains(toast, "nothing overwritten") {
		t.Fatalf("all-conflict toast = %q, want nothing overwritten", toast)
	}
}

func TestLedgerRestoreActiveSurvivesPortraitRefreshWithoutReGhosting(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, claimIDB := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	// Retire both rules sharing ev-shared.
	if _, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en")); err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	if _, err := a.retireLedgerRuleOp("lr-rule-b", trOf("en", "en")); err != nil {
		t.Fatalf("retire lr-rule-b: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// Explicitly restore lr-rule-a via ledger:confirm:lr-rule-a ("Restore active").
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "lr:lr-rule-a"}, "ledger:confirm:lr-rule-a", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("ledger:confirm:lr-rule-a failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	// Trigger portrait:refresh and Publish: restored lr-rule-a must NOT be re-tombstoned or re-ghosted,
	// while retired sibling lr-rule-b stays rejected & tombstoned.
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "portrait"}, "portrait:refresh", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:refresh failed: handled=%v err=%v", handled, err)
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()
	waitWarmMemoryPool(t, a)

	ptAfter := a.portraitLoadedSnapshot()
	if clA, ok := ptAfter.FindClaim(claimIDA); !ok || clA.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("restored rule claim A did not stay confirmed after portrait:refresh: ok=%v cl=%+v", ok, clA)
	}
	if clB, ok := ptAfter.FindClaim(claimIDB); !ok || clB.Status != entry.PortraitStatusRejected {
		t.Fatalf("retired sibling claim B was disturbed by restoring A: ok=%v cl=%+v", ok, clB)
	}
	for _, ts := range a.sharedRejectedLineages() {
		if ts.LedgerRef == "lr-rule-a" {
			t.Fatalf("portrait:refresh re-synthesized tombstone ghosting restored lr-rule-a: %+v", ts)
		}
	}
	mp, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	foundA, foundB := false, false
	for _, it := range mp.Entries {
		if it.ID == "lr-rule-a" {
			foundA = true
		}
		if it.ID == "lr-rule-b" {
			foundB = true
		}
	}
	if !foundA || foundB {
		t.Fatalf("memoryPage after restore+refresh: foundA=%v foundB=%v, want true/false", foundA, foundB)
	}
}

func TestPortraitRefreshPreservesUserEditOnRejectedHardClaimForUndo(t *testing.T) {
	a := newV06PR2App(t)
	const ruleText = "Lock the greenhouse shed before sunset"
	claimID := portrait.ClaimID(entry.PortraitDimGuardrails, ruleText)
	seedBackingOwnerQuoteEntries(a, map[string]string{
		"ev-hard-edit": ruleText,
	})
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-hard-edit"] = &ledger.LedgerRule{
			ID: "lr-hard-edit", Kind: ledger.KindGuardrail, Scope: "global",
			Text: ruleText, Status: ledger.StatusHard,
			Origin: ledger.OriginSeedConfirmed, ConfirmedBy: "seed", HardReason: ledger.HardSeedHard,
			GuardrailExempt: true,
			EvidenceIDs:     []string{"ev-hard-edit"}, EvidenceCount: 1,
			FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	pt := portraitWithClaimFixture(t, claimID, "lr-hard-edit", ruleText, "ev-hard-edit")
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	// User edits the claim first, then rejects it (confirmed-hard rule stays live in LedgerItems).
	const editedText = "Always double-check greenhouse shed bolt before sunset"
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "pt:" + claimID}, "portrait:edit:"+claimID, map[string]string{"text": editedText}, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:edit failed: handled=%v err=%v", handled, err)
	}
	op, isolated, err := a.rejectPortraitClaimOp(claimID, trOf("en", "en"))
	if err != nil || !isolated {
		t.Fatalf("rejectPortraitClaimOp: isolated=%v err=%v", isolated, err)
	}
	waitWarmMemoryPool(t, a)

	// Forced portrait:refresh rebuilds cur from the still-live hard rule into seenFromBuild.
	if _, handled, err := a.v4Action(context.Background(), &page{Open: "portrait"}, "portrait:refresh", nil, trOf("en", "en")); !handled || err != nil {
		t.Fatalf("portrait:refresh failed: handled=%v err=%v", handled, err)
	}
	waitWarmMemoryPool(t, a)

	// Undo must still succeed with 0 conflicts and restore the exact user-edited wording.
	undoRes, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("undo after portrait:refresh failed: %v", err)
	}
	if len(undoRes.Conflicts) != 0 || !slices.Equal(undoRes.RestoredClaims, []string{claimID}) {
		t.Fatalf("portrait:refresh corrupted rejected UserEdit snapshot for undo: %+v", undoRes)
	}
	cl, ok := a.portraitLoadedSnapshot().FindClaim(claimID)
	if !ok || cl.Status != entry.PortraitStatusConfirmed || cl.Shown() != editedText {
		t.Fatalf("restored claim lost user edit: ok=%v cl=%+v", ok, cl)
	}
}

func TestCrossStorePhase3FinalizeRetryIdempotency(t *testing.T) {
	a := newV06PR2App(t)
	claimIDA, _ := seedSharedEvidencePair(t, a, ledger.StatusActive, ledger.StatusActive, entry.PortraitStatusConfirmed, entry.PortraitStatusConfirmed)

	op, err := a.retireLedgerRuleOp("lr-rule-a", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-a: %v", err)
	}
	waitWarmMemoryPool(t, a)

	// Execute Phase 1 (ledger) and Phase 2 (portrait) manually, simulating a crash before Phase 3 FinalizePortraitUndo.
	var phase ledger.UndoLedgerPhase
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		var berr error
		phase, berr = ls.BeginLedgerUndo(op.ID, "2026-12-28T07:00:00Z")
		return phase.LedgerMutated, berr
	}); err != nil {
		t.Fatalf("Phase 1 BeginLedgerUndo: %v", err)
	}
	if err := a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
		_, _, changed := pt.UndoClaimsForOp(op.ID, toPortraitClaimOps(phase.Op.Claims), phase.RestoredLiveRules, phase.ConflictedBlockedRules)
		return changed, nil
	}); err != nil {
		t.Fatalf("Phase 2 portrait UndoClaimsForOp: %v", err)
	}

	// Retry full undoRetirementOperation after simulated Phase 3 failure: must recover exact RestoredClaims
	// from portrait receipt with ZERO spurious status_changed conflicts!
	res, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("Phase 3 recovery retry failed: %v", err)
	}
	if res.AlreadyUndone || len(res.Conflicts) != 0 ||
		!slices.Equal(res.RestoredRules, []string{"lr-rule-a"}) ||
		!slices.Equal(res.RestoredClaims, []string{claimIDA}) {
		t.Fatalf("Phase 3 recovery retry produced wrong summary: %+v", res)
	}
	// Repeat undo must now report AlreadyUndone.
	res2, err := a.undoRetirementOperation(context.Background(), op.ID)
	if err != nil || !res2.AlreadyUndone {
		t.Fatalf("post-Phase-3-recovery repeat undo = (%+v, %v), want AlreadyUndone", res2, err)
	}

	// Scenario B: Phase 2 resume after Phase-1-restored rule was deleted before retry must block claim restore.
	opB, err := a.retireLedgerRuleOp("lr-rule-b", trOf("en", "en"))
	if err != nil {
		t.Fatalf("retire lr-rule-b: %v", err)
	}
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		p, berr := ls.BeginLedgerUndo(opB.ID, "2026-12-28T07:01:00Z")
		if berr != nil {
			return false, berr
		}
		delete(ls.Rules, "lr-rule-b")
		return p.LedgerMutated, nil
	}); err != nil {
		t.Fatalf("Phase 1 + subsequent delete: %v", err)
	}
	resB, err := a.undoRetirementOperation(context.Background(), opB.ID)
	if err != nil {
		t.Fatalf("Phase 2 resume after subsequent delete failed: %v", err)
	}
	if len(resB.RestoredClaims) != 0 || len(resB.Conflicts) != 1 || resB.Conflicts[0].Reason != "linked_rule_conflict" {
		t.Fatalf("Phase 2 resume did not block claim for deleted rule: %+v", resB)
	}
}
