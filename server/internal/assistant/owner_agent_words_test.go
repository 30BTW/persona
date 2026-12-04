//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ownerInputEvents are the owner's messages to Agents a service without a database kept, oldest first.
func ownerInputEvents(s *Service) []db.WorkEvent {
	var out []db.WorkEvent
	for _, e := range testEvents(s) {
		if e.Kind == source.OwnerInputEvent {
			out = append(out, e)
		}
	}
	return out
}

// What source.OwnerInput keeps of the owner's sends to Agents is recorded (#22076; the rule's cases are tested in
// ownerwords/source), at the hub's time and for the session it names; nothing is recorded without a target.
func TestOnlyTheOwnersAppSendsAreRecordedAsTheirWordsToAnAgent(t *testing.T) {
	ref := SessionRef{MachineID: "mbp", SessionID: "a-app"}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, at)
	s.noteOwnerAgentInput(ref, "Park the check.", assistantwire.InputAgentMessage, at)
	s.noteOwnerAgentInput(SessionRef{SessionID: "a-app"}, "No machine.", assistantwire.OwnerInputApp, at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp"}, "No session.", assistantwire.OwnerInputApp, at)
	got := ownerInputEvents(s)
	if len(got) != 1 || got[0].MachineID != "mbp" || got[0].SessionID != "a-app" || !got[0].At.Equal(at) ||
		source.OwnerInputText(got[0].Detail) != "Make the sign-in button obvious." {
		t.Fatalf("recorded %+v", got)
	}
}
