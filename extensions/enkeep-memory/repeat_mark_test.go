package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func repeatToolEntry(id, day string) *entry.Entry {
	e := dispEntry(id, day)
	e.Type = "rule"
	e.Evidence = []entry.Evidence{{
		Source: entry.SrcAsk, Ref: "asks/synthetic-repeat", Day: day,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Quote: "Synthetic calm requirement",
	}}
	return e
}

func repeatRouteDecision(id string, repeat bool) dispositionDecision {
	return dispositionDecision{Action: "route", CorrectionIDs: []string{id}, Repeat: repeat,
		Destination: "space", Target: "synthetic-space", Landed: "registered synthetic destination"}
}

func TestRepeatDecisionRequiresOwnerQuoteAndRejectsDiscard(t *testing.T) {
	t.Run("missing quote on occurrence day", func(t *testing.T) {
		e := repeatToolEntry("entry-repeat-no-quote", "2026-12-28")
		e.Evidence[0].Day = "2026-12-27"
		a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
		_, err := callDecide(a, repeatRouteDecision(e.ID, true))
		if err == nil || !strings.Contains(err.Error(), "verified owner quote") {
			t.Fatalf("repeat without same-day owner quote error=%v", err)
		}
		if st.S.Entries[e.ID].LatestDisposition() != nil {
			t.Fatal("rejected repeat wrote a disposition")
		}
	})
	t.Run("discard", func(t *testing.T) {
		e := repeatToolEntry("entry-repeat-discard", "2026-12-28")
		a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
		_, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Repeat: true, Reason: "synthetic"})
		if err == nil || !strings.Contains(err.Error(), "discard cannot be marked repeat") {
			t.Fatalf("discard repeat error=%v", err)
		}
		if st.S.Entries[e.ID].LatestDisposition() != nil {
			t.Fatal("rejected discard wrote a disposition")
		}
	})
}

func TestUnmarkedCalmMergeDoesNotBecomeRepeat(t *testing.T) {
	e := repeatToolEntry("entry-calm-merge", "2026-12-28")
	keep := dispRule("rule-keep-calm", ledger.StatusActive)
	drop := dispRule("rule-drop-calm", ledger.StatusActive)
	e.LedgerRef = drop.ID
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep, drop)
	out, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID},
		CorrectionIDs: []string{e.ID}, ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, drop.ID: drop.Revision}})
	if err != nil {
		t.Fatal(err)
	}
	_ = out
	decided := st.S.Entries[e.ID]
	if entry.SupervisorRepeatDay(decided, "") != "" || st.S.EntryIsCorrectionForCount(decided) {
		t.Fatal("unmarked merge became a repeat correction")
	}
	if got := a.ledgerSnapshot().Rules[keep.ID].ViolationCount; got != 0 {
		t.Fatalf("unmarked merge added %d violations", got)
	}
}

func TestDirectCorrectionSurvivesUnmarkedMergeAndDiscard(t *testing.T) {
	day := "2026-12-28"
	e := repeatToolEntry("entry-direct-preserved", day)
	e.Evidence[0].Authority = entry.AuthDirectSelfCorrection
	keep := dispRule("rule-keep-direct", ledger.StatusActive)
	drop := dispRule("rule-drop-direct", ledger.StatusActive)
	e.LedgerRef = drop.ID
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep, drop)
	weekly := func() bool {
		for _, stat := range overview.ContractViolations(st.S, nil, "2026-12-01", "2026-12-31", 0) {
			if stat.ID == e.ID && stat.Recurrences > 0 {
				return true
			}
		}
		return false
	}
	routeEvents := func() int {
		events, _, _ := ledger.ViolationRouteV07(st.S, []string{e.ID}, "2026-12-29")
		return len(events)
	}
	if !weekly() || routeEvents() != 1 {
		t.Fatalf("baseline direct correction weekly=%v route=%d", weekly(), routeEvents())
	}
	out, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID},
		CorrectionIDs: []string{e.ID}, ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, drop.ID: drop.Revision}})
	if err != nil {
		t.Fatal(err)
	}
	if !weekly() || routeEvents() != 1 || !st.S.EntryIsCorrectionForCount(st.S.Entries[e.ID]) {
		t.Fatalf("unmarked merge lost direct correction: weekly=%v route=%d", weekly(), routeEvents())
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if !weekly() || routeEvents() != 1 || !st.S.EntryIsCorrectionForCount(st.S.Entries[e.ID]) {
		t.Fatalf("undo did not restore direct correction: weekly=%v route=%d", weekly(), routeEvents())
	}

	discard := repeatToolEntry("entry-direct-discard", day)
	discard.Evidence[0].Authority = entry.AuthDirectSelfCorrection
	a2, st2 := newDispositionApp(t, map[string]*entry.Entry{discard.ID: discard})
	if _, err := callDecide(a2, dispositionDecision{Action: "discard", CorrectionIDs: []string{discard.ID}, Reason: "not a requirement"}); err != nil {
		t.Fatal(err)
	}
	if st2.S.EntryIsCorrectionForCount(st2.S.Entries[discard.ID]) {
		t.Fatal("discarded direct correction still counted")
	}
}

func repeatWeeklyCount(st *store.State, id string) int {
	n := 0
	for _, stat := range overview.ContractViolations(st, nil, "2026-12-01", "2026-12-31", 0) {
		if stat.ID == id {
			n += stat.Recurrences
		}
	}
	return n
}

func repeatRouteCount(st *store.State, id string) int {
	events, _, _ := ledger.ViolationRouteV07(st, []string{id}, "2026-12-29")
	return len(events)
}

func TestRepeatDecisionWritesExactEvidenceForMergeAndNewRule(t *testing.T) {
	day := "2026-12-28"
	e := repeatToolEntry("entry-repeat-merge-ledger", day)
	e.Last = "2026-12-29"
	e.Evidence = append(e.Evidence, entry.Evidence{Source: entry.SrcRecording, Ref: "recordings/same-day-unverified", Day: day,
		Who: "", Role: "", Quote: "Synthetic unverified same-day row"})
	keep := dispRule("rule-repeat-keep", ledger.StatusActive)
	drop := dispRule("rule-repeat-drop", ledger.StatusActive)
	e.LedgerRef = drop.ID
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep, drop)
	out, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID}, Repeat: true,
		CorrectionIDs: []string{e.ID}, ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, drop.ID: drop.Revision}})
	if err != nil {
		t.Fatal(err)
	}
	r := a.ledgerSnapshot().Rules[keep.ID]
	if r.ViolationCount != 1 || len(r.ViolationDays) != 1 || r.ViolationDays[0] != day || r.ViolationEvents[0].VerifiedDirect {
		t.Fatalf("exact evidence accounting count=%d days=%v verified=%v", r.ViolationCount, r.ViolationDays, r.ViolationEvents)
	}
	unverified := e.Evidence[1]
	if st.S.EntryCorrectionForEvidence(st.S.Entries[e.ID], unverified) {
		t.Fatal("unverified same-day evidence was admitted as a repeat")
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}

	newEntry := repeatToolEntry("entry-repeat-new-rule", day)
	a2, _ := newDispositionApp(t, map[string]*entry.Entry{newEntry.ID: newEntry})
	out2, err := callDecide(a2, dispositionDecision{Action: "harden", Repeat: true, CorrectionIDs: []string{newEntry.ID},
		Text: "Synthetic repeat-created rule"})
	if err != nil {
		t.Fatal(err)
	}
	_ = out2
	for _, rule := range a2.ledgerSnapshot().Rules {
		if rule.ViolationCount == 1 && len(rule.ViolationDays) == 1 && rule.ViolationDays[0] == day {
			return
		}
	}
	t.Fatal("new repeat rule did not record exactly one violation on the evidence day")
}

func TestRepeatThresholdHardUndoAndMissingEntry(t *testing.T) {
	day := "2026-12-28"
	e := repeatToolEntry("entry-repeat-threshold", day)
	r := dispRule("rule-repeat-threshold", ledger.StatusActive)
	r.ViolationIDs = []string{"old-violation"}
	r.ViolationEvents = []ledger.SightingEvent{{ID: "old-violation", Day: day, Quote: "Synthetic old violation"}}
	r.ViolationCount = 1
	r.RecentViol14d = 1
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	beforeWeekly, beforeRoute := repeatWeeklyCount(st.S, e.ID), repeatRouteCount(st.S, e.ID)
	out, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID, Repeat: true,
		CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(r.Revision)})
	if err != nil {
		t.Fatal(err)
	}
	after := a.ledgerSnapshot().Rules[r.ID]
	if after.Status != ledger.StatusHard || after.ViolationCount != 2 || !ledger.MeetsHardViolationThreshold(after, "2026-12-29") {
		t.Fatalf("threshold hard status=%s count=%d", after.Status, after.ViolationCount)
	}
	if repeatWeeklyCount(st.S, e.ID) <= beforeWeekly || repeatRouteCount(st.S, e.ID) <= beforeRoute {
		t.Fatal("five-place correction counts did not increase after repeat")
	}
	live := st.S.Entries[e.ID]
	live.Evidence = append(live.Evidence, entry.Evidence{Source: entry.SrcAsk, Ref: "asks/later-same-day", Day: day,
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: "Synthetic later ordinary sentence"})
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ledger.AccountEntryToRuleWithPolicy(ls, st.S, live, ledger.RelReinforce, day, ledger.DefaultPolicy(), r.ID)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	restored := a.ledgerSnapshot().Rules[r.ID]
	hasLater, hasMarked := false, false
	for _, id := range restored.EvidenceIDs {
		hasLater = hasLater || strings.Contains(id, "asks/later-same-day")
		hasMarked = hasMarked || strings.Contains(id, "asks/synthetic-repeat")
	}
	if restored.Status != ledger.StatusActive || restored.ViolationCount != 1 || !hasLater || hasMarked {
		t.Fatalf("undo status=%s count=%d later=%v marked=%v restored_ids=%v", restored.Status, restored.ViolationCount, hasLater, hasMarked, restored.EvidenceIDs)
	}
	if repeatWeeklyCount(st.S, e.ID) != beforeWeekly || repeatRouteCount(st.S, e.ID) != beforeRoute {
		t.Fatal("undo did not restore correction counts")
	}

	routeEntry := repeatToolEntry("entry-repeat-missing-undo", day)
	a2, st2 := newDispositionApp(t, map[string]*entry.Entry{routeEntry.ID: routeEntry})
	out2, err := callDecide(a2, repeatRouteDecision(routeEntry.ID, true))
	if err != nil {
		t.Fatal(err)
	}
	delete(st2.S.Entries, routeEntry.ID)
	if err := callUndo(a2, out2["op_id"].(string)); err == nil || !strings.Contains(err.Error(), "unavailable outside hot memory") {
		t.Fatalf("missing-entry undo error=%v", err)
	}
	op, _ := a2.ledgerHolder().Snapshot().DispositionOperation(out2["op_id"].(string))
	if op.UndoneAt != "" {
		t.Fatal("ledger undo committed despite missing entry")
	}
}

func TestAbsentMemberSummaryStaysAbsentAcrossRepeatMarkAndUndo(t *testing.T) {
	day := "2026-12-28"
	e := repeatToolEntry("entry-repeat-no-summary", day)
	root := &entry.Entry{ID: "entry-repeat-no-summary-class", Facet: entry.Interaction, Grain: entry.Class, Members: []string{e.ID}}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e, root.ID: root})
	weekly := func() bool {
		for _, stat := range overview.ContractViolations(st.S, nil, "2026-12-01", "2026-12-31", 0) {
			if stat.ID == e.ID && stat.Recurrences > 0 {
				return true
			}
		}
		return false
	}
	routeEvents := func() int {
		events, _, _ := ledger.ViolationRouteV07(st.S, []string{e.ID}, "2026-12-29")
		return len(events)
	}
	if weekly() || routeEvents() != 0 || st.S.HasMemberSummary(st.S.Entries[root.ID]) {
		t.Fatal("unexpected baseline")
	}
	out, err := callDecide(a, repeatRouteDecision(e.ID, true))
	if err != nil {
		t.Fatal(err)
	}
	if !weekly() || routeEvents() != 1 || !st.S.EntryIsCorrectionForCount(st.S.Entries[e.ID]) {
		t.Fatalf("mark not counted: weekly=%v route=%d", weekly(), routeEvents())
	}
	if st.S.HasMemberSummary(st.S.Entries[root.ID]) {
		t.Fatal("repeat mark created a member summary that was absent before")
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if weekly() || routeEvents() != 0 || st.S.EntryIsCorrectionForCount(st.S.Entries[e.ID]) || st.S.HasMemberSummary(st.S.Entries[root.ID]) {
		t.Fatal("undo did not restore the no-summary baseline")
	}
}

func TestRepeatRouteCountsInWeeklyViolationRouteAndMemberSummaryThenUndo(t *testing.T) {
	day := "2026-12-28"
	e := repeatToolEntry("entry-repeat-count", day)
	root := &entry.Entry{ID: "entry-repeat-class", Facet: entry.Interaction, Grain: entry.Class, Members: []string{e.ID}, MemberSummary: &entry.MemberSummary{}}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e, root.ID: root})

	weekly := func() bool {
		for _, stat := range overview.ContractViolations(st.S, nil, "2026-12-01", "2026-12-31", 0) {
			if stat.ID == e.ID && stat.Recurrences > 0 {
				return true
			}
		}
		return false
	}
	routeEvents := func() int {
		events, _, _ := ledger.ViolationRouteV07(st.S, []string{e.ID}, "2026-12-29")
		return len(events)
	}
	corrRefs := func() int {
		ms := st.S.MemberSummaryOf(st.S.Entries[root.ID])
		if ms == nil || ms.Overview == nil {
			return 0
		}
		return len(ms.Overview.CorrRefs)
	}
	if weekly() || routeEvents() != 0 || corrRefs() != 0 {
		t.Fatalf("baseline weekly=%v route=%d refs=%d", weekly(), routeEvents(), corrRefs())
	}

	out, err := callDecide(a, repeatRouteDecision(e.ID, true))
	if err != nil {
		t.Fatal(err)
	}
	decided := st.S.Entries[e.ID]
	if d := decided.LatestDisposition(); d == nil || !d.Repeat || d.PendingDay != day {
		t.Fatalf("disposition=%+v", d)
	}
	ev := decided.Evidence[0]
	otherDay := ev
	otherDay.Day = "2026-12-27"
	if !st.S.EntryCorrectionForEvidence(decided, ev) || st.S.EntryCorrectionForEvidence(decided, otherDay) {
		t.Fatal("repeat must count only its own day")
	}
	if !weekly() || routeEvents() != 1 || corrRefs() != 0 {
		t.Fatalf("after mark weekly=%v route=%d cold-refs=%d (hot leaf stays out of cold summary)", weekly(), routeEvents(), corrRefs())
	}

	reopened, err := store.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := entry.SupervisorRepeatDay(reopened.S.Entries[e.ID], day); got == "" {
		t.Fatalf("repeat mark absent after reopen: %q", got)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if weekly() || routeEvents() != 0 || corrRefs() != 0 {
		t.Fatalf("after undo weekly=%v route=%d refs=%d", weekly(), routeEvents(), corrRefs())
	}
	if got := entry.FastHotDay(st.S.Entries[e.ID]); got != day {
		t.Fatalf("fast_hot restored=%q want %q", got, day)
	}
}
