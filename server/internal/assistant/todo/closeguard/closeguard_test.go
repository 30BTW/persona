package closeguard_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

type decisionSpy struct {
	outcome   string
	hasReason bool
	blockers  int
}

func (s *decisionSpy) VisitAllow() { s.outcome = "allow" }
func (s *decisionSpy) VisitWarn(bs closeguard.Blockers) {
	s.outcome = "warn"
	bs.Accept(s)
}
func (s *decisionSpy) VisitForceAllowed(r closeguard.ForceReason, bs closeguard.Blockers) {
	s.outcome = "force_allowed"
	var zeroReason closeguard.ForceReason
	s.hasReason = r != zeroReason
	bs.Accept(s)
}
func (s *decisionSpy) VisitBlock(bs closeguard.Blockers) {
	s.outcome = "block"
	bs.Accept(s)
}
func (s *decisionSpy) VisitBlockerItem(_ closeguard.Blocker) { s.blockers++ }

func mustBlocker(t *testing.T, kind closeguard.BlockerKind, summary, ref string) closeguard.Blocker {
	t.Helper()
	b, f := outcome.Unpack(closeguard.ParseBlocker(kind, summary, ref))
	if f != nil {
		t.Fatalf("ParseBlocker(%v, %q, %q): %v", kind, summary, ref, f)
	}
	return b
}

func TestParseBlockerValidation(t *testing.T) {
	var zeroKind closeguard.BlockerKind
	if _, f := outcome.Unpack(closeguard.ParseBlocker(zeroKind, "still running", "")); f == nil {
		t.Fatal("expected failure for zero BlockerKind")
	}
	if _, f := outcome.Unpack(closeguard.ParseBlocker(closeguard.BlockerKindOpenPR(), "   ", "")); f == nil {
		t.Fatal("expected failure for blank summary")
	}
	b := mustBlocker(t, closeguard.BlockerKindOpenPR(), "PR #42 is still open", "https://github.com/example/repo/pull/42")
	var gotKind closeguard.BlockerKind
	var gotHasRef bool
	b.Accept(blockerSpy{fn: func(k closeguard.BlockerKind, _ closeguard.Summary, ref opt.Option[closeguard.Ref]) {
		gotKind = k
		gotHasRef = opt.Fold(ref, func(closeguard.Ref) bool { return true }, func() bool { return false })
	}})
	if gotKind != closeguard.BlockerKindOpenPR() || !gotHasRef {
		t.Fatalf("unexpected blocker parts: kind=%v hasRef=%v", gotKind, gotHasRef)
	}
}

type blockerSpy struct {
	fn func(closeguard.BlockerKind, closeguard.Summary, opt.Option[closeguard.Ref])
}

func (s blockerSpy) VisitBlocker(k closeguard.BlockerKind, sum closeguard.Summary, ref opt.Option[closeguard.Ref]) {
	s.fn(k, sum, ref)
}

type forceSpy struct{ forced bool }

func (s *forceSpy) VisitNoForce()                      { s.forced = false }
func (s *forceSpy) VisitForced(closeguard.ForceReason) { s.forced = true }

func TestParseForce(t *testing.T) {
	ov, f := outcome.Unpack(closeguard.ParseForce(false, ""))
	if f != nil {
		t.Fatalf("expected nil failure for force=false, got %v", f)
	}
	var spy forceSpy
	ov.Accept(&spy)
	if spy.forced {
		t.Fatal("expected ForceNone for force=false")
	}
	if _, f := outcome.Unpack(closeguard.ParseForce(false, "not forced")); f == nil {
		t.Fatal("expected failure when reason provided without force")
	}
	if _, f := outcome.Unpack(closeguard.ParseForce(true, "   ")); f == nil {
		t.Fatal("expected failure when force=true has blank reason")
	}
	if _, f := outcome.Unpack(closeguard.ParseForce(true, strings.Repeat("a", 501))); f == nil {
		t.Fatal("expected failure when force reason exceeds 500 runes")
	}
	ov, f = outcome.Unpack(closeguard.ParseForce(true, "owner verified manually"))
	if f != nil {
		t.Fatalf("expected valid force override, got %v", f)
	}
	ov.Accept(&spy)
	if !spy.forced {
		t.Fatal("expected forced outcome for valid force override")
	}
}

func TestEvaluateModes(t *testing.T) {
	bs := closeguard.NewBlockers(
		mustBlocker(t, closeguard.BlockerKindOpenPR(), "PR #12 open", "https://github.com/example/repo/pull/12"),
		mustBlocker(t, closeguard.BlockerKindActiveWatch(), "CI watch active", ""),
	)
	ov, f := outcome.Unpack(closeguard.ParseForce(true, "superseded"))
	if f != nil {
		t.Fatal(f)
	}

	cases := []struct {
		name     string
		mode     closeguard.Mode
		blockers closeguard.Blockers
		force    closeguard.Force
		want     string
		wantCnt  int
	}{
		{"no blockers allow", closeguard.ModeAuto(), closeguard.NewBlockers(), closeguard.ForceNone(), "allow", 0},
		{"auto blocks even with override", closeguard.ModeAuto(), bs, ov, "block", 2},
		{"strict manual blocks without override", closeguard.ModeManualStrict(), bs, closeguard.ForceNone(), "block", 2},
		{"strict manual allows with override", closeguard.ModeManualStrict(), bs, ov, "force_allowed", 2},
		{"owner manual warns without override", closeguard.ModeManualOwner(), bs, closeguard.ForceNone(), "warn", 2},
		{"owner manual force allows with override", closeguard.ModeManualOwner(), bs, ov, "force_allowed", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var spy decisionSpy
			closeguard.Evaluate(tc.mode, tc.blockers, tc.force).Accept(&spy)
			if spy.outcome != tc.want || spy.blockers != tc.wantCnt {
				t.Fatalf("got (%s, %d), want (%s, %d)", spy.outcome, spy.blockers, tc.want, tc.wantCnt)
			}
			if tc.want == "force_allowed" && !spy.hasReason {
				t.Fatal("expected force_allowed to carry a non-zero ForceReason")
			}
		})
	}
}
