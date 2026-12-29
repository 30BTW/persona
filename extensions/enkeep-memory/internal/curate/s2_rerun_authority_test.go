package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestMergeSightingPreservesExistingCorrectionAuthorityOnRerun(t *testing.T) {
	old := &entry.Entry{ID: "e-synthetic", Evidence: []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20",
		N: 4, Seq: 7, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection, Quote: "synthetic correction",
	}}}
	fresh := &entry.Entry{Evidence: []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20",
		N: 4, Seq: 7, Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfStatement, Quote: "synthetic correction",
	}}}
	mergeSighting(old, fresh, "2026-12-20", nil)
	if len(old.Evidence) != 1 {
		t.Fatalf("same coordinate duplicated: %d rows", len(old.Evidence))
	}
	if old.Evidence[0].Authority != entry.AuthDirectSelfCorrection {
		t.Fatalf("existing authority changed to %q", old.Evidence[0].Authority)
	}
}
