package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

func TestDispositionRejectsWrongCorrectionWithoutReviving(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "wrong", By: "user"})
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	_, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"})
	if err == nil || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("wrong correction error=%v", err)
	}
	if len(a.c.St.S.Entries[e.ID].Verdicts) != 1 {
		t.Fatal("rejected disposition appended a verdict")
	}
}

func TestDispositionRejectsRetiredAliasAndRepeatedRule(t *testing.T) {
	retired := dispRule("rule-retired", ledger.StatusRetired)
	a, _ := newDispositionApp(t, nil, retired)
	_, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: retired.ID, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("retired rule error=%v", err)
	}

	keep := dispRule("rule-keep", ledger.StatusActive)
	alias := dispRule("rule-alias", ledger.StatusRetired)
	alias.MergedInto = keep.ID
	a, _ = newDispositionApp(t, nil, keep, alias)
	_, err = callDecide(a, dispositionDecision{Action: "rewrite", RuleID: alias.ID, Text: "Synthetic wording", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "alias") {
		t.Fatalf("alias error=%v", err)
	}

	a, _ = newDispositionApp(t, nil, keep)
	_, err = callDecide(a,
		dispositionDecision{Action: "harden", RuleID: keep.ID, ExpectedRevision: dispRev(0)},
		dispositionDecision{Action: "rewrite", RuleID: keep.ID, Text: "Synthetic wording", ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "more than one action") {
		t.Fatalf("repeated rule error=%v", err)
	}
}

func TestDispositionDecidedListOffset(t *testing.T) {
	entries := map[string]*entry.Entry{}
	var ids []string
	for _, id := range []string{"entry-a", "entry-b", "entry-c"} {
		e := dispEntry(id, "2026-12-28")
		entries[id] = e
		ids = append(ids, id)
	}
	a, _ := newDispositionApp(t, entries)
	if _, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: ids, Reason: "covered"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(correctionListArgs{State: "decided", Limit: 2, Offset: 1})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Total int `json:"total"`
		Count int `json:"count"`
		Items []struct {
			ID string `json:"correction_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 3 || out.Count != 2 || len(out.Items) != 2 || out.Items[0].ID != "entry-b" || out.Items[1].ID != "entry-c" {
		t.Fatalf("offset page total=%d count=%d items=%+v", out.Total, out.Count, out.Items)
	}
}

func TestDispositionRoutePreservesConfirmedOriginalText(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusHard)
	r.ConfirmedBy, r.HardReason = "user", ledger.HardUserConfirmed
	original := r.Text
	a, _ := newDispositionApp(t, nil, r)
	_, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID,
		Destination: "project", Target: "synthetic", Landed: "synthetic page written", ExpectedRevision: dispRev(0)})
	if err != nil {
		t.Fatal(err)
	}
	got := a.ledgerSnapshot().Rules[r.ID]
	if got.ConfirmedBy != ledger.ConfirmedBySupervisor || got.UserConfirmedText != original {
		t.Fatalf("route authority=%q original saved=%q", got.ConfirmedBy, got.UserConfirmedText)
	}
}

type releaseLedgerMapModel struct {
	entered chan struct{}
	release chan struct{}
}

func (m *releaseLedgerMapModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if req.Step != "ledger_map" {
		return model.Response{Text: `{}`}, nil
	}
	select {
	case m.entered <- struct{}{}:
	default:
	}
	select {
	case <-m.release:
		return model.Response{Text: `{}`}, nil
	case <-ctx.Done():
		return model.Response{}, ctx.Err()
	}
}

func TestRunLedgerMapRefusesToOverwriteConcurrentDisposition(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	m := &releaseLedgerMapModel{entered: make(chan struct{}, 1), release: make(chan struct{})}
	a.c.Model = m
	result := make(chan error, 1)
	go func() {
		_, err := a.runLedgerMap(context.Background(), "2026-12-29", false, true)
		result <- err
	}()
	select {
	case <-m.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("ledger map model did not start")
	}
	if _, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}); err != nil {
		t.Fatal(err)
	}
	close(m.release)
	select {
	case err := <-result:
		if !errors.Is(err, curate.ErrBusy) {
			t.Fatalf("ledger map error=%v, want curate.ErrBusy", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ledger map did not finish")
	}
	if got := a.ledgerSnapshot().Rules[r.ID]; got.ConfirmedBy != ledger.ConfirmedBySupervisor {
		t.Fatalf("concurrent disposition was lost: %+v", got)
	}
}

func TestDispositionUndoReplayUsesRestoredRef(t *testing.T) {
	for _, mode := range []string{"original-r1", "original-empty", "external-r3"} {
		t.Run(mode, func(t *testing.T) {
			r1, r2, r3 := dispRule("rule-r1", ledger.StatusActive), dispRule("rule-r2", ledger.StatusActive), dispRule("rule-r3", ledger.StatusActive)
			e := dispEntry("entry-a", "2026-12-28")
			original := r1.ID
			if mode == "original-empty" {
				original = ""
			}
			e.LedgerRef = original
			a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r1, r2, r3)
			before := a.ledgerSnapshot().Clone().Rules
			d := dispositionDecision{Action: "harden", RuleID: r2.ID, CorrectionIDs: []string{e.ID},
				ExpectedRevision: dispRev(a.ledgerSnapshot().Rules[r2.ID].Revision)}
			if original == r1.ID {
				d = dispositionDecision{Action: "merge", KeepID: r2.ID, DropIDs: []string{r1.ID}, CorrectionIDs: []string{e.ID},
					ExpectedRevisions: map[string]uint64{r1.ID: a.ledgerSnapshot().Rules[r1.ID].Revision, r2.ID: a.ledgerSnapshot().Rules[r2.ID].Revision}}
			}
			out, err := callDecide(a, d)
			if err != nil {
				t.Fatal(err)
			}
			currentTarget := r2.ID
			if mode == "external-r3" {
				st.MutateEntry(e.ID).LedgerRef = r3.ID
				currentTarget = r3.ID
			}
			day := "2026-12-29"
			st.MutateEntry(e.ID).Evidence = append(st.S.Entries[e.ID].Evidence, entry.Evidence{
				Ref: "chats/synth-day-two", Day: day, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic day-two quote"})
			st.MutateEntry(e.ID).Last = day
			if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
				ledger.AccountEntryToRuleWithPolicy(ls, st.S, st.S.Entries[e.ID], "reinforce", day, ledger.DefaultPolicy(), currentTarget)
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
			want := ledger.NewState()
			want.Rules = map[string]*ledger.LedgerRule{}
			for id, rule := range before {
				want.Rules[id] = rule
			}
			wantTarget := r1.ID
			if mode == "original-empty" {
				wantTarget = r2.ID
			} else if mode == "external-r3" {
				wantTarget = r3.ID
			}
			ledger.AccountEntryToRuleWithPolicy(want, st.S, st.S.Entries[e.ID], "reinforce", day, ledger.DefaultPolicy(), wantTarget)
			if err := callUndo(a, out["op_id"].(string)); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{r1.ID, r2.ID, r3.ID} {
				got, expected := a.ledgerSnapshot().Rules[id], want.Rules[id]
				if !reflect.DeepEqual(got.EvidenceIDs, expected.EvidenceIDs) ||
					!reflect.DeepEqual(got.DistinctDays, expected.DistinctDays) || got.EvidenceCount != expected.EvidenceCount {
					t.Fatalf("%s rule %s evidence=%v want=%v days=%v/%v count=%d/%d", mode, id,
						got.EvidenceIDs, expected.EvidenceIDs, got.DistinctDays, expected.DistinctDays,
						got.EvidenceCount, expected.EvidenceCount)
				}
			}
			if got := st.S.Entries[e.ID].LedgerRef; got != original && mode != "external-r3" {
				t.Fatalf("restored ref=%q want %q", got, original)
			} else if mode == "external-r3" && got != r3.ID {
				t.Fatalf("external ref was overwritten: %q", got)
			}
		})
	}
}
