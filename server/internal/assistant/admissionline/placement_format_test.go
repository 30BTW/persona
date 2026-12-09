package admissionline

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPlacementFormatHelpers(t *testing.T) {
	cands := []PlacementCandidateView{
		NewPlacementCandidateView("worker-offline", "OfflineBox", []PlacementHitView{NewPlacementHitView("offline", nil)}),
		NewPlacementCandidateView("worker-online", "OnlineBox", []PlacementHitView{
			NewPlacementHitView("os_mismatch", i18n.Args{"actual": "linux", "required": "darwin"}),
			NewPlacementHitView("launcher_missing", i18n.Args{"launcher": "codex"}),
		}),
	}

	msg := FormatPlacementNoMatch(i18n.En, cands)
	if !strings.HasPrefix(msg, "OnlineBox:") || !strings.Contains(msg, "OfflineBox:") {
		t.Fatalf("FormatPlacementNoMatch = %q, want online before offline", msg)
	}

	diag := FormatPlacementDiagnosticLog(cands)
	wantDiag := "worker-offline[offline] worker-online[os_mismatch(actual=linux,required=darwin),launcher_missing(launcher=codex)]"
	if diag != wantDiag {
		t.Fatalf("FormatPlacementDiagnosticLog = %q, want %q", diag, wantDiag)
	}
}
