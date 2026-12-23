package closeguardadapt_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard"
	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard/closeguardadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type spyEffects struct {
	outcome  string
	reason   string
	blockers []assistantwire.TodoCloseBlocker
}

func (s *spyEffects) Allow() { s.outcome = "allow" }
func (s *spyEffects) Warn(bs []assistantwire.TodoCloseBlocker) {
	s.outcome, s.blockers = "warn", bs
}
func (s *spyEffects) ForceAllowed(ack assistantwire.TodoCloseForceAck) {
	s.outcome, s.reason, s.blockers = "force_allowed", ack.Reason, ack.Blockers
}
func (s *spyEffects) Block(bs []assistantwire.TodoCloseBlocker) {
	s.outcome, s.blockers = "block", bs
}

func TestParseForceErrorMapping(t *testing.T) {
	if _, err := closeguardadapt.ParseForce(true, "   "); !errors.Is(err, assistantwire.ErrForceReasonRequired) {
		t.Fatalf("got %v, want ErrForceReasonRequired", err)
	}
	if _, err := closeguardadapt.ParseForce(false, "unexpected"); !errors.Is(err, assistantwire.ErrForceReasonWithoutForce) {
		t.Fatalf("got %v, want ErrForceReasonWithoutForce", err)
	}
	if _, err := closeguardadapt.ParseForce(true, strings.Repeat("x", 501)); !errors.Is(err, assistantwire.ErrForceReasonTooLong) {
		t.Fatalf("got %v, want ErrForceReasonTooLong", err)
	}
}

func TestActDispatchesWireBlockers(t *testing.T) {
	items := []assistantwire.TodoCloseBlocker{
		{Kind: assistantwire.TodoCloseBlockerOpenPR, Summary: "PR #99 open", Ref: "https://github.com/example/repo/pull/99"},
		{Kind: assistantwire.TodoCloseBlockerExternalRun, Summary: "CI running", Ref: "ci:build-1"},
	}
	force, err := closeguardadapt.ParseForce(true, "  merged elsewhere  ")
	if err != nil {
		t.Fatal(err)
	}

	var autoFx spyEffects
	if err := closeguardadapt.Act(closeguard.ModeAuto(), items, force, &autoFx); err != nil {
		t.Fatal(err)
	}
	if autoFx.outcome != "block" || len(autoFx.blockers) != 2 {
		t.Fatalf("auto mode: got (%s, %d), want (block, 2)", autoFx.outcome, len(autoFx.blockers))
	}

	var forcedFx spyEffects
	if err := closeguardadapt.Act(closeguard.ModeManualStrict(), items, force, &forcedFx); err != nil {
		t.Fatal(err)
	}
	if forcedFx.outcome != "force_allowed" || forcedFx.reason != "merged elsewhere" || len(forcedFx.blockers) != 2 {
		t.Fatalf("strict forced: got (%s, %q, %d)", forcedFx.outcome, forcedFx.reason, len(forcedFx.blockers))
	}

	var warnFx spyEffects
	if err := closeguardadapt.Act(closeguard.ModeManualOwner(), items, closeguard.ForceNone(), &warnFx); err != nil {
		t.Fatal(err)
	}
	if warnFx.outcome != "warn" || len(warnFx.blockers) != 2 {
		t.Fatalf("owner warn: got (%s, %d)", warnFx.outcome, len(warnFx.blockers))
	}
}
