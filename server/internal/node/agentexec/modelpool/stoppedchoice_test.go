package modelpool

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A choice is compared with what the conversation has now.
func TestStoppedChoiceChangedBy(t *testing.T) {
	now := NewStoppedChoice("default", "low", "picked-model", "claude-opus-4-6")
	for _, c := range []struct {
		name, mode, model, effort, stored string
		changed                           bool
	}{
		{"the picked model again, not the recorded one", "", "picked-model", "", "picked-model", false},
		{"the recorded model, which another was picked over", "", "claude-opus-4-6", "", "claude-opus-4-6", true},
		{"a name for the picked model", "", "alias", "", "picked-model", false},
		{"the launcher's default", "", "default", "", "", true},
		{"another effort", "", "", "high", "", true},
		{"the same effort", "", "", "low", "", false},
		{"another mode", proto.ModeBypass, "", "", "", true},
		{"the same mode", "default", "", "", "", false},
	} {
		if got := now.ChangedBy(c.mode, c.effort, c.model, c.stored); got != c.changed {
			t.Errorf("%s: changed %v, want %v", c.name, got, c.changed)
		}
	}
	if NewStoppedChoice("", "", "", "recorded").ChangedBy("", "", "recorded", "recorded") {
		t.Error("the model on record counts as another one")
	}
}
