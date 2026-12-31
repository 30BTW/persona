package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionAndPageStyleLockOrderFinish(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	h := a.ledgerHolder()
	lockerDone := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			h.LockOps()
			a.c.St.Lock()
			a.c.St.Unlock()
			h.UnlockOps()
		}
		close(lockerDone)
	}()
	decideDone := make(chan error, 1)
	go func() {
		_, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"})
		decideDone <- err
	}()
	select {
	case <-lockerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("ops/store lock loop deadlocked")
	}
	select {
	case err := <-decideDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("disposition write deadlocked")
	}
}

func TestDispositionReasonAndLandedValidation(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	_, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID, Destination: "project", Target: "synth",
		ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "landed") {
		t.Fatalf("missing landed error=%v", err)
	}
	_, err = callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID, Destination: "project", Target: "synth",
		Landed: strings.Repeat("x", 301), ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "1..300") {
		t.Fatalf("long landed error=%v", err)
	}
	_, err = callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID},
		Reason: strings.Repeat("x", 301)})
	if err == nil || !strings.Contains(err.Error(), "300") {
		t.Fatalf("long reason error=%v", err)
	}
}

func TestOriginalCorrectionQuoteUsesVerifiedOwnerSourceLayer(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	e.Evidence = []entry.Evidence{{
		Source: entry.SrcAsk, Ref: "asks/synthetic-card", Day: "2026-12-28",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
		SessionClass: entry.SessionDirectHuman, Quote: "Synthetic confirmed wording",
	}}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	_ = a
	_, quote, ok := originalCorrectionQuote(st.S, e, "")
	if !ok || quote != "Synthetic confirmed wording" {
		t.Fatalf("verified owner quote ok=%v quote=%q", ok, quote)
	}
	e.Evidence[0].Who = ""
	if _, _, ok := originalCorrectionQuote(st.S, e, ""); ok {
		t.Fatal("unverified speaker was returned as the owner quote")
	}
	_ = a
}

func TestSupervisorActiveOriginLineWhenTextUnchanged(t *testing.T) {
	translate := tr{en: true}
	r := dispRule("rule-r1", ledger.StatusActive)
	r.ConfirmedBy = ledger.ConfirmedBySupervisor
	r.UserConfirmedText = r.Text
	line := translate.hardOriginLine(r)
	if !strings.Contains(line, "confirmed this wording") || !strings.Contains(line, "changed its required level") {
		t.Fatalf("active origin line=%q", line)
	}
}
