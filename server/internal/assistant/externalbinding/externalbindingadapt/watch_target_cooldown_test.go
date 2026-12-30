package externalbindingadapt

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWatchInputTargetSessionAndCooldownValidation(t *testing.T) {
	baseRef := assistantwire.ExternalRef{
		Provider:  "lark",
		Container: assistantwire.ExternalRefNode{Kind: "chat", ID: "oc_team"},
	}

	ok, err := WatchInput(assistantwire.ExternalWatchInput{
		Title:           "Alice watch",
		ExternalRef:     baseRef,
		PreFilter:       assistantwire.ExternalPreFilter{Senders: []string{"alice"}},
		OnMatch:         assistantwire.ExternalWatchActionWake,
		TargetMachineID: " box-1 ",
		TargetSessionID: " claude.sess-1 ",
		CooldownSeconds: 180,
		Instruction:     "Summarize and follow up",
	})
	if err != nil {
		t.Fatalf("valid input failed: %v", err)
	}
	if ok.TargetMachineID != "box-1" || ok.TargetSessionID != "claude.sess-1" || ok.CooldownSeconds != 180 {
		t.Fatalf("unexpected normalized watch: %+v", ok)
	}

	for _, tc := range []struct {
		name string
		in   assistantwire.ExternalWatchInput
	}{
		{
			name: "negative cooldown",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionNotify,
				CooldownSeconds: -1,
			},
		},
		{
			name: "cooldown over 24h",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionNotify,
				CooldownSeconds: 86401,
			},
		},
		{
			name: "target_machine_id without target_session_id",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionWake,
				TargetMachineID: "box-1",
			},
		},
		{
			name: "target_session_id with notify",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionNotify,
				TargetSessionID: "sess-1",
			},
		},
		{
			name: "target_session_id with new_conversation",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionWake,
				TargetSessionID: "sess-1",
				NewConversation: true,
			},
		},
		{
			name: "target_session_id with whitespace",
			in: assistantwire.ExternalWatchInput{
				ExternalRef:     baseRef,
				OnMatch:         assistantwire.ExternalWatchActionWake,
				TargetSessionID: "bad session",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := WatchInput(tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
