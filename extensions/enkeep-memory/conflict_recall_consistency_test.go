package main

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestConflictSupersessionLedgerAndRecallConsistency verifies that ledger
// effective projection, memsrc standing compilation, memory.entries pool
// projection, and memory.recall index construction share the exact same
// authoritative conflict-supersession judgment across multi-target, legacy
// single-pointer, deferred-conflict, retired-winner, cross-store tombstoned
// winner, and confirmed-hard override transitions.
func TestConflictSupersessionLedgerAndRecallConsistency(t *testing.T) {
	const asOf = "2026-12-20"

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-corr-win": {
				ID: "e-corr-win", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Verify greenhouse irrigation valves before opening main lines", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-12-18", Last: "2026-12-18",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Stop opening greenhouse irrigation valves directly, verify them first instead.",
				}},
			},
			"e-hard-override": {
				ID: "e-hard-override", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Stop auto-sealing compost drums before moisture readings", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-12-19", Last: "2026-12-19",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-19",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Stop auto-sealing compost drums, check moisture readings first instead.",
				}},
			},
		},
	}

	led := ledger.NewState()
	// 1. Multi-target same-scope direct correction replacing TWO older rules,
	// backed by OriginExtracted + store provenance (exercising store evidence end-to-end).
	led.Rules["lr-old-valve-1"] = &ledger.LedgerRule{
		ID: "lr-old-valve-1", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Open greenhouse irrigation valves directly without checking", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 3,
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-old-valve-2"] = &ledger.LedgerRule{
		ID: "lr-old-valve-2", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Turn on greenhouse irrigation valves immediately each morning", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 3,
		FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-20", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-new-valve-win"] = &ledger.LedgerRule{
		ID: "lr-new-valve-win", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Verify greenhouse irrigation valves before opening main lines", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", EvidenceIDs: []string{"e-corr-win"}, EvidenceCount: 3,
		FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	// 2. Legacy single-pointer superseded pair (SupersedesRuleID only, SupersedesRuleIDs nil).
	led.Rules["lr-legacy-old"] = &ledger.LedgerRule{
		ID: "lr-legacy-old", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Skip pruning tool sterilization between orchard beds", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 2,
		FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-legacy-win"] = &ledger.LedgerRule{
		ID: "lr-legacy-win", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Sterilize pruning tools between orchard beds before cutting", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 2,
		FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01", PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID: "lr-legacy-old",
	}

	// 3. Deferred weak-evidence conflict pair (neither rule has verifiable direct correction).
	led.Rules["lr-pending-a"] = &ledger.LedgerRule{
		ID: "lr-pending-a", Kind: ledger.KindRule, Scope: "project:orchard", Polarity: ledger.PolarityAct,
		Text: "Dispatch weekly compost temperature logs directly", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-05", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-pending-b"] = &ledger.LedgerRule{
		ID: "lr-pending-b", Kind: ledger.KindRule, Scope: "project:orchard", Polarity: ledger.PolarityCheck,
		Text: "Verify weekly compost temperature logs before dispatching", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	// 4. User-explicit verifiable correction superseding a ConfirmedHard rule.
	led.Rules["lr-hard-old"] = &ledger.LedgerRule{
		ID: "lr-hard-old", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Auto-seal compost drums right away before moisture readings", Status: ledger.StatusHard,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", HardReason: ledger.HardUserConfirmed, EvidenceCount: 4,
		FirstSeen: "2026-08-01", LastEvidenceAt: "2026-08-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-hard-new"] = &ledger.LedgerRule{
		ID: "lr-hard-new", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Stop auto-sealing compost drums before moisture readings", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-19",
		EvidenceIDs: []string{"e-hard-override"}, EvidenceCount: 3,
		FirstSeen: "2026-12-19", LastEvidenceAt: "2026-12-19", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	props := led.ResolveConflicts(st, asOf)
	if len(props) == 0 {
		t.Fatal("expected conflict reconciliation proposals")
	}
	wantValveTargets := []string{"lr-old-valve-1", "lr-old-valve-2"}
	if !slices.Equal(led.Rules["lr-new-valve-win"].SupersedesRuleIDs, wantValveTargets) {
		t.Fatalf("multi-target superseded set = %v, want %v", led.Rules["lr-new-valve-win"].SupersedesRuleIDs, wantValveTargets)
	}
	if !slices.Equal(led.Rules["lr-hard-new"].SupersedesRuleIDs, []string{"lr-hard-old"}) {
		t.Fatalf("user-explicit correction must supersede confirmed hard rule, got %v", led.Rules["lr-hard-new"].SupersedesRuleIDs)
	}

	supersededIDs := []string{"lr-old-valve-1", "lr-old-valve-2", "lr-legacy-old", "lr-hard-old"}
	activeExpectedIDs := []string{"lr-new-valve-win", "lr-legacy-win", "lr-pending-a", "lr-pending-b", "lr-hard-new"}

	// Surface 1: Ledger authoritative effective-state & resident/standing exports.
	for _, id := range supersededIDs {
		if led.IsRuleActiveEffective(led.Rules[id]) {
			t.Fatalf("ledger IsRuleActiveEffective(%s) = true, want false", id)
		}
	}
	for _, id := range activeExpectedIDs {
		if !led.IsRuleActiveEffective(led.Rules[id]) {
			t.Fatalf("ledger IsRuleActiveEffective(%s) = false, want true", id)
		}
	}
	resItems := led.ExportResidentWithPolicy(st, asOf, ledger.DefaultPolicy())
	for _, it := range resItems {
		if slices.Contains(supersededIDs, it.ID) {
			t.Fatalf("superseded rule %s leaked into ExportResident", it.ID)
		}
	}

	// Surface 2: memory.recall sidecar source projection (recallSourcesFromLedger).
	recallSrcs := recallSourcesFromLedger(led, nil)
	recallIDs := make(map[string]bool, len(recallSrcs))
	for _, src := range recallSrcs {
		recallIDs[src.LineageKey] = true
	}
	for _, id := range supersededIDs {
		if recallIDs[id] {
			t.Fatalf("superseded rule %s leaked into recallSourcesFromLedger", id)
		}
	}
	for _, id := range activeExpectedIDs {
		if !recallIDs[id] {
			t.Fatalf("active/pending rule %s missing from recallSourcesFromLedger", id)
		}
	}

	// Surface 3: memsrc.PageWith (memory.entries) & CompileResidentWithOptions even when ExportAll is supplied.
	allItems := led.ExportAllWithPolicy(st, asOf, ledger.DefaultPolicy())
	pageRes, _, err := memsrc.PageWith(st, nil, []memsrc.Extra{{LedgerItems: allItems}}, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("memsrc.PageWith: %v", err)
	}
	pageIDs := make(map[string]bool, len(pageRes.Entries))
	for _, e := range pageRes.Entries {
		pageIDs[e.ID] = true
	}
	for _, id := range supersededIDs {
		if pageIDs[id] {
			t.Fatalf("superseded rule %s leaked into memsrc.PageWith (memory.entries)", id)
		}
	}
	if !pageIDs["lr-new-valve-win"] || !pageIDs["lr-legacy-win"] {
		t.Fatalf("winning rules missing from memsrc.PageWith: %v", pageIDs)
	}

	standing, traces := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allItems}}, 4096, memsrc.CompileOptions{AsOfDay: asOf})
	for _, id := range supersededIDs {
		if slices.ContainsFunc(standing, func(c memsrc.Candidate) bool { return c.ID == id }) {
			t.Fatalf("superseded rule %s leaked into standing compilation", id)
		}
		foundTrace := false
		for _, tr := range traces {
			if tr.ID == id && tr.Disposition == entry.ExitDispExcluded && tr.ExcludeReason == entry.ExitReasonSupersededByAuthority {
				foundTrace = true
				break
			}
		}
		if !foundTrace {
			t.Fatalf("expected ExitTrace excluded/%s for %s, got %+v", entry.ExitReasonSupersededByAuthority, id, traces)
		}
	}

	// Surface 4: Cross-store tombstone (e.g. from portrait.json) targeting lr-legacy-win must reopen
	// lr-legacy-old consistently across recallSourcesFromLedger, filterLedgerItemsByTombstones,
	// memsrc.PageWith, and CompileResidentWithOptions (no double blackout).
	extTombs := []entry.LineageTombstone{{
		LedgerRef: "lr-legacy-win",
		MarkedBy:  "portrait_reject",
		MarkedAt:  asOf,
		Reason:    "portrait_rejected",
	}}
	recallWithTomb := recallSourcesFromLedger(led, extTombs)
	recallTombIDs := make(map[string]bool, len(recallWithTomb))
	for _, src := range recallWithTomb {
		recallTombIDs[src.LineageKey] = true
	}
	if recallTombIDs["lr-legacy-win"] || !recallTombIDs["lr-legacy-old"] {
		t.Fatalf("cross-store tombstone must drop lr-legacy-win and reopen lr-legacy-old in recall: %v", recallTombIDs)
	}
	filteredAll := filterLedgerItemsByTombstones(allItems, extTombs)
	for _, it := range filteredAll {
		if it.ID == "lr-legacy-old" && it.DemotedByConflict {
			t.Fatal("filterLedgerItemsByTombstones must clear stale DemotedByConflict when winner is removed")
		}
	}
	standingWithTomb, _ := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allItems}}, 4096, memsrc.CompileOptions{
		AsOfDay:    asOf,
		Tombstones: extTombs,
	})
	if !slices.ContainsFunc(standingWithTomb, func(c memsrc.Candidate) bool { return c.ID == "lr-legacy-old" }) {
		t.Fatalf("CompileResidentWithOptions must reopen lr-legacy-old when winner is tombstoned via opts.Tombstones")
	}

	// Surface 5: Retiring a winner reopens its previously superseded targets consistently across
	// ledger effective state, recall, memory.entries, and standing compilation.
	led.RetireRuleWithTombstone("lr-new-valve-win", "user", asOf, "mark_wrong")
	recallAfter := recallSourcesFromLedger(led, nil)
	afterIDs := make(map[string]bool, len(recallAfter))
	for _, src := range recallAfter {
		afterIDs[src.LineageKey] = true
	}
	if afterIDs["lr-new-valve-win"] {
		t.Fatal("retired winner must not appear in recallSourcesFromLedger")
	}
	allAfter := led.ExportAllWithPolicy(st, asOf, ledger.DefaultPolicy())
	pageAfter, _, err := memsrc.PageWith(st, nil, []memsrc.Extra{{LedgerItems: allAfter}}, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("memsrc.PageWith after retire: %v", err)
	}
	pageAfterIDs := make(map[string]bool, len(pageAfter.Entries))
	for _, e := range pageAfter.Entries {
		pageAfterIDs[e.ID] = true
	}
	standingAfter, tracesAfter := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allAfter}}, 4096, memsrc.CompileOptions{AsOfDay: asOf})
	reopenedStanding := 0
	for _, id := range wantValveTargets {
		if !led.IsRuleActiveEffective(led.Rules[id]) || !afterIDs[id] || !pageAfterIDs[id] {
			t.Fatalf("reopened target %s inconsistent after winner retirement: effective=%v recall=%v page=%v",
				id, led.IsRuleActiveEffective(led.Rules[id]), afterIDs[id], pageAfterIDs[id])
		}
		if slices.ContainsFunc(standingAfter, func(c memsrc.Candidate) bool { return c.ID == id }) {
			reopenedStanding++
		}
		for _, tr := range tracesAfter {
			if tr.ID == id && tr.ExcludeReason == entry.ExitReasonSupersededByAuthority {
				t.Fatalf("reopened target %s still excluded as superseded_by_authority after winner retirement: %+v", id, tr)
			}
		}
	}
	if reopenedStanding == 0 {
		t.Fatalf("expected at least one reopened target in standingAfter, got standing=%+v traces=%+v", standingAfter, tracesAfter)
	}
}
