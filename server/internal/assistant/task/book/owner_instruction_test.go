package book

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Only the owner's own app proves the owner wrote the text (#22055): the Agent-message route is open to every full
// device, so what it delivers is not an owner instruction, and neither is an older hub's "terminal" for that route.
func TestOnlyTheAppsSendIsAnOwnerInstruction(t *testing.T) {
	for _, source := range []string{assistantwire.InputAgentMessage, assistantwire.OwnerInputTerminal, "", "runtime", "user"} {
		v := &Supervision{}
		if v.RecordOwnerInstruction("box", "s1", source, "m1", "Park the check.", time.Now().UTC()) {
			t.Errorf("source %q was recorded as an owner instruction", source)
		}
		if len(v.OwnerWork) != 0 {
			t.Errorf("source %q left owner work %+v", source, v.OwnerWork)
		}
	}
	v := &Supervision{}
	failIf(t, !v.RecordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m1", "Park the check.", time.Now().UTC()), "the app's own send was not recorded")
}

func TestOwnerInstructionKeepsLatestPerSession(t *testing.T) {
	v := &Supervision{}
	first := time.Now().UTC()
	second := first.Add(-time.Minute)
	long := strings.Repeat("x", OwnerInstructionExcerptMax+50)
	if !v.RecordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m1", "first", first) ||
		!v.RecordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m2", long, second) ||
		!v.RecordOwnerInstruction("box", "s2", assistantwire.OwnerInputApp, "m3", "other session", first) {
		t.Fatal("owner instructions were not recorded")
	}
	failIf(t, len(v.OwnerWork) != 2, "owner work = %+v", v.OwnerWork)
	work := v.OwnerSessionWork("box", "s1")
	if work == nil || work.Instruction == nil || work.Instruction.Excerpt != long[:OwnerInstructionExcerptMax]+"…" ||
		!work.Instruction.At.Equal(second) || work.Instruction.Source != assistantwire.OwnerInputApp ||
		work.Instruction.ClientMsgID != "m2" || !work.Instruction.NeedsReport {
		t.Fatalf("latest clipped instruction = %+v", work)
	}
	other := v.OwnerSessionWork("box", "s2")
	failIf(t, other == nil || other.Instruction == nil || other.Instruction.Excerpt != "other session", "other session = %+v", other)
}

func TestOwnerInstructionRedeliveryDoesNotRearmAfterAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, source, clientMsgID string
		redeliveredAt             time.Time
	}{
		{name: "app message id", source: assistantwire.OwnerInputApp, clientMsgID: "m1"},
		{name: "app without an id", source: assistantwire.OwnerInputApp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &Supervision{}
			at := time.Now().UTC()
			failIf(t, !v.RecordOwnerInstruction("box", "s1", tc.source, tc.clientMsgID, "Keep the check open.", at), "owner instruction was not recorded")
			failIf(t, !v.RecordAssignment("box", "s1", at.Add(time.Minute)), "Persona assignment was not recorded")
			redeliveredAt := at
			if tc.clientMsgID != "" {
				redeliveredAt = at.Add(-time.Hour)
			}
			failIf(t, v.RecordOwnerInstruction("box", "s1", tc.source, tc.clientMsgID, "Keep the check open.", redeliveredAt), "a redelivery of the superseded instruction rearmed the guard")
			work := v.OwnerSessionWork("box", "s1")
			failIf(t, work == nil || work.Instruction == nil || work.Instruction.NeedsReport, "redelivery changed the superseded instruction: %+v", work)
		})
	}
}
