package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func dispRev(v uint64) *uint64 { return &v }

func dispEntry(id, day string) *entry.Entry {
	return &entry.Entry{ID: id, Facet: entry.Interaction, Type: "correction", Text: "Synthetic correction " + id,
		Last: day, Updated: day + "T08:00:00Z", Flags: []string{entry.FlagFastHot + day}}
}

func dispRule(id string, status ledger.RuleStatus) *ledger.LedgerRule {
	return &ledger.LedgerRule{ID: id, Kind: ledger.KindRule, Scope: "global", Text: "Synthetic rule " + id,
		CompactText: "Synthetic rule " + id, Status: status, Origin: ledger.OriginExtracted}
}

func newDispositionApp(t *testing.T, entries map[string]*entry.Entry, rules ...*ledger.LedgerRule) (*app, *store.Store) {
	t.Helper()
	if entries == nil {
		entries = map[string]*entry.Entry{}
	}
	a, st, c, dir := newWithdrawalTestApp(t, &store.State{Entries: entries}, serveStoreOpenOptions())
	c.Now = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	ls := ledger.NewState()
	for _, r := range rules {
		ls.Rules[r.ID] = r
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("save initial ledger: %v", err)
	}
	a.openLedger(dir)
	return a, st
}

func callDecide(a *app, ds ...dispositionDecision) (map[string]any, error) {
	raw, _ := json.Marshal(dispositionArgs{Decisions: ds})
	text, err := a.callTool(context.Background(), "enkeep_correction_decide", raw)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal([]byte(text), &out)
	return out, err
}

func callUndo(a *app, id string) error {
	raw, _ := json.Marshal(dispositionArgs{UndoOpID: id})
	_, err := a.callTool(context.Background(), "enkeep_correction_decide", raw)
	return err
}

func TestDispositionBatchRestoresEachCorrectionDay(t *testing.T) {
	e1, e2 := dispEntry("entry-a", "2026-12-27"), dispEntry("entry-b", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2})
	out, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e1.ID, e2.ID}, Reason: "already covered"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{e1.ID, e2.ID} {
		d := st.S.Entries[id].LatestDisposition()
		if d == nil {
			t.Fatalf("%s missing disposition", id)
		}
		want := "2026-12-27"
		if id == e2.ID {
			want = "2026-12-28"
		}
		if d.PendingDay != want {
			t.Fatalf("%s pending day %q, want %q", id, d.PendingDay, want)
		}
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := entry.FastHotDay(st.S.Entries[e1.ID]); got != "2026-12-27" {
		t.Fatalf("first restored day %q", got)
	}
	if got := entry.FastHotDay(st.S.Entries[e2.ID]); got != "2026-12-28" {
		t.Fatalf("second restored day %q", got)
	}
}

func TestDispositionLatestSurvivesLaterVerdictAndReoccurs(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-27")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	out, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"})
	if err != nil {
		t.Fatal(err)
	}
	e = a.c.St.S.Entries[e.ID]
	e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "right", By: "user"})
	if e.LatestDisposition() == nil || e.ResolvedDisposition() == nil {
		t.Fatal("disposition hidden by a later right verdict")
	}
	entry.SetFastHot(e, "2026-12-27")
	if entry.FastHotDay(e) != "" {
		t.Fatal("same-day rerun recreated pending marker")
	}
	entry.SetFastHot(e, "2026-12-28")
	if entry.FastHotDay(e) != "2026-12-28" || e.ResolvedDisposition() != nil {
		t.Fatal("new occurrence did not become pending again")
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
}

func TestDispositionRejectsMissingReasonDuplicateAndAttachedCreate(t *testing.T) {
	keep := dispRule("rule-keep", ledger.StatusActive)
	e1, e2 := dispEntry("entry-a", "2026-12-28"), dispEntry("entry-b", "2026-12-28")
	e1.LedgerRef = keep.ID
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2}, keep)
	if _, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e2.ID}}); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("missing reason error = %v", err)
	}
	_, err := callDecide(a,
		dispositionDecision{Action: "discard", CorrectionIDs: []string{e2.ID}, Reason: "covered"},
		dispositionDecision{Action: "route", CorrectionIDs: []string{e2.ID}, Destination: "project", Target: "synth", Landed: "project page updated"})
	if err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("duplicate correction error = %v", err)
	}
	before := keep.Revision
	_, err = callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e1.ID}, Text: "new wording"})
	if err == nil || !strings.Contains(err.Error(), keep.ID) {
		t.Fatalf("attached create error = %v", err)
	}
	if a.ledgerSnapshot().Rules[keep.ID].Revision != before {
		t.Fatal("rejected create changed existing rule")
	}
}

func TestDispositionCreateMultipleCorrectionsMakesOneRule(t *testing.T) {
	e1, e2 := dispEntry("entry-a", "2026-12-28"), dispEntry("entry-b", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2})
	if _, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e1.ID, e2.ID}, Text: "Label every synthetic box before noon"}); err != nil {
		t.Fatal(err)
	}
	ls := a.ledgerSnapshot()
	if len(ls.Rules) != 1 {
		t.Fatalf("created %d rules, want 1", len(ls.Rules))
	}
	for _, r := range ls.Rules {
		if r.Status != ledger.StatusHard || r.ConfirmedBy != ledger.ConfirmedBySupervisor || r.UserEdited {
			t.Fatalf("unexpected supervisor rule: %+v", r)
		}
	}
}

func TestDispositionMergeRejectsUnnamedThirdRuleAndSkippedDrop(t *testing.T) {
	keep := dispRule("rule-keep", ledger.StatusHard)
	named := dispRule("rule-named", ledger.StatusHard)
	third := dispRule("rule-third", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	e.LedgerRef = third.ID
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep, named, third)
	revs := map[string]uint64{keep.ID: keep.Revision, named.ID: named.Revision}
	_, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{named.ID},
		CorrectionIDs: []string{e.ID}, ExpectedRevisions: revs})
	if err == nil || !strings.Contains(err.Error(), third.ID) {
		t.Fatalf("unnamed third-rule error = %v", err)
	}
	if a.ledgerSnapshot().Rules[third.ID].Status != ledger.StatusActive {
		t.Fatal("unnamed third rule was merged")
	}
	retired := dispRule("rule-retired", ledger.StatusRetired)
	a2, _ := newDispositionApp(t, nil, keep, retired)
	_, err = callDecide(a2, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{retired.ID},
		ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, retired.ID: retired.Revision}})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("retired-drop error = %v", err)
	}
}

func TestDispositionCatalogHardAndUserEditedProtection(t *testing.T) {
	hard := dispRule("rule-hard", ledger.StatusHard)
	edited := dispRule("rule-edited", ledger.StatusActive)
	edited.UserEdited = true
	a, _ := newDispositionApp(t, nil, hard, edited)
	if _, err := callDecide(a, dispositionDecision{Action: "catalog", RuleID: hard.ID, Text: "Use the short synthetic occasion line", ExpectedRevision: dispRev(0)}); err != nil {
		t.Fatal(err)
	}
	got := a.ledgerSnapshot().Rules[hard.ID]
	if got.Status != ledger.StatusActive || got.ConfirmedBy != ledger.ConfirmedBySupervisor || got.UserEdited {
		t.Fatalf("catalog result %+v", got)
	}
	rev := got.Revision
	_, err := callDecide(a, dispositionDecision{Action: "rewrite", RuleID: edited.ID, Text: "blocked", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "personally edited") {
		t.Fatalf("user-edit error = %v", err)
	}
	if a.ledgerSnapshot().Rules[edited.ID].Text == "blocked" {
		t.Fatal("user-edited text changed")
	}
	_, err = callDecide(a, dispositionDecision{Action: "rewrite", RuleID: hard.ID, Text: "stale revision", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("stale revision error = %v (current %d)", err, rev)
	}
}

func TestDispositionRouteWithoutRuleOnlyRegisters(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	if _, err := callDecide(a, dispositionDecision{Action: "route", CorrectionIDs: []string{e.ID}, Destination: "knowledge_base",
		Target: "note/synth", Landed: "synthetic page written"}); err != nil {
		t.Fatal(err)
	}
	if len(a.ledgerSnapshot().Rules) != 0 {
		t.Fatal("route created a ledger rule")
	}
	d := a.c.St.S.Entries[e.ID].LatestDisposition()
	if d == nil || d.Landed != "synthetic page written" || d.PendingDay != "2026-12-28" {
		t.Fatalf("route disposition %+v", d)
	}
}

func TestDispositionListDecidedAndRuleQueryShape(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	rule := dispRule("rule-a", ledger.StatusHard)
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
	out, err := callDecide(a, dispositionDecision{Action: "discard", RuleID: "", CorrectionIDs: []string{e.ID}, Reason: "covered"})
	if err != nil {
		t.Fatal(err)
	}
	_ = out
	raw, _ := json.Marshal(correctionListArgs{State: "decided"})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var decided struct {
		Total int              `json:"total"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &decided); err != nil {
		t.Fatal(err)
	}
	if decided.Total != 1 || len(decided.Items) != 1 || decided.Items[0]["day"] != "2026-12-28" {
		t.Fatalf("decided response %s", text)
	}
	raw, _ = json.Marshal(correctionListArgs{RuleIDs: []string{rule.ID}})
	text, err = a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, `"who"`) || !strings.Contains(text, `"revision"`) {
		t.Fatalf("rule query shape %s", text)
	}
}

func TestDispositionCommittedBatchCanUndoAfterRegistrationFailure(t *testing.T) {
	rule := dispRule("rule-a", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, rule)
	afterDispositionLedgerCommit = func() error { return errors.New("injected registration stop") }
	defer func() { afterDispositionLedgerCommit = nil }()
	_, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: rule.ID, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "op ") {
		t.Fatalf("registration failure = %v", err)
	}
	var id string
	for _, candidate := range a.ledgerSnapshot().RetirementOps {
		if candidate.Kind == ledger.DispositionKind {
			id = candidate.ID
		}
	}
	if id == "" {
		t.Fatal("committed op missing")
	}
	afterDispositionLedgerCommit = nil
	if err := callUndo(a, id); err != nil {
		t.Fatalf("undo after failed registration: %v", err)
	}
	if got := a.ledgerSnapshot().Rules[rule.ID]; got.Status != ledger.StatusActive {
		t.Fatalf("undo status %s", got.Status)
	}
}

func TestDispositionRejectsWhoAsWholeBatch(t *testing.T) {
	rule := dispRule("rule-a", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, rule)
	_, err := callDecide(a,
		dispositionDecision{Action: "who", RuleID: rule.ID, Executors: []string{"main"}, ExpectedRevision: dispRev(0)},
		dispositionDecision{Action: "catalog", RuleID: rule.ID, Text: "should not apply", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("who error = %v", err)
	}
	if a.ledgerSnapshot().Rules[rule.ID].Status != ledger.StatusActive || len(a.ledgerSnapshot().RetirementOps) != 0 {
		t.Fatal("rejected batch wrote something")
	}
}

func TestDispositionErrorIncludesRuleID(t *testing.T) {
	rule := dispRule("rule-missing", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, rule)
	_, err := callDecide(a, dispositionDecision{Action: "rewrite", RuleID: "rule-absent", Text: "x", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "rule-absent") {
		t.Fatalf("missing rule error %v", err)
	}
}

func TestSupervisorOriginLineDoesNotClaimCurrentUserConfirmation(t *testing.T) {
	translate := tr{en: true}
	r := dispRule("rule-a", ledger.StatusHard)
	r.ConfirmedBy, r.HardReason = ledger.ConfirmedBySupervisor, ledger.HardSupervisorConfirmed
	line := translate.hardOriginLine(r)
	if !strings.Contains(line, "supervisor decision") || strings.Contains(line, "user_confirmed") ||
		strings.Contains(line, "confirmed by you or the initial setup") {
		t.Fatalf("plain supervisor label %q", line)
	}
	r.UserConfirmedText = "Synthetic original user wording"
	line = translate.hardOriginLine(r)
	if !strings.Contains(line, "User confirmed the original wording") || !strings.Contains(line, "supervisor revised it") {
		t.Fatalf("historical user wording label %q", line)
	}
}

func TestDispositionWithoutFastMarkerUsesRecentDay(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-26")
	e.Flags = nil
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	if _, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"}); err != nil {
		t.Fatal(err)
	}
	if got := a.c.St.S.Entries[e.ID].LatestDisposition().PendingDay; got != "2026-12-26" {
		t.Fatalf("pending day %q", got)
	}
	entry.SetFastHot(a.c.St.S.Entries[e.ID], "2026-12-26")
	if got := entry.FastHotDay(a.c.St.S.Entries[e.ID]); got != "" {
		t.Fatalf("same-day replay recreated marker %q", got)
	}
}

func TestRoutedHardRuleDoesNotKeepSupervisorHardReason(t *testing.T) {
	r := dispRule("rule-a", ledger.StatusHard)
	a, _ := newDispositionApp(t, nil, r)
	if _, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID, Destination: "project", Target: "synth",
		Landed: "synthetic project page written", ExpectedRevision: dispRev(0)}); err != nil {
		t.Fatal(err)
	}
	got := a.ledgerSnapshot().Rules[r.ID]
	if got.Status != ledger.StatusDemoted || got.HardReason != "" {
		t.Fatalf("routed rule %+v", got)
	}
}
