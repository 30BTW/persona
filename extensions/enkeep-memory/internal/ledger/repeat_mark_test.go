package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func repeatLedgerEntry(id, day string) *entry.Entry {
	return &entry.Entry{ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule", Status: entry.Stable,
		Last: day, Updated: day + "T08:00:00Z", LedgerRef: "rule-repeat",
		Evidence: []entry.Evidence{{Source: entry.SrcAsk, Ref: "asks/synthetic-ledger", Day: day,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfStatement, Quote: "Synthetic calm requirement"}}}
}

func markedRepeatEntry(e *entry.Entry, day string) *entry.Entry {
	cp := e.Clone()
	cp.Verdicts = append(cp.Verdicts, entry.Verdict{Disposition: &entry.DispositionRecord{
		OpID: "rop-repeat-test", Action: "route", PendingDay: day, Repeat: true,
	}})
	return cp
}

func TestSupervisorRepeatRecordDrivesVerifiedViolationOnce(t *testing.T) {
	day := "2026-12-28"
	e := repeatLedgerEntry("i-repeat-ledger", day)
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	ls := NewState()
	r := &LedgerRule{ID: e.LedgerRef, Kind: KindRule, Scope: "global", Status: StatusActive}
	ls.Rules[r.ID] = r
	marked := markedRepeatEntry(e, day)

	ev := marked.Evidence[0]
	AccountEvidenceToRuleWithPolicy(ls, st, marked, ev, ev.Quote, RelViolation, day, r.ID)
	if r.ViolationCount != 1 || len(r.ViolationEvents) != 1 || r.ViolationEvents[0].VerifiedDirect {
		t.Fatalf("first repeat count=%d events=%+v", r.ViolationCount, r.ViolationEvents)
	}
	AccountEvidenceToRuleWithPolicy(ls, st, marked, ev, ev.Quote, RelViolation, day, r.ID)
	if r.ViolationCount != 1 || len(r.ViolationEvents) != 1 {
		t.Fatalf("duplicate repeat doubled count=%d events=%d", r.ViolationCount, len(r.ViolationEvents))
	}

	second := markedRepeatEntry(e, "2026-12-29")
	second.Last = "2026-12-29"
	second.Evidence[0].Day = "2026-12-29"
	secondEv := second.Evidence[0]
	AccountEvidenceToRuleWithPolicy(ls, st, second, secondEv, secondEv.Quote, RelViolation, "2026-12-29", r.ID)
	if r.ViolationCount != 2 || !MeetsHardViolationThreshold(r, "2026-12-29") {
		t.Fatalf("second day count=%d recent=%d threshold=%v", r.ViolationCount, r.RecentViol14d, MeetsHardViolationThreshold(r, "2026-12-29"))
	}

	unmarked := repeatLedgerEntry("i-repeat-unmarked", day)
	r2 := &LedgerRule{ID: unmarked.LedgerRef, Kind: KindRule, Scope: "global", Status: StatusActive}
	ls.Rules[r2.ID] = r2
	AccountEntryToRuleWithPolicy(ls, st, unmarked, RelReinforce, day, DefaultPolicy(), r2.ID)
	if r2.ViolationCount != 0 || len(r2.ViolationIDs) != 0 {
		t.Fatalf("unmarked calm statement became violation: %+v", r2)
	}

	counter := repeatLedgerEntry("i-repeat-counter", day)
	r3 := &LedgerRule{ID: counter.LedgerRef, Kind: KindRule, Scope: "global", Status: StatusActive}
	ls.Rules[r3.ID] = r3
	counterEv := counter.Evidence[0]
	AccountEvidenceToRuleWithPolicy(ls, st, counter, counterEv, counterEv.Quote, RelCounter, day, r3.ID)
	if len(r3.CounterIDs) != 1 || r3.ViolationCount != 0 {
		t.Fatalf("counter relation changed: counters=%d violations=%d", len(r3.CounterIDs), r3.ViolationCount)
	}
}
