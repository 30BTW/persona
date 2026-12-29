package permconfirm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Whatever the owner sets while a task goes on, an Agent without the guard never does more than an approved card named:
// it runs in the plan mode of that card. The setting alone decides for work nobody approved, and under sandbox no
// approval is looked up (#46122).
func TestRapidReadonlyModeStaysWithinTheApproval(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		setting := rapid.SampledFrom([]string{"sandbox", "prompt"}).Draw(t, "setting")
		approved := rapid.Bool().Draw(t, "approved")
		card := rapid.SampledFrom([]string{"", proto.ModePlan, proto.ModeDefault, "acceptEdits", proto.ModeBypass}).Draw(t, "card")
		runtime := rapid.SampledFrom([]string{"claude", "codex", "cursor", ""}).Draw(t, "runtime")

		// A start knows its card, and an Agent that goes on with the work does not.
		start, looked := rapid.Bool().Draw(t, "start"), false
		mode := FollowupReadonlyMode(setting, func() bool { looked = true; return approved })
		if start {
			mode = StartReadonlyMode(setting, true, approved, &assistantwire.TaskPermissionPreview{Effective: card})
		}
		launch := assistantwire.ResolvedLaunchWire{Runtime: runtime, Capability: "readonly"}.WithReadonlyMode(mode)
		if launch.PromptOnlyReadonly() && approved && !(start && card == proto.ModePlan) {
			t.Fatalf("an Agent on instructions alone passes a card that named %q", card)
		}
		if !approved && mode != setting {
			t.Fatalf("nobody approved the work, but it follows %q instead of the setting %q", mode, setting)
		}
		if setting == "sandbox" && (looked || !launch.EnforcesReadonly()) {
			t.Fatalf("the setting enforces read-only work: looked up the approval %t, launch %+v", looked, launch)
		}
	})
}
