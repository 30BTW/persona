package dispatchcap_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

type launcher bool

func (l launcher) AllowAll() bool                     { return bool(l) }
func (l launcher) AllowAllOver(string) bool           { return bool(l) }
func (l launcher) SupportsPermissionMode(string) bool { return true }

// A pipeline stage and a replacement on instructions alone begin in the mode the first start of the same work does. Only
// a launcher that keeps its own read-only sandbox begins in plan: Claude Code would really plan and wait (#46122).
func TestRapidPromptOnlyReadonlyMode(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fit, role := launcher(rapid.Bool().Draw(rt, "allow all")), rapid.Bool().Draw(rt, "read-only role")
		configured := rapid.SampledFrom([]string{"", proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass}).Draw(rt, "configured mode")
		var caller *string
		if role {
			caller = new(proto.ModePlan) // what the policy of a read-only role leaves as the caller's mode
		}
		got := dispatchcap.PromptOnlyReadonlyMode(fit, role)
		if first := dispatchcap.TaskDefault(fit, true, taskapp.ReadonlyPermission(true, caller), configured, nil); got != first {
			rt.Fatalf("mode %q, but a first start settles for %q", got, first)
		}
		if plans := got == proto.ModePlan; plans != (role && !fit.AllowAll()) {
			rt.Fatalf("mode %q for a read-only role %t on a launcher with full access %t", got, role, fit.AllowAll())
		}
	})
}
