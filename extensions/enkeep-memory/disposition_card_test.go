package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionConfirmationCardUsesChineseCountsAndUndoWording(t *testing.T) {
	a, _ := newDispositionApp(t, nil, dispRule("rule-a", ledger.StatusActive))
	raw, _ := json.Marshal(dispositionArgs{Decisions: []dispositionDecision{{Action: "harden", RuleID: "rule-a", ExpectedRevision: dispRev(0)}}})
	text, err := a.describe("enkeep_correction_decide", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "定成必须遵守 1") || strings.Contains(text, "Apply ") {
		t.Fatalf("decision card %q", text)
	}
	raw, _ = json.Marshal(dispositionArgs{UndoOpID: "dop-synth"})
	text, err = a.describe("enkeep_correction_decide", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "放回这一批之前的样子，期间新来的证据保留") || strings.Contains(text, "only fields") {
		t.Fatalf("undo card %q", text)
	}
}
