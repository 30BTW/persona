package main

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

// writeNucleusHardLedger installs one user-confirmed ledger rule for tests that
// exercise nucleus4k through its production ledger-loading path.
func writeNucleusHardLedger(t *testing.T, dir, id, text string) {
	t.Helper()
	ls := &ledger.State{Rules: map[string]*ledger.LedgerRule{
		id: {
			ID:             id,
			Kind:           ledger.KindRule,
			Scope:          "global",
			Status:         ledger.StatusHard,
			Origin:         ledger.OriginUserAuthored,
			ConfirmedBy:    "user",
			HardReason:     ledger.HardUserConfirmed,
			Text:           text,
			CompactText:    text,
			EvidenceCount:  1,
			FirstSeen:      "2026-12-10",
			LastEvidenceAt: "2026-12-10",
		},
	}}
	mustWriteJSON(t, filepath.Join(dir, "ledger-state.json"), ls)
}
