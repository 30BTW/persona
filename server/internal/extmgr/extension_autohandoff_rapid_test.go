package extmgr

// Property tests of the built-in auto-handoff: candidate state precedence and
// rollback/skip/block transitions (eligibility is package autohandoff's, the version gate package extension's). Pure and deterministic:
// no time.Sleep, goroutines, database or wall clock. Oracles are written from
// the stated invariants, not copied from the implementation.

import (
	"testing"

	"pgregory.net/rapid"
)

// Candidate state precedence is total: the highest-priority true fact decides,
// and no state can be both a blocking failure and an available upgrade.
func TestRapidCandidateStatePrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := candidateFacts{
			NoPackage:      rapid.Bool().Draw(rt, "noPackage"),
			Incompatible:   rapid.Bool().Draw(rt, "incompatible"),
			Blocked:        rapid.Bool().Draw(rt, "blocked"),
			SkippedVersion: rapid.Bool().Draw(rt, "skipped"),
			Disabled:       rapid.Bool().Draw(rt, "disabled"),
			Rename:         rapid.Bool().Draw(rt, "rename"),
			AutoOff:        rapid.Bool().Draw(rt, "autoOff"),
			NeedsConsent:   rapid.Bool().Draw(rt, "needsConsent"),
			BundleConsent:  rapid.Bool().Draw(rt, "bundleConsent"),
			Failed:         rapid.Bool().Draw(rt, "failed"),
			Busy:           rapid.Bool().Draw(rt, "busy"),
		}
		got := CandidateState(f)
		switch {
		case f.NoPackage || f.Incompatible:
			if got != upgradeIncompatible {
				rt.Fatalf("incompatible must win, got %q", got)
			}
		case f.Blocked:
			if got != upgradeFailed {
				rt.Fatalf("blocked slot must surface as failed, got %q", got)
			}
		case f.SkippedVersion:
			if got != upgradeSkipped {
				rt.Fatalf("skipped version must win, got %q", got)
			}
		case f.Disabled:
			if got != upgradeOff {
				rt.Fatalf("disabled must pause, got %q", got)
			}
		case f.Rename:
			want := upgradeNeedsConsent
			if f.AutoOff {
				want = upgradeOff
			}
			if got != want {
				rt.Fatalf("rename precedence wrong: %q want %q", got, want)
			}
		case f.NeedsConsent || f.BundleConsent:
			if got != upgradeNeedsConsent {
				rt.Fatalf("consent needed, got %q", got)
			}
		case f.AutoOff:
			if got != upgradeOff {
				rt.Fatalf("auto-off must win over failed/busy, got %q", got)
			}
		case f.Failed:
			if got != upgradeFailed {
				rt.Fatalf("failed must be retried-state, got %q", got)
			}
		case f.Busy:
			if got != upgradeWaitingIdle {
				rt.Fatalf("busy must wait, got %q", got)
			}
		default:
			if got != upgradeAvailable {
				rt.Fatalf("all-clear must be available, got %q", got)
			}
		}
	})
}

// Rollback transitions are exclusive and persistent: clean rollback skips the
// version; commit/restore failures block the slot; uncertainty only fails the
// attempt; confirmation clears blocks; supersession writes nothing.
func TestRapidRollbackTransitions(t *testing.T) {
	verdicts := []int{watchConfirmed, watchRolledBack, watchUncertain, watchRollbackFailed, watchRestoreFailed, watchSuperseded}
	rapid.Check(t, func(rt *rapid.T) {
		v := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
		tr := RollbackTransition(v)
		switch v {
		case watchRolledBack:
			if tr.SkipVersion != "*" || tr.BlockReason != "" || tr.MarkFailed || tr.ClearBlock {
				rt.Fatalf("clean rollback transition wrong: %+v", tr)
			}
		case watchRestoreFailed:
			if tr.BlockReason != blockedRestoreFailed || tr.SkipVersion != "" {
				rt.Fatalf("restore failure must block without skipping: %+v", tr)
			}
		case watchRollbackFailed:
			if tr.BlockReason != blockedRollbackFailed || tr.SkipVersion != "" {
				rt.Fatalf("commit failure must block without skipping: %+v", tr)
			}
		case watchUncertain:
			if !tr.MarkFailed || tr.BlockReason != "" || tr.SkipVersion != "" {
				rt.Fatalf("uncertain startup must only mark failed: %+v", tr)
			}
		case watchConfirmed:
			if !tr.ClearBlock || tr.BlockReason != "" {
				rt.Fatalf("confirmed upgrade must clear block: %+v", tr)
			}
		default:
			if tr != (rollbackTransition{}) {
				rt.Fatalf("superseded verdict must record nothing: %+v", tr)
			}
		}
	})
}
