package models

import "testing"

// A conversation on Kiro's companion has a kind: switching it to another launcher (conversations_switch) and changing
// its model need one, and an empty kind refused both with unknown_engine.
func TestAssistantKindKnowsKiro(t *testing.T) {
	if got := AssistantKind("kiro"); got != "kiro" {
		t.Fatalf("AssistantKind(kiro) = %q", got)
	}
}
