package modelpool

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only what the caller saw, or what its own connection said, is taken back; a confirmation that arrived in between stays.
func TestSettingsSettleAckKeepsANewerConfirmation(t *testing.T) {
	first, second := new(int), new(int)
	var s Settings
	s.SettleAck("s", s.Ack("s"), NewConfirmation(proto.ModeBypass, first))
	seen := s.Ack("s")
	s.SettleAck("s", seen, NewConfirmation(proto.ModeDefault, second))
	s.SettleAck("s", seen, NewConfirmation("", first))
	if got := s.Ack("s"); !got.By(second) || got.Mode() != proto.ModeDefault {
		t.Fatalf("the first connection's late word took back the second's: %+v", got)
	}
	s.SettleAck("s", s.Ack("s"), NewConfirmation("", first)) // the session is the first connection's again
	if got := s.Ack("s"); got != (Confirmation{}) {
		t.Fatalf("the owner could not take back what it saw: %+v", got)
	}
}

func TestSettingsPickDesktop(t *testing.T) {
	var s Settings
	at := time.Unix(100, 0)
	s.PickDesktop("s", "gpt-x", "high", false, false, at)
	s.PickDesktop("s", "gpt-plain", "", true, false, at.Add(time.Second))
	if got, _ := s.Desktop("s"); got.model != "gpt-plain" || got.effort != "" || !got.hasEffort {
		t.Fatalf("a model that takes no effort: %+v", got)
	}
	s.PickDesktop("s", "gpt-x", "", false, true, at.Add(2*time.Second))
	if got, _ := s.Desktop("s"); got.model != "gpt-x" || got.hasEffort || !got.effortAt.IsZero() {
		t.Fatalf("the cleared effort is still a choice: %+v", got)
	}
}

// A transcript read for one switch says nothing of the next one.
func TestSettingsSettleAwaitedIsTheSameSwitch(t *testing.T) {
	var s Settings
	now := time.Now()
	old := &modelswitch.AwaitedModel{Model: "opus", Path: "t", Offset: 1, Checked: 1, At: now}
	next := &modelswitch.AwaitedModel{Model: "sonnet", Path: "t", Offset: 1, Checked: 1, At: now}
	s.SetAwaitedModel("s", next)
	s.SettleAwaited("s", old, now, 10, true, true)
	if got := s.AwaitedModel("s"); got == nil || *got != *next || s.ModelPick("s") != nil {
		t.Fatal("the switch before it settled this one")
	}
	s.SettleAwaited("s", next, now, 10, true, true)
	if got := s.ModelPick("s"); got == nil || got.Model != "sonnet" || s.AwaitedModel("s") != nil {
		t.Fatalf("a recorded switch was not taken: %+v", got)
	}
}

// The same model asked for again is another switch: a read for the first, or one made before the wait moved on, says
// nothing of what is awaited now.
func TestSettingsSettleAwaitedTellsRepeatedSwitchesApart(t *testing.T) {
	var s Settings
	now := time.Now()
	s.SetAwaitedModel("s", &modelswitch.AwaitedModel{Model: "opus", Path: "t", Offset: 1, Checked: 1, At: now})
	first := s.AwaitedModel("s")
	s.SetAwaitedModel("s", &modelswitch.AwaitedModel{Model: "opus", Path: "t", Offset: 1, Checked: 1, At: now.Add(time.Nanosecond)})
	s.SettleAwaited("s", first, now, 10, true, true)
	if s.AwaitedModel("s") == nil || s.ModelPick("s") != nil {
		t.Fatal("the first switch settled the second")
	}
	before := s.AwaitedModel("s")
	s.SettleAwaited("s", before, now, 10, true, false)
	if got := s.AwaitedModel("s"); got == nil || got.Checked != 10 {
		t.Fatalf("an unrecorded switch did not move on: %+v", got)
	}
	s.SettleAwaited("s", before, now, 20, true, true)
	s.SettleAwaited("s", nil, now, 20, true, true)
	if got := s.AwaitedModel("s"); got == nil || got.Checked != 10 || s.ModelPick("s") != nil {
		t.Fatalf("an outdated read settled the switch: %+v", got)
	}
	s.SettleAwaited("s", s.AwaitedModel("s"), now, 20, true, true)
	if got := s.ModelPick("s"); got == nil || got.Model != "opus" || s.AwaitedModel("s") != nil {
		t.Fatalf("the switch's own copy did not settle it: %+v", got)
	}
}

// What a caller passed in or read out is not the ledger's: writing through it changes no row.
func TestSettingsPointersAreCopies(t *testing.T) {
	now := time.Unix(100, 0)
	wantPick := modelswitch.PendingModel{Model: "opus", From: "sonnet", At: now}
	wantAwaited := modelswitch.AwaitedModel{Model: "haiku", From: "opus", Path: "t", Offset: 1, Checked: 2, At: now}
	var s Settings
	check := func(when string) {
		t.Helper()
		if got := s.ModelPick("s"); got == nil || *got != wantPick {
			t.Fatalf("%s: the pick is %+v, want %+v", when, got, wantPick)
		}
		if got := s.AwaitedModel("s"); got == nil || *got != wantAwaited {
			t.Fatalf("%s: the awaited switch is %+v, want %+v", when, got, wantAwaited)
		}
	}
	pick, awaited := wantPick, wantAwaited
	s.SetModelPick("s", &pick)
	s.SetAwaitedModel("s", &awaited)
	pick, awaited = modelswitch.PendingModel{Model: "changed"}, modelswitch.AwaitedModel{Model: "changed"}
	check("the caller changed what it passed in")
	*s.ModelPick("s") = modelswitch.PendingModel{Model: "changed"}
	*s.AwaitedModel("s") = modelswitch.AwaitedModel{Model: "changed"}
	check("the caller changed what it read")
	if v, _ := s.View("s"); v.model == nil {
		t.Fatal("the view has no pick")
	} else {
		v.model.Model = "changed"
	}
	check("the view was changed")
}
